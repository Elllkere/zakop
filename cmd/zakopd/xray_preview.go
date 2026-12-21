package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
	"github.com/elllkere/zakop/internal/xray"
)

func commandXrayPreview(args []string) error {
	fs := flag.NewFlagSet("zakopd xray-preview", flag.ContinueOnError)
	file := fs.String("file", "", "local subscription or share link")
	node := fs.Int("node", 0, "link number, starting at 1")
	cfgPath := fs.String("config", "", "read an existing zakop UCI file")
	tag := fs.String("tag", "", "concrete UCI outbound tag")
	port := fs.Int("port", 10808, "loopback SOCKS port")
	path := fs.String("out", "", "new private JSON file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *path == "" {
		return fmt.Errorf("xray-preview requires -out and either -file [-node N] or -config PATH -tag TAG")
	}

	var p importer.Profile
	switch {
	case *file != "" && *cfgPath == "" && *tag == "":
		var err error
		p, err = readXrayProfile(*file, *node)
		if err != nil {
			return err
		}
	case *file == "" && *node == 0 && *cfgPath != "" && *tag != "":
		cfg, err := config.LoadFile(*cfgPath)
		if err != nil {
			return err
		}
		for _, o := range cfg.EnabledCustomOutbounds() {
			if o.Tag == *tag {
				p = importer.StoredProfile(o)
				break
			}
		}
		if p.Outbound.Tag == "" {
			return fmt.Errorf("unknown concrete outbound")
		}
	default:
		return fmt.Errorf("use either -file [-node N] or -config PATH -tag TAG")
	}

	data, err := xray.Preview(p, *port)
	if err != nil {
		return err
	}
	return writePrivate(*path, data)
}

func readXrayProfile(file string, node int) (importer.Profile, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return importer.Profile{}, err
	}
	text := importer.SubscriptionText(string(data))
	if strings.HasPrefix(text, "[") || strings.HasPrefix(text, "{") {
		nodes, _, err := xray.ParseSubscription(text)
		if err != nil {
			return importer.Profile{}, err
		}
		if node == 0 && len(nodes) == 1 {
			node = 1
		}
		if node < 1 || node > len(nodes) {
			return importer.Profile{}, fmt.Errorf("found %d profiles, select one with -node", len(nodes))
		}
		return importer.StoredProfile(nodes[node-1].Outbound), nil
	}
	links := importer.SubscriptionLinks(text)
	if node == 0 && len(links) == 1 {
		node = 1
	}
	if node < 1 || node > len(links) {
		return importer.Profile{}, fmt.Errorf("found %d links, select one with -node (starting at 1)", len(links))
	}
	return importer.ParseProfile(links[node-1])
}

func writePrivate(path string, data []byte) error {
	// The output contains credentials. Never print it or follow an existing symlink.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}
