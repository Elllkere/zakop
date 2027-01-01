package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/dnsproxy"
	"github.com/elllkere/zakop/internal/importer"
	"github.com/elllkere/zakop/internal/nft"
	"github.com/elllkere/zakop/internal/provider"
	"github.com/elllkere/zakop/internal/status"
	"github.com/elllkere/zakop/internal/tproxy"
	"github.com/elllkere/zakop/internal/xray"
)

const (
	defaultOutDir = "/tmp/zakop"
	nftFileName   = "zakop.nft"
)

const runtimeCore = "xray"

var xrayBin = "/usr/libexec/zakop/xray"
var version = "dev"
var coreLogPath = "/tmp/zakop/xray.log"

type options struct {
	configPath        string
	outDir            string
	skipRuntimeChecks bool
}

type readyOptions struct {
	configPath  string
	timeout     time.Duration
	dnsmasqPort int
}

type importOptions struct {
	configPath string
	filePath   string
}

type subscriptionOptions struct {
	configPath string
	name       string
}

type providerOptions struct {
	deferApply bool
	configPath string
	name       string
}

type downloadOptions struct {
	configPath string
	rawURL     string
	outputPath string
	via        string
	outbound   string
}

type outboundLatencyOptions struct {
	progress   bool
	configPath string
	tag        string
}

type outboundLatencyResult struct {
	Tag       string `json:"tag"`
	Label     string `json:"label"`
	Server    string `json:"server"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

type outboundLatencyReport struct {
	Target  string                  `json:"target"`
	Results []outboundLatencyResult `json:"results"`
}

const latencyTestURL = "https://www.gstatic.com/generate_204"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "zakopd:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return errors.New("missing command")
	}

	if handled, err := runBuildCommand(args); handled {
		return err
	}

	switch args[0] {
	case "core":
		fmt.Println(runtimeCore)
		return nil
	case "version":
		fmt.Printf("zakopd %s\n", version)
		return nil
	case "check":
		opts, err := parseOptions(args[0], args[1:], true)
		if err != nil {
			return err
		}
		return commandCheck(opts)
	case "compile":
		opts, err := parseOptions(args[0], args[1:], false)
		if err != nil {
			return err
		}
		_, _, _, err = compile(opts)
		return err
	case "apply":
		opts, err := parseOptions(args[0], args[1:], false)
		if err != nil {
			return err
		}
		return commandApply(opts)
	case "status":
		opts, err := parseOptions(args[0], args[1:], false)
		if err != nil {
			return err
		}
		return commandStatus(opts)
	case "debug":
		opts, err := parseOptions(args[0], args[1:], false)
		if err != nil {
			return err
		}
		return commandDebug(opts)
	case "run":
		opts, err := parseOptions(args[0], args[1:], false)
		if err != nil {
			return err
		}
		return commandRun(opts)
	case "ready":
		opts, err := parseReadyOptions(args[1:])
		if err != nil {
			return err
		}
		return commandReady(opts)
	case "xray-compile":
		return commandXrayCompile(args[1:])
	case "xray-dns":
		return commandXrayDNS(args[1:])
	case "xray-preview":
		return commandXrayPreview(args[1:])
	case "import-uri":
		opts, err := parseImportOptions(args[1:])
		if err != nil {
			return err
		}
		return commandImportURI(opts)
	case "subscriptions":
		opts, err := parseSubscriptionOptions(args[1:])
		if err != nil {
			return err
		}
		return commandSubscriptionsUpdate(opts)
	case "providers":
		if len(args) == 2 && args[1] == "apply" {
			return notifyProviders(defaultOutDir)
		}
		opts, err := parseProviderOptions(args[1:])
		if err != nil {
			return err
		}
		return commandProvidersUpdate(opts)
	case "download":
		opts, err := parseDownloadOptions(args[1:])
		if err != nil {
			return err
		}
		return commandDownload(opts)
	case "outbounds":
		if len(args) == 2 && args[1] == "compatibility" {
			data, err := os.ReadFile(config.DefaultPath)
			if err != nil {
				return err
			}
			nodes, err := config.ParseOutbounds(string(data))
			if err != nil {
				return err
			}
			// A broken rule must not prevent diagnostics or editing.
			cfg, err := config.Parse(string(data))
			if err != nil {
				cfg = config.Config{}
			}
			return json.NewEncoder(os.Stdout).Encode(xray.Compatibility(nodes, cfg))
		}
		opts, err := parseOutboundLatencyOptions(args[1:])
		if err != nil {
			return err
		}
		return commandOutboundsLatency(opts)
	case "logs":
		return commandLogs(args[1:])
	default:
		usage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func parseOutboundLatencyOptions(args []string) (outboundLatencyOptions, error) {
	if len(args) == 0 || args[0] != "latency" {
		return outboundLatencyOptions{}, fmt.Errorf("usage: zakopd outbounds latency [tag] [options]")
	}
	fs := flag.NewFlagSet("zakopd outbounds latency", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := outboundLatencyOptions{configPath: config.DefaultPath}
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	fs.BoolVar(&opts.progress, "progress", false, "emit JSON reports as each URLTest completes")
	if err := fs.Parse(args[1:]); err != nil {
		return outboundLatencyOptions{}, err
	}
	if fs.NArg() > 1 {
		return outboundLatencyOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(1))
	}
	if fs.NArg() == 1 {
		opts.tag = strings.TrimSpace(fs.Arg(0))
	}
	return opts, nil
}

func parseReadyOptions(args []string) (readyOptions, error) {
	fs := flag.NewFlagSet("zakopd ready", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := readyOptions{
		configPath: config.DefaultPath,
		timeout:    30 * time.Second,
	}
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	fs.DurationVar(&opts.timeout, "timeout", opts.timeout, "maximum time to wait for end-to-end DNS readiness")
	fs.IntVar(&opts.dnsmasqPort, "dnsmasq-port", 0, "probe dnsmasq on the specified loopback port after reload")
	if err := fs.Parse(args); err != nil {
		return readyOptions{}, err
	}
	if fs.NArg() != 0 {
		return readyOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if opts.timeout <= 0 {
		return readyOptions{}, fmt.Errorf("ready timeout must be positive")
	}
	if opts.dnsmasqPort < 0 || opts.dnsmasqPort > 65535 {
		return readyOptions{}, fmt.Errorf("invalid dnsmasq port")
	}
	return opts, nil
}

func parseDownloadOptions(args []string) (downloadOptions, error) {
	fs := flag.NewFlagSet("zakopd download", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := downloadOptions{configPath: config.DefaultPath}
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	fs.StringVar(&opts.rawURL, "url", opts.rawURL, "HTTP(S) URL to download")
	fs.StringVar(&opts.outputPath, "output", opts.outputPath, "absolute output path")
	fs.StringVar(&opts.via, "via", opts.via, "download via direct or proxy")
	fs.StringVar(&opts.outbound, "outbound", opts.outbound, "custom outbound tag for proxy mode")
	if err := fs.Parse(args); err != nil {
		return downloadOptions{}, err
	}
	if fs.NArg() != 0 {
		return downloadOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	parsedURL, err := url.Parse(opts.rawURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return downloadOptions{}, fmt.Errorf("download requires a valid HTTP(S) -url")
	}
	if !filepath.IsAbs(opts.outputPath) {
		return downloadOptions{}, fmt.Errorf("download requires an absolute -output path")
	}
	return opts, nil
}

func parseOptions(command string, args []string, checkFlags bool) (options, error) {
	fs := flag.NewFlagSet("zakopd "+command, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := options{
		configPath: config.DefaultPath,
		outDir:     defaultOutDir,
	}
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	fs.StringVar(&opts.outDir, "out-dir", opts.outDir, "runtime output directory")
	if checkFlags {
		fs.BoolVar(&opts.skipRuntimeChecks, "skip-runtime-checks", false, "skip nft command validation")
	}
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() != 0 {
		return options{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return opts, nil
}

func parseImportOptions(args []string) (importOptions, error) {
	fs := flag.NewFlagSet("zakopd import-uri", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := importOptions{configPath: config.DefaultPath}
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	fs.StringVar(&opts.filePath, "file", opts.filePath, "file containing share links")
	if err := fs.Parse(args); err != nil {
		return importOptions{}, err
	}
	if opts.filePath == "" {
		return importOptions{}, fmt.Errorf("import-uri requires -file")
	}
	if fs.NArg() != 0 {
		return importOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return opts, nil
}

func parseSubscriptionOptions(args []string) (subscriptionOptions, error) {
	if len(args) == 0 || args[0] != "update" {
		return subscriptionOptions{}, fmt.Errorf("usage: zakopd subscriptions update [name] [options]")
	}
	fs := flag.NewFlagSet("zakopd subscriptions update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := subscriptionOptions{configPath: config.DefaultPath}
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	if err := fs.Parse(args[1:]); err != nil {
		return subscriptionOptions{}, err
	}
	if fs.NArg() > 1 {
		return subscriptionOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(1))
	}
	if fs.NArg() == 1 {
		opts.name = fs.Arg(0)
	}
	return opts, nil
}

func parseProviderOptions(args []string) (providerOptions, error) {
	if len(args) == 0 || args[0] != "update" {
		return providerOptions{}, fmt.Errorf("usage: zakopd providers update [name] [options]")
	}
	fs := flag.NewFlagSet("zakopd providers update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := providerOptions{configPath: config.DefaultPath}
	fs.BoolVar(&opts.deferApply, "defer", false, "apply a batch later with providers apply")
	fs.StringVar(&opts.configPath, "config", opts.configPath, "path to UCI config")
	if err := fs.Parse(args[1:]); err != nil {
		return providerOptions{}, err
	}
	if fs.NArg() > 1 {
		return providerOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(1))
	}
	if fs.NArg() == 1 {
		opts.name = fs.Arg(0)
	}
	return opts, nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: zakopd <version|core|check|compile|apply|status|debug|run|ready|xray-preview|xray-compile|xray-dns|import-uri|subscriptions|providers|download|outbounds|logs"+buildUsage+"> [options]")
}

func commandCheck(opts options) error {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return err
	}
	printWarnings(cfg)
	if !cfg.Main.Enabled {
		fmt.Println("config ok: zakop is disabled")
		return nil
	}

	dir, err := os.MkdirTemp("", "zakop-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	opts.outDir = dir
	_, _, corePath, err := compile(opts)
	if err != nil {
		return err
	}
	if !opts.skipRuntimeChecks {
		if err := requireCommand("nft"); err != nil {
			return err
		}
		if err := command("nft", "-c", "-f", nftPath(opts)).Run(); err != nil {
			return fmt.Errorf("nft validation failed: %w", err)
		}
	}
	if err := checkXray(xrayBin, corePath); err != nil {
		return err
	}
	fmt.Println("config ok")
	return nil
}

func commandApply(opts options) error {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return err
	}
	if !cfg.Main.Enabled {
		_ = deleteNftTable()
		_ = cleanupRouting(cfg.Main.Mark, cfg.Main.Table)
		fmt.Println("zakop is disabled; nft table and routing removed")
		return nil
	}
	lock, err := lockDir(opts.outDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	nftPath := nftPath(opts)
	err = xrayRuntime(cfg, opts, true)
	if err != nil {
		return err
	}
	if err := requireCommand("nft"); err != nil {
		return err
	}
	if err := requireCommand("ip"); err != nil {
		return err
	}
	if out, err := command("nft", "-c", "-f", nftPath).CombinedOutput(); err != nil {
		return fmt.Errorf("nft validation failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	_ = deleteNftTable()
	if out, err := command("nft", "-f", nftPath).CombinedOutput(); err != nil {
		return fmt.Errorf("nft apply failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err := ensureRouting(cfg.Main.Mark, cfg.Main.Table); err != nil {
		_ = deleteNftTable()
		_ = cleanupRouting(cfg.Main.Mark, cfg.Main.Table)
		return err
	}
	fmt.Println("nft and routing applied")
	return nil
}

func printStatus(cfg config.Config) {
	fmt.Println(status.Summary(cfg, xrayBin))
}

func commandStatus(opts options) error {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return err
	}
	printStatus(cfg)
	return nil
}

func commandLogs(args []string) error {
	if len(args) == 0 || args[0] != runtimeCore {
		return fmt.Errorf("usage: zakopd logs %s [clear]", runtimeCore)
	}
	if len(args) > 2 {
		return fmt.Errorf("unexpected argument %q", args[2])
	}
	if len(args) == 2 {
		if args[1] != "clear" {
			return fmt.Errorf("unexpected argument %q", args[1])
		}
		if err := os.MkdirAll(filepath.Dir(coreLogPath), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(coreLogPath, nil, 0644); err != nil {
			return err
		}
		fmt.Println(runtimeCore + " log cleared")
		return nil
	}

	data, err := readFileTail(coreLogPath, 128<<10)
	if err != nil {
		return err
	}
	fmt.Print(string(data))
	return nil
}

func readFileTail(path string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 128 << 10
	}

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}

	var offset int64
	if st.Size() > maxBytes {
		offset = st.Size() - maxBytes
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}

	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		return append([]byte("[older log lines omitted]\n"), data...), nil
	}
	return data, nil
}

func commandRun(opts options) error {
	return runDNS(opts.configPath, xrayBin, opts.outDir)
}

func commandReady(opts readyOptions) error {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return err
	}
	if !cfg.Main.Enabled {
		return fmt.Errorf("zakop is disabled")
	}

	ctx, cancel := context.WithTimeout(context.Background(), opts.timeout)
	defer cancel()
	address := cfg.Main.DNSListen
	if opts.dnsmasqPort != 0 {
		address = net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.dnsmasqPort))
	}
	if err := dnsproxy.WaitReady(ctx, address); err != nil {
		return err
	}
	fmt.Println("DNS ready")
	return nil
}

func parseRuntimeLinks(text string) ([]importer.Node, string, error) {
	nodes, warning, err := xray.ParseSubscription(text)
	return nodes, xray.ImportReport(nodes, warning), err
}

func commandImportURI(opts importOptions) error {
	data, err := os.ReadFile(opts.filePath)
	if err != nil {
		return err
	}
	nodes, warning, err := parseRuntimeLinks(string(data))
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, warning)
	}
	count, err := importer.ApplyNodes(nodes, importer.ApplyOptions{
		ConfigPath: opts.configPath,
		Source:     "manual",
	})
	if err != nil {
		return err
	}
	fmt.Printf("imported nodes: %d\n", count)
	return nil
}

func commandSubscriptionsUpdate(opts subscriptionOptions) error {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return err
	}
	var matched int
	var updated int
	for _, sub := range cfg.Subscriptions {
		if opts.name != "" && sub.Name != opts.name {
			continue
		}
		matched++
		nodes, warning, err := subscriptionNodes(cfg, sub)
		if err != nil {
			return fmt.Errorf("subscription %s: %w", sub.Name, err)
		}
		if warning != "" {
			fmt.Fprintln(os.Stderr, warning)
		}
		count, err := importer.ApplyNodes(nodes, importer.ApplyOptions{
			ConfigPath:   opts.configPath,
			Source:       sub.Name,
			Subscription: true,
			Replace:      true,
		})
		if err != nil {
			return fmt.Errorf("subscription %s: %w", sub.Name, err)
		}
		fmt.Printf("subscription %s: imported nodes: %d\n", sub.Name, count)
		updated += count
	}
	if matched == 0 {
		if opts.name != "" {
			return fmt.Errorf("subscription %q not found", opts.name)
		}
		return fmt.Errorf("no subscriptions configured")
	}
	fmt.Printf("subscriptions updated nodes: %d\n", updated)
	return nil
}

func commandProvidersUpdate(opts providerOptions) error {
	cfg, err := loadConfigForManagement(opts.configPath)
	if err != nil {
		return err
	}
	var matched, saved, updated int
	var failures []error
	for _, p := range cfg.Providers {
		if opts.name != "" && p.Name != opts.name {
			continue
		}
		matched++
		count, err := updateProvider(opts.configPath, cfg, p)
		if err != nil {
			failures = append(failures, fmt.Errorf("provider %s: %w", p.Name, err))
			continue
		}
		saved++
		fmt.Printf("provider %s: updated items: %d\n", p.Name, count)
		updated += count
	}
	if matched == 0 {
		if opts.name != "" {
			return fmt.Errorf("provider %q not found", opts.name)
		}
		return fmt.Errorf("no providers configured")
	}
	if saved > 0 && !opts.deferApply && opts.configPath == config.DefaultPath && cfg.Main.Enabled {
		if err := notifyProviders(defaultOutDir); err != nil {
			failures = append(failures, err)
		}
	}
	fmt.Printf("providers updated items: %d\n", updated)
	return errors.Join(failures...)
}

func updateProvider(path string, cfg config.Config, p config.Provider) (int, error) {
	if p.Source != "script" && strings.TrimSpace(p.URL) == "" {
		return 0, errors.New("url is required")
	}
	if p.Source == "script" && strings.TrimSpace(p.ScriptPath) == "" {
		return 0, errors.New("script_path is required")
	}
	body, err := fetchProvider(cfg, p)
	if err != nil {
		return 0, err
	}
	items, err := provider.NormalizeDownloadedList(p, body)
	if err != nil {
		return 0, err
	}
	return len(items), saveProvider(path, p, items)
}

func commandDebug(opts options) error {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return err
	}
	fmt.Println("=== zakop config ===")
	fmt.Printf("config: %s\n", opts.configPath)
	fmt.Printf("outbounds: %s\n", status.OutboundsSummary(cfg))
	printWarnings(cfg)
	fmt.Println("=== DNS summary ===")
	printDNSSummary(cfg)
	fmt.Println("=== update transport ===")
	fmt.Printf("update_via: %s\n", cfg.Main.UpdateVia)
	if cfg.Main.UpdateOutbound != "" {
		fmt.Printf("update_outbound: %s\n", cfg.Main.UpdateOutbound)
	}
	fmt.Println("=== generated files ===")
	printPath("nft", nftPath(opts))
	printPath("xray", filepath.Join(opts.outDir, "xray.json"))
	printPath("routing", filepath.Join(opts.outDir, "routing.lua"))
	fmt.Println("=== lan scope ===")
	fmt.Printf("lan_subnets4: %s\n", debugList(cfg.Main.LANSubnets))
	fmt.Printf("lan_ifaces: %s\n", debugList(cfg.Main.LANIfaces))
	fmt.Println("=== zakopd status ===")
	printStatus(cfg)
	fmt.Println("=== nft table ===")
	printCommand("nft", "list", "table", "inet", "zakop")
	fmt.Println("=== ip rules ===")
	printCommand("ip", "-4", "rule", "show")
	fmt.Println("=== ip route table ===")
	printCommand("ip", "-4", "route", "show", "table", strconv.Itoa(cfg.Main.Table))
	fmt.Println("=== processes ===")
	printCommand("sh", "-c", "ps w | grep -E 'zakopd|xray' | grep -v grep")
	fmt.Println("=== listeners ===")
	if _, err := exec.LookPath("ss"); err == nil {
		printCommand("sh", "-c", "ss -lnp | grep -E '5353|15353|15354|15355|16001' || true")
	} else {
		printCommand("sh", "-c", "netstat -lnp 2>/dev/null | grep -E '5353|15353|15354|15355|16001' || netstat -ln 2>/dev/null | grep -E '5353|15353|15354|15355|16001' || true")
	}
	return nil
}

func printDNSSummary(cfg config.Config) {
	upstream := cfg.Main.DNSUpstream()
	fmt.Printf("dns_listen: %s\n", cfg.Main.DNSListen)
	fmt.Printf("real_dns_mode: %s\n", cfg.Main.RealDNSMode)
	if strings.TrimSpace(cfg.Main.RealDNSOutbound) != "" {
		fmt.Printf("real_dns_outbound: %s\n", cfg.Main.RealDNSOutbound)
	}
	fmt.Printf("real_dns_transport: %s\n", upstream.Protocol)
	fmt.Printf("real_dns_server: %s\n", upstream.Address())
	if upstream.TLSName != "" {
		fmt.Printf("real_dns_server_name: %s\n", upstream.TLSName)
	}
	if upstream.Protocol == "https" {
		fmt.Printf("real_dns_path: %s\n", upstream.Path)
	}
	fmt.Printf("dns_server fakeip: listener=%s tag=fakeip\n", cfg.Main.CoreDNSFakeIPAddr())
	fmt.Printf("dns_server real-direct: listener=%s tag=real-direct dial=direct\n", cfg.Main.CoreDNSRealDirectAddr())
	realProxyDial := xray.DNSProxyOutbound(cfg)
	fmt.Printf("dns_server real-proxy: listener=%s tag=real-proxy dial=%s\n", cfg.Main.CoreDNSRealProxyAddr(), realProxyDial)
}

func debugList(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.Join(values, ",")
}

const happAgent = "Happ/2.0 zakopW/1"

func subscriptionNodes(cfg config.Config, sub config.Subscription) ([]importer.Node, string, error) {
	body, err := fetchSubscription(cfg, sub, "zakop/1")
	if err != nil {
		return nil, "", err
	}
	nodes, warning, err := xray.ParseSubscription(string(body))
	if err != nil {
		return nil, "", err
	}
	var placeholders []int
	for i, n := range nodes {
		if importer.NumericServer(n.Outbound.Server) {
			placeholders = append(placeholders, i)
		}
	}
	if len(placeholders) > 0 {
		nodes, warning = mergeHapp(cfg, sub, nodes, placeholders, warning)
	}
	return nodes, xray.ImportReport(nodes, warning), nil
}

func mergeHapp(cfg config.Config, sub config.Subscription, nodes []importer.Node, placeholders []int, warning string) ([]importer.Node, string) {
	data, err := fetchSubscription(cfg, sub, happAgent)
	var extra, groups []importer.Node
	var reason string
	confirmed := map[string]bool{}
	if err != nil {
		// Transport errors can contain the subscription URL.
		reason = "download failed"
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			reason += fmt.Sprintf(" (curl exit %d)", exit.ExitCode())
		}
	} else {
		extra, reason, err = xray.ParseHapp(string(data))
		if err != nil {
			reason = err.Error()
		}
		for _, n := range extra {
			if n.Outbound.Type == "balancer" {
				groups = append(groups, n)
			} else if importer.NumericServer(n.Outbound.Server) {
				confirmed[n.Outbound.Label] = true
			}
		}
		if reason == "" && len(groups) == 0 {
			reason = "response contains no balancers"
		}
	}
	existing := map[string]config.Outbound{}
	for _, o := range cfg.Outbounds {
		if o.Subscription == sub.Name && o.Type == "balancer" {
			existing[o.Label] = o
		}
	}
	if reason != "" {
		warning = strings.TrimSpace(warning + " Happ/2.0: " + reason)
	}
	for _, i := range placeholders {
		label := nodes[i].Outbound.Label
		index := -1
		for j, g := range groups {
			if g.Outbound.Label == label {
				index = j
				break
			}
		}
		if index < 0 && reason == "" && len(placeholders) == 1 && len(groups) == 1 && !confirmed[label] {
			index = 0
		}
		if index < 0 {
			if err == nil {
				nodes[i].Outbound.Subscription = sub.Name
			}
			continue
		}
		groups[index].Outbound.Label = label
		nodes[i] = groups[index]
		groups = append(groups[:index], groups[index+1:]...)
	}
	nodes = append(nodes, groups...)
	// A group may exist only in the structured response. Keep its saved
	// profile too when that response is incomplete.
	for i, n := range nodes {
		old, ok := existing[n.Outbound.Label]
		if !ok {
			continue
		}
		var issue string
		switch {
		case n.Outbound.Type == "balancer":
			if e := xray.ValidateProfile(n.Outbound); e != nil && xray.ValidateProfile(old) == nil {
				issue = e.Error()
			}
		case importer.NumericServer(n.Outbound.Server):
			issue = "no matching balancer label"
			if confirmed[n.Outbound.Label] {
				issue = "server returned a numeric placeholder"
			}
		default:
			continue
		}
		delete(existing, old.Label)
		if issue != "" {
			nodes[i] = importer.Node{Outbound: old}
			warning += fmt.Sprintf(" Happ/2.0: kept balancer %s (%s)", old.Tag, issue)
		}
	}
	if reason != "" {
		for _, old := range cfg.Outbounds {
			if saved, ok := existing[old.Label]; ok && saved.Tag == old.Tag {
				nodes = append(nodes, importer.Node{Outbound: old})
				warning += fmt.Sprintf(" Happ/2.0: kept balancer %s", old.Tag)
			}
		}
	}
	return nodes, strings.TrimSpace(warning)
}

func fetchSubscription(cfg config.Config, sub config.Subscription, agent string) ([]byte, error) {
	switch sub.UpdateVia {
	case "", "direct":
		return fetchWithAgent(sub.URL, "", agent)
	case "proxy":
		return withTemporaryProxy(cfg, sub.UpdateOutbound, func(proxy string) ([]byte, error) { return fetchWithAgent(sub.URL, proxy, agent) })
	default:
		return nil, fmt.Errorf("unsupported update_via %q", sub.UpdateVia)
	}
}

func fetchProvider(cfg config.Config, p config.Provider) ([]byte, error) {
	switch p.Source {
	case "", "url":
	case "script":
		return fetchProviderWithScript(cfg, p)
	default:
		return nil, fmt.Errorf("unsupported provider source %q", p.Source)
	}
	switch p.UpdateVia {
	case "", "direct":
		return fetchURLWithCurl(p.URL, "")
	case "proxy":
		return fetchURLViaProxy(cfg, p.URL, p.UpdateOutbound)
	default:
		return nil, fmt.Errorf("unsupported update_via %q", p.UpdateVia)
	}
}

func fetchURLViaProxy(cfg config.Config, rawURL string, updateOutbound string) ([]byte, error) {
	return withTemporaryProxy(cfg, updateOutbound, func(proxy string) ([]byte, error) {
		return fetchURLWithCurl(rawURL, proxy)
	})
}

func commandDownload(opts downloadOptions) error {
	cfg, err := loadConfigForManagement(opts.configPath)
	if err != nil {
		return err
	}
	via := strings.TrimSpace(opts.via)
	if via == "" {
		via = cfg.Main.UpdateVia
	}
	outbound := strings.TrimSpace(opts.outbound)
	if outbound == "" {
		outbound = cfg.Main.UpdateOutbound
	}
	switch via {
	case "", "direct":
		return downloadURLToFile(opts.rawURL, opts.outputPath, "")
	case "proxy":
		return withTemporaryProxyDo(cfg, outbound, func(proxy string) error {
			return downloadURLToFile(opts.rawURL, opts.outputPath, proxy)
		})
	default:
		return fmt.Errorf("unsupported update_via %q", via)
	}
}

type outboundLatencyItem struct {
	outbound config.Outbound
}

// Check the saved profiles with the same converter as startup. Never send
// the generated settings (including credentials) to the browser.
func outboundProblems(nodes []config.Outbound) map[string]string {
	problems := make(map[string]string)
	for _, o := range nodes {
		if err := xray.ValidateProfile(o); err != nil {
			problems[o.Tag] = err.Error()
		}
	}
	return problems
}

func commandOutboundsLatency(opts outboundLatencyOptions) error {
	cfg, err := loadConfigForManagement(opts.configPath)
	if err != nil {
		return err
	}
	if err := requireCommand("curl"); err != nil {
		return err
	}
	if _, err := exec.LookPath(xrayBin); err != nil {
		return err
	}

	items := make([]outboundLatencyItem, 0, len(cfg.EnabledCustomOutbounds()))
	for _, outbound := range cfg.EnabledCustomOutbounds() {
		if opts.tag != "" && outbound.Tag != opts.tag {
			continue
		}
		items = append(items, outboundLatencyItem{outbound: outbound})
	}
	if len(items) == 0 {
		if opts.tag != "" {
			return fmt.Errorf("outbound %q not found", opts.tag)
		}
		return fmt.Errorf("no custom outbounds configured")
	}

	results := make([]outboundLatencyResult, 0, len(items))
	var progressMu sync.Mutex
	var progressResults []outboundLatencyResult
	onResult := func(result outboundLatencyResult) {
		if !opts.progress {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		progressResults = append(progressResults, result)
		_ = json.NewEncoder(os.Stdout).Encode(outboundLatencyReport{Target: latencyTestURL, Results: progressResults})
	}
	problems := outboundProblems(cfg.EnabledCustomOutbounds())
	compatible := items[:0]
	for _, item := range items {
		o := item.outbound
		if reason := problems[o.Tag]; reason != "" {
			result := outboundLatencyResult{Tag: o.Tag, Label: o.Label, Server: o.Server, Error: reason}
			results = append(results, result)
			onResult(result)
		} else {
			compatible = append(compatible, item)
		}
	}
	items = compatible
	const batchSize = 32
	for start := 0; start < len(items); {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		// A native balancer has its own probe policy and may expand into many servers.
		for i := start; i < end; i++ {
			if items[i].outbound.Type == "balancer" {
				end = max(start+1, i)
				break
			}
		}
		batchResults, err := testOutboundLatencyBatch(items[start:end], onResult)
		if err != nil {
			return err
		}
		results = append(results, batchResults...)
		start = end
	}

	sort.SliceStable(results, func(i, j int) bool {
		if results[i].OK != results[j].OK {
			return results[i].OK
		}
		if results[i].OK && results[i].LatencyMS != results[j].LatencyMS {
			return results[i].LatencyMS < results[j].LatencyMS
		}
		return strings.ToLower(results[i].Label) < strings.ToLower(results[j].Label)
	})

	return json.NewEncoder(os.Stdout).Encode(outboundLatencyReport{
		Target:  latencyTestURL,
		Results: results,
	})
}

func testOutboundLatencyBatch(items []outboundLatencyItem, onResult func(outboundLatencyResult)) ([]outboundLatencyResult, error) {
	nodes := make([]config.Outbound, len(items))
	for i, item := range items {
		nodes[i] = item.outbound
	}
	var results []outboundLatencyResult
	err := withXrayClients(nodes, func(proxies []string) error {
		results = measureLatency(items, onResult, func(i int) (int64, error) { return xrayDelay(proxies[i], latencyTestURL) })
		return nil
	})
	return results, err
}

func measureLatency(items []outboundLatencyItem, onResult func(outboundLatencyResult), delay func(int) (int64, error)) []outboundLatencyResult {
	results := make([]outboundLatencyResult, len(items))
	for i, item := range items {
		results[i] = outboundLatencyResult{
			Tag:    item.outbound.Tag,
			Label:  firstNonEmptyString(item.outbound.Label, item.outbound.Tag),
			Server: fmt.Sprintf("%s:%d", item.outbound.Server, item.outbound.Port),
		}
	}

	// Keep one temporary core per batch and at most four active nodes.
	// Warm and measure each node together so slow nodes do not hold up results.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range items {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			_, err := delay(index)
			if err == nil {
				results[index].LatencyMS, err = delay(index)
			}
			if err != nil {
				results[index].Error = outboundLatencyError(err)
			} else {
				results[index].OK = true
			}
			if onResult != nil {
				onResult(results[index])
			}
		}(i)
	}
	wg.Wait()
	return results
}

func outboundLatencyError(err error) string {
	message := strings.TrimSpace(err.Error())
	if len(message) > 240 {
		message = message[:240]
	}
	return message
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func fetchProviderWithScript(cfg config.Config, p config.Provider) ([]byte, error) {
	switch p.UpdateVia {
	case "", "direct":
		return runProviderScript(p, "")
	case "proxy":
		return withTemporaryProxy(cfg, p.UpdateOutbound, func(proxy string) ([]byte, error) {
			return runProviderScript(p, proxy)
		})
	default:
		return nil, fmt.Errorf("unsupported update_via %q", p.UpdateVia)
	}
}

func withTemporaryProxy(cfg config.Config, updateOutbound string, fn func(proxy string) ([]byte, error)) ([]byte, error) {
	var result []byte
	err := withTemporaryProxyDo(cfg, updateOutbound, func(proxy string) error {
		var err error
		result, err = fn(proxy)
		return err
	})
	return result, err
}

func withTemporaryProxyDo(cfg config.Config, updateOutbound string, fn func(proxy string) error) error {
	candidates := cfg.OutboundCandidateTags(updateOutbound)
	if len(candidates) == 0 {
		return fmt.Errorf("update_via proxy requires update_outbound or at least one custom outbound")
	}
	var failures []string
	for _, candidate := range candidates {
		if err := withTemporaryProxyCandidate(cfg, candidate, fn); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", candidate, err))
			continue
		}
		return nil
	}
	return fmt.Errorf("all outbound candidates failed: %s", strings.Join(failures, "; "))
}

func withTemporaryProxyCandidate(cfg config.Config, updateOutbound string, fn func(proxy string) error) error {
	for _, node := range cfg.EnabledCustomOutbounds() {
		if node.Tag == updateOutbound {
			return withXrayClients([]config.Outbound{node}, func(urls []string) error { return fn(urls[0]) })
		}
	}
	return fmt.Errorf("missing Xray outbound %q", updateOutbound)
}

func runProviderScript(p config.Provider, proxy string) ([]byte, error) {
	const (
		maxStdout = 16 << 20
		maxStderr = 64 << 10
	)

	dir, err := os.MkdirTemp("", "zakop-provider-script-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	outputPath := filepath.Join(dir, "output.txt")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, p.ScriptPath)
	cmd.Env = providerScriptEnv(p, proxy, outputPath)

	var stdout cappedBuffer
	var stderr cappedBuffer
	stdout.limit = maxStdout
	stderr.limit = maxStderr
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("script timed out")
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("script failed: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("script failed: %w", err)
	}
	if data, ok, err := readProviderScriptOutput(outputPath, maxStdout); err != nil {
		return nil, err
	} else if ok {
		return data, nil
	}
	if stdout.truncated {
		return nil, fmt.Errorf("script output is too large")
	}
	return append([]byte(nil), stdout.Bytes()...), nil
}

func readProviderScriptOutput(path string, maxSize int64) ([]byte, bool, error) {
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if st.Size() == 0 {
		return nil, false, nil
	}
	if st.Size() > maxSize {
		return nil, false, fmt.Errorf("script output file is too large")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func providerScriptEnv(p config.Provider, proxy string, outputPath string) []string {
	env := append([]string{}, os.Environ()...)
	env = append(env,
		"ZAKOP_PROVIDER_NAME="+p.Name,
		"ZAKOP_PROVIDER_LABEL="+p.Label,
		"ZAKOP_PROVIDER_TYPE="+p.Type,
		"ZAKOP_PROVIDER_URL="+p.URL,
		"ZAKOP_PROVIDER_CACHE="+p.CachePath(),
		"ZAKOP_PROVIDER_OUTPUT="+outputPath,
		"ZAKOP_PROVIDER_UPDATE_VIA="+p.UpdateVia,
	)
	if proxy != "" {
		env = append(env,
			"ZAKOP_PROVIDER_PROXY="+proxy,
			"HTTP_PROXY="+proxy,
			"HTTPS_PROXY="+proxy,
			"ALL_PROXY="+proxy,
			"http_proxy="+proxy,
			"https_proxy="+proxy,
			"all_proxy="+proxy,
			"NO_PROXY=127.0.0.1,localhost,::1",
			"no_proxy=127.0.0.1,localhost,::1",
		)
	}
	return env
}

type cappedBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.Buffer.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.Buffer.Write(p)
	return len(p), nil
}

func fetchURLWithCurl(rawURL string, proxy string) ([]byte, error) {
	return fetchWithAgent(rawURL, proxy, "zakop/1")
}
func fetchWithAgent(rawURL, proxy, agent string) ([]byte, error) {
	if err := requireCommand("curl"); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "zakop-subscription-curl-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	const maxBody = 16 << 20
	outPath := filepath.Join(dir, "subscription.txt")
	args := []string{
		"--disable", "--globoff", "--proto", "=http,https", "-fsSL",
		"--connect-timeout", "15",
		"--max-time", "60",
		"--max-filesize", strconv.Itoa(maxBody),
		"--user-agent", agent,
		"--output", outPath,
	}
	if agent == happAgent {
		args = append(args, "--header", "Accept: application/json")
	}
	if proxy != "" {
		args = append(args, "--noproxy", "", "--proxy", proxy)
	} else {
		args = append(args, "--noproxy", "*")
	}
	args = append(args, "--url", rawURL)

	out, err := command("curl", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("curl failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	st, err := os.Stat(outPath)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxBody {
		return nil, fmt.Errorf("subscription response is too large")
	}
	return os.ReadFile(outPath)
}

func downloadURLToFile(rawURL string, outputPath string, proxy string) error {
	if err := requireCommand("curl"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return err
	}
	tmp := outputPath + ".tmp"
	_ = os.Remove(tmp)
	defer os.Remove(tmp)

	const maxBody = 64 << 20
	args := []string{
		"-fsSL",
		"--connect-timeout", "15",
		"--max-time", "300",
		"--max-filesize", strconv.Itoa(maxBody),
		"--user-agent", "zakop/1",
		"--output", tmp,
	}
	if proxy != "" {
		args = append(args, "--noproxy", "", "--proxy", proxy)
	} else {
		args = append(args, "--noproxy", "*")
	}
	args = append(args, rawURL)

	out, err := command("curl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("curl failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	st, err := os.Stat(tmp)
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return fmt.Errorf("downloaded file is empty")
	}
	if st.Size() > maxBody {
		return fmt.Errorf("downloaded file is too large")
	}
	if err := os.Chmod(tmp, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, outputPath)
}

func freeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func waitForPort(port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", addr)
}

func loadConfigForManagement(path string) (config.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return config.Config{}, err
	}
	return config.Parse(string(data))
}

func compileNFT(cfg config.Config) (string, error) {
	cidrs, err := provider.LoadRuleCIDRs(cfg)
	if err != nil {
		return "", err
	}
	return nft.Generate(nft.Input{Config: cfg, RuleCIDRs: cidrs})
}

func compile(opts options) (config.Config, string, string, error) {
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		return config.Config{}, "", "", err
	}
	err = xrayRuntime(cfg, opts, false)
	return cfg, nftPath(opts), filepath.Join(opts.outDir, "xray.json"), err
}

func nftPath(opts options) string {
	return filepath.Join(opts.outDir, nftFileName)
}

func requireCommand(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("required command %q not found", name)
	}
	return nil
}

func command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = os.Environ()
	return cmd
}

func ensureRouting(mark string, table int) error {
	cfg := tproxy.Config{Mark: mark, Table: table}
	rules, routes, err := readRoutingState(cfg)
	if err != nil {
		return err
	}
	for _, c := range tproxy.PlanEnsure(rules, routes, cfg) {
		if out, err := command(c.Name, c.Args...).CombinedOutput(); err != nil {
			if strings.Contains(string(out), "File exists") {
				continue
			}
			return fmt.Errorf("%s %s failed: %w: %s", c.Name, strings.Join(c.Args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func readRoutingState(cfg tproxy.Config) (string, string, error) {
	rules, err := command("ip", "-4", "rule", "show").Output()
	if err != nil {
		return "", "", fmt.Errorf("ip rule show failed: %w", err)
	}
	routes, err := command("ip", "-4", "route", "show", "table", fmt.Sprintf("%d", cfg.Table)).CombinedOutput()
	if err != nil {
		if tproxy.RouteTableMissing(string(routes), exitCode(err)) {
			return string(rules), "", nil
		}
		return "", "", fmt.Errorf("ip route show table %d failed: %w", cfg.Table, err)
	}
	return string(rules), string(routes), nil
}

func deleteNftTable() error {
	_ = requireCommand("nft")
	_, err := command("nft", "delete", "table", "inet", "zakop").CombinedOutput()
	return err
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func printPath(label string, path string) {
	if st, err := os.Stat(path); err == nil {
		fmt.Printf("%s: %s exists size=%d\n", label, path, st.Size())
		return
	}
	fmt.Printf("%s: %s missing\n", label, path)
}

func printCommand(name string, args ...string) {
	out, err := exec.Command(name, args...).CombinedOutput()
	if len(out) > 0 {
		fmt.Print(string(out))
	}
	if err != nil {
		fmt.Printf("%s %s: %v\n", name, strings.Join(args, " "), err)
	}
}

func printWarnings(cfg config.Config) {
	for _, warning := range cfg.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
}

func cleanupRouting(mark string, table int) error {
	if err := requireCommand("ip"); err != nil {
		return err
	}
	cfg := tproxy.Config{Mark: mark, Table: table}
	for {
		rules, routes, err := readRoutingState(cfg)
		if err != nil {
			return err
		}
		commands := tproxy.PlanCleanup(rules, routes, cfg)
		if len(commands) == 0 {
			return nil
		}
		for _, c := range commands {
			if out, err := command(c.Name, c.Args...).CombinedOutput(); err != nil {
				return fmt.Errorf("%s %s failed: %w: %s", c.Name, strings.Join(c.Args, " "), err, strings.TrimSpace(string(out)))
			}
		}
	}
}
