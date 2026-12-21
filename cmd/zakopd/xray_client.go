package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/xray"
)

func withXrayClients(nodes []config.Outbound, fn func([]string) error) error {
	if _, err := exec.LookPath(xrayBin); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "zakop-xray-client-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var listeners []net.Listener
	release := func() {
		for _, l := range listeners {
			l.Close()
		}
		listeners = nil
	}
	defer release()
	var ports []int
	var urls []string
	for range nodes {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
		ports = append(ports, ln.Addr().(*net.TCPAddr).Port)
		urls = append(urls, "http://"+ln.Addr().String())
	}
	data, err := xray.HTTPClients(nodes, ports)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "client.json")
	if err := writePrivate(path, data); err != nil {
		return err
	}
	if err := checkXray(xrayBin, path); err != nil {
		return err
	}
	cmd := exec.Command(xrayBin, "run", "-config", path)
	release()
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	for _, port := range ports {
		if err := waitForPort(port, 5*time.Second); err != nil {
			return fmt.Errorf("temporary Xray: %w", err)
		}
	}
	return fn(urls)
}

func xrayDelay(proxy, target string) (int64, error) {
	out, err := command("curl", "--disable", "--silent", "--fail", "--noproxy", "", "--proxy", proxy, "--max-time", "10", "--output", "/dev/null", "--write-out", "%{time_total}", "--url", target).Output()
	if err != nil {
		return 0, fmt.Errorf("Xray URL test: %w", err)
	}
	elapsed, err := time.ParseDuration(strings.TrimSpace(string(out)) + "s")
	if err != nil {
		return 0, err
	}
	return max(int64(1), elapsed.Milliseconds()), nil
}
