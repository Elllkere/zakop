package openwrt

import (
	"os"
	"strings"
	"testing"
)

func installerFunctions(t *testing.T, names ...string) string {
	t.Helper()
	data, err := os.ReadFile("../../embedded/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	var functions strings.Builder
	for _, name := range names {
		start := strings.Index(string(data), name+"() {")
		if start < 0 {
			t.Fatalf("missing function %s", name)
		}
		end := strings.Index(string(data[start:]), "\n}\n\n")
		if end < 0 {
			t.Fatalf("unterminated function %s", name)
		}
		functions.Write(data[start : start+end+3])
	}
	return functions.String()
}
