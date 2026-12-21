// Package probe is shared by the subscription converter and the bundled Xray.
// Only the optional, direct Internet connectivity check uses this dialer.
package probe

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
)

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

func public(ip netip.Addr) bool {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range reserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// ValidURL does no DNS or I/O when LuCI reads the saved configuration.
func ValidURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || strings.Contains(raw, "#") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return public(ip)
	}
	if !strings.Contains(host, ".") || len(host) > 253 || strings.Trim(host, ".0123456789") == "" {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".lan", ".internal", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	for _, part := range strings.Split(host, ".") {
		if len(part) < 1 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

var errLocal = errors.New("direct connectivity probe requires a public IPv4 destination")

// Control runs for each resolved socket address immediately before connect.
// Checking the dialer's actual address avoids a second, unchecked DNS lookup.
func checkAddress(_, address string, _ syscall.RawConn) error {
	dst, err := netip.ParseAddrPort(address)
	if err != nil || !public(dst.Addr()) {
		return errLocal
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.Contains(dst.Addr().AsSlice()) {
			return errLocal
		}
	}
	return nil
}

func DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	d := net.Dialer{Control: checkAddress}
	return d.DialContext(ctx, "tcp4", address)
}

// Blocked distinguishes a local destination from an Internet outage.
func Blocked(err error) bool {
	return errors.Is(err, errLocal)
}
