package xray

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elllkere/zakop/internal/config"
)

func poolPorts(t *testing.T) int {
	t.Helper()
	for range 20 {
		ln := tcpListener(t)
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		if port > 65533 {
			continue
		}
		a, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port+1))
		if err != nil {
			continue
		}
		b, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port+2))
		a.Close()
		if err == nil {
			b.Close()
			return port
		}
	}
	t.Fatal("no local ports for test")
	return 0
}

func TestCoreStrictPriority(t *testing.T) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("set XRAY_BIN to test pool failover")
	}
	var healthy [2]atomic.Bool
	cfg := config.Defaults()
	cfg.Main.FakeIPEnabled = false
	cfg.Main.PoolController = fmt.Sprintf("127.0.0.1:%d", poolPorts(t))
	pool := config.OutboundPool{Tag: "preferred", Outbounds: []string{"edge", "edge2"}, CheckURL: "http://probe.invalid/ping", CheckInterval: 30}
	cfg.OutboundPools = []config.OutboundPool{pool}
	for _, tag := range pool.Outbounds {
		cfg.Outbounds = append(cfg.Outbounds, config.Outbound{Tag: tag, Type: "trojan", Enabled: true, Server: "127.0.0.1", Port: 443, Password: "dummy"})
	}
	path := filepath.Join(t.TempDir(), "routing.lua")
	doc, script, err := BuildRouter(cfg, nil, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, script, 0600); err != nil {
		t.Fatal(err)
	}
	// Keep the generated pool tag, replacing privileged ingress with a test tunnel.
	ln := tcpListener(t)
	tag := doc.Inbounds[2]["tag"]
	doc.Inbounds = append(doc.Inbounds[len(doc.Inbounds)-2:], object{"tag": tag, "protocol": "tunnel", "listen": "127.0.0.1", "port": ln.Addr().(*net.TCPAddr).Port,
		"settings": object{"network": "tcp", "address": "192.0.2.10", "port": 80}})
	for i, name := range pool.Outbounds {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !healthy[i].Load() {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, name)
		}))
		defer s.Close()
		doc.Outbounds[i+1] = object{"tag": name, "protocol": "freedom", "settings": object{"redirect": s.Listener.Addr().String(),
			"finalRules": []object{{"action": "allow", "ip": []string{"127.0.0.1"}, "port": s.Listener.Addr().(*net.TCPAddr).Port}}}}
	}
	ln.Close()
	startTestCore(t, bin, doc)
	manager, err := NewPoolManager(cfg, bin, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := manager.API.Selected(ctx, pool.Tag); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		a, b bool
		want string
	}{{true, true, "edge"}, {false, true, "edge2"}, {false, false, ""}, {true, true, "edge"}} {
		healthy[0].Store(step.a)
		healthy[1].Store(step.b)
		got, err := manager.Check(ctx, pool)
		if got != step.want || (err != nil) != (step.want == "") {
			t.Fatalf("step %+v: %q, %v", step, got, err)
		}
		if step.want == "" {
			if got, err := manager.API.Selected(ctx, pool.Tag); err != nil || got != "edge2" {
				t.Fatalf("lost previous selection: %q %v", got, err)
			}
			continue
		}
		client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != step.want {
			t.Fatalf("traffic reached %q, want %q: %v", body, step.want, err)
		}
	}
}
