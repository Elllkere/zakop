package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPreviewPrivateFile(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "links")
	output := filepath.Join(dir, "profile.json")
	body := []byte("trojan://pass@127.0.0.1:443\nvless://a3482e88-686a-4a58-8126-99c9df64b060@127.0.0.1:443?type=xhttp&mode=stream-one")
	if err := os.WriteFile(input, body, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"xray-preview", "-file", input, "-out", output}
	if run(args) == nil {
		t.Fatal("selected profile implicitly")
	}
	if err := run(append(args, "-node", "2")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(output)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("private file missing")
	}
	if run(append(args, "-node", "1")) == nil {
		t.Fatal("overwrote existing output")
	}
	data, err := os.ReadFile(output)
	if err != nil || !bytes.Contains(data, []byte("stream-one")) || bytes.Contains(data, []byte("trojan")) {
		t.Fatal("wrong node")
	}
	if after, err := os.ReadFile(input); err != nil || !bytes.Equal(body, after) {
		t.Fatal("input changed")
	}
}

func TestImportUnsupportedKeepsEditableEntry(t *testing.T) {
	dir := t.TempDir()
	opts := importOptions{configPath: filepath.Join(dir, "zakop"), filePath: filepath.Join(dir, "links")}
	body := []byte("config outbound 'existing'\n option type 'trojan'\n option server '127.0.0.1'\n option port '443'\n option password 'secret'\n")
	if err := os.WriteFile(opts.configPath, body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opts.filePath, []byte("vless://secret@127.0.0.1:443?type=unsupported"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := commandImportURI(opts); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"xray-preview", "-config", opts.configPath, "-tag", "existing", "-out", filepath.Join(dir, "uci.json")}); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(opts.configPath); err != nil || !bytes.HasPrefix(after, body) || !bytes.Contains(after, []byte(`option import_error "unsupported transport"`)) || bytes.Contains(after, []byte("vless://")) {
		t.Fatal("existing configuration changed or unsupported entry lost")
	}
}
