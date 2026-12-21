package xray

import (
	"encoding/json"
	"fmt"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

// HTTPClients multiplexes one temporary process across a latency batch.
// A listener is bound to exactly one node and has no direct fallback.
func HTTPClients(nodes []config.Outbound, ports []int) ([]byte, error) {
	if len(nodes) == 0 || len(nodes) != len(ports) {
		return nil, fmt.Errorf("Xray client ports and nodes must match")
	}
	var rules []object
	doc := Router{Routing: object{}, Log: object{"loglevel": "warning"}, Outbounds: []object{{"tag": "blocked", "protocol": "blackhole"}}}
	for i, o := range nodes {
		tag := fmt.Sprintf("node-%d", i)
		rule := object{"inboundTag": []string{tag}}
		if o.Type == "balancer" {
			if err := doc.addGroup(o, tag); err != nil {
				return nil, err
			}
			rule["balancerTag"] = tag
		} else {
			out, err := Outbound(importer.StoredProfile(o), tag)
			if err != nil {
				return nil, fmt.Errorf("outbound %q: %w", o.Tag, err)
			}
			doc.Outbounds = append(doc.Outbounds, out)
			rule["outboundTag"] = tag
		}
		doc.Inbounds = append(doc.Inbounds, object{"listen": "127.0.0.1", "port": ports[i], "protocol": "http", "tag": tag})
		rules = append(rules, rule)
	}
	doc.Routing["rules"] = rules
	return json.Marshal(doc)
}
