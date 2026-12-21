package xray

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/outboundpool"
)

type probe struct {
	member, target, host string
	port, listen         int
}

// Use fixed destinations instead of exposing a general-purpose proxy.
// Each distinct (member, URL) gets one local TCP tunnel.
func probes(cfg config.Config) ([]probe, error) {
	if len(cfg.OutboundPools) == 0 {
		return nil, nil
	}
	host, raw, _ := net.SplitHostPort(cfg.Main.PoolController)
	base, err := strconv.Atoi(raw)
	if err != nil || host != "127.0.0.1" || base <= 0 || base > 65535 {
		return nil, fmt.Errorf("Xray pool_controller requires 127.0.0.1 and a valid port")
	}
	var result []probe
	seen := map[[2]string]bool{}
	for _, pool := range cfg.OutboundPools {
		u, err := url.Parse(pool.CheckURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || strings.Contains(u.Hostname(), ":") {
			return nil, fmt.Errorf("unsupported Xray check_url for pool %q", pool.Tag)
		}
		port := 80
		if u.Scheme == "https" {
			port = 443
		}
		if u.Port() != "" {
			port, err = strconv.Atoi(u.Port())
			if err != nil || port < 1 || port > 65535 {
				return nil, fmt.Errorf("invalid Xray check_url port")
			}
		}
		for _, member := range pool.Outbounds {
			key := [2]string{member, pool.CheckURL}
			if seen[key] {
				continue
			}
			seen[key] = true
			listen := base + len(result) + 1
			if listen > 65535 {
				return nil, fmt.Errorf("insufficient Xray pool probe ports")
			}
			result = append(result, probe{member, pool.CheckURL, u.Hostname(), port, listen})
		}
	}
	return result, nil
}

func (r *Router) addPools(cfg config.Config, routes map[string]string) error {
	if len(cfg.OutboundPools) == 0 {
		return nil
	}
	checks, err := probes(cfg)
	if err != nil {
		return err
	}
	r.API = object{"tag": "zakop-api", "listen": cfg.Main.PoolController, "services": []string{"RoutingService"}}
	balancers, _ := r.Routing["balancers"].([]object)
	for _, p := range cfg.OutboundPools {
		// Selectors match prefixes, so even "blocked" could select "blocked2".
		// Exclude every member until the manager sets an explicit override.
		selector := "zakop-unselected"
		for _, member := range p.Outbounds {
			if strings.HasPrefix(member, selector) {
				selector = member + "-"
			}
		}
		balancers = append(balancers, object{"tag": p.Tag, "selector": []string{selector}})
	}
	r.Routing["balancers"] = balancers
	for i, c := range checks {
		tag := fmt.Sprintf("probe-%d", i)
		r.Inbounds = append(r.Inbounds, object{"tag": tag, "protocol": "tunnel", "listen": "127.0.0.1", "port": c.listen,
			"settings": object{"network": "tcp", "address": c.host, "port": c.port}})
		routes[tag] = c.member
	}
	return nil
}

type poolAPI struct {
	mu              sync.Mutex
	bin, controller string
	probes          []probe
}

func NewPoolManager(cfg config.Config, bin string, logf func(string, ...any)) (*outboundpool.Manager, error) {
	if err := ValidateRouter(cfg); err != nil {
		return nil, err
	}
	checks, err := probes(cfg)
	if err != nil {
		return nil, err
	}
	if len(checks) != 0 {
		if _, err := exec.LookPath(bin); err != nil {
			return nil, fmt.Errorf("Xray pool control: %w", err)
		}
		if _, err := exec.LookPath("curl"); err != nil {
			return nil, fmt.Errorf("Xray pool probes: %w", err)
		}
	}
	api := &poolAPI{bin: bin, controller: cfg.Main.PoolController, probes: checks}
	return outboundpool.New(cfg, api, logf), nil
}

func (a *poolAPI) Delay(ctx context.Context, member, target string, timeout time.Duration) error {
	for _, check := range a.probes {
		if check.member != member || check.target != target {
			continue
		}
		// Keep URL hostname/SNI and force the only connection onto loopback.
		dest := "::127.0.0.1:" + strconv.Itoa(check.listen)
		return exec.CommandContext(ctx, "curl", "--disable", "--globoff", "--proto", "=http,https", "--silent", "--fail", "--output", "/dev/null",
			"--max-time", strconv.Itoa(int(timeout.Seconds())), "--noproxy", "*", "--connect-to", dest, "--url", target).Run()
	}
	return fmt.Errorf("unconfigured Xray pool probe")
}

func (a *poolAPI) call(ctx context.Context, method string, args ...string) ([]byte, error) {
	// Limit peak memory when several pools are checked at the same time.
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	params := []string{"api", method, "--server=" + a.controller}
	return exec.CommandContext(ctx, a.bin, append(params, args...)...).Output()
}

func (a *poolAPI) Selected(ctx context.Context, pool string) (string, error) {
	data, err := a.call(ctx, "bi", "--json", "--", pool)
	if err != nil {
		return "", err
	}
	var response struct {
		Balancer *struct{ Override *struct{ Target string } }
	}
	if err := json.Unmarshal(data, &response); err != nil || response.Balancer == nil || response.Balancer.Override == nil {
		return "", fmt.Errorf("invalid Xray balancer response")
	}
	return response.Balancer.Override.Target, nil
}

func (a *poolAPI) Select(ctx context.Context, pool, member string) error {
	_, err := a.call(ctx, "bo", "-b", pool, "--", member)
	return err
}
