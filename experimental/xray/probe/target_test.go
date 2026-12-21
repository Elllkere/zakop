package probe

import (
	"fmt"
	"testing"
)

func TestValidURL(t *testing.T) {
	for _, raw := range []string{"https://example.test/generate_204", "http://1.1.1.1:8080/", "https://check.example.com./?x=1"} {
		if !ValidURL(raw) {
			t.Errorf("rejected %s", raw)
		}
	}
	for _, raw := range []string{"", "file:///etc/hosts", "ftp://example.com", "http://root:pass@example.com", "http://router.lan", "https://localhost.", "https://router.home.arpa", "http://[::1]", "http://[::ffff:127.0.0.1]", "http://120:443", "http://127.1", "http://example.test:0", "http://example.test:65536", "https://example.test/#ignore", "https://bad-.test"} {
		if ValidURL(raw) {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestBlockResolvedDestination(t *testing.T) {
	for _, addr := range []string{"0.0.0.0", "10.0.0.1", "127.0.0.1", "192.168.1.1", "172.16.0.1", "100.64.0.1", "169.254.169.254", "198.18.0.8", "224.1.1.1", "240.0.0.1", "192.0.2.1", "[::1]", "[::ffff:127.0.0.1]"} {
		err := checkAddress("tcp4", addr+":443", nil)
		if ValidURL("https://"+addr) || !Blocked(fmt.Errorf("dial: %w", err)) {
			t.Errorf("accepted %s", addr)
		}
	}
}
