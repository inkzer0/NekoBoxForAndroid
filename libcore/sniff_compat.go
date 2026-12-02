package libcore

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/route/rule"
	M "github.com/sagernet/sing/common/metadata"
)

// The upstream sniff action only detects protocol/domain. For enabled app
// markers, reserve an adjacent rule that restores the opt-in destination override.
// Consume only the explicit App marker; all other custom JSON stays subject
// to the official decoder without legacy-field rewriting.
func sniffCompatibility(config string) (string, []int, error) {
	if !strings.Contains(config, "_neko_sniff_override") {
		return config, nil, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(config), &root); err != nil {
		return "", nil, err
	}
	var route map[string]json.RawMessage
	if err := json.Unmarshal(root["route"], &route); err != nil {
		return "", nil, err
	}
	var rules []map[string]json.RawMessage
	if err := json.Unmarshal(route["rules"], &rules); err != nil {
		return "", nil, err
	}
	var indices []int
	expanded := make([]map[string]json.RawMessage, 0, len(rules))
	for index, item := range rules {
		expanded = append(expanded, item)
		marker, exists := item["_neko_sniff_override"]
		if !exists {
			continue
		}
		var enabled bool
		if err := json.Unmarshal(marker, &enabled); err != nil {
			return "", nil, err
		}
		var action string
		if err := json.Unmarshal(item["action"], &action); err != nil {
			return "", nil, err
		}
		if action != "sniff" {
			return "", nil, fmt.Errorf("route rule %d: sniff override requires a sniff action", index)
		}
		delete(item, "_neko_sniff_override")
		if enabled {
			indices = append(indices, len(expanded)-1)
			// Decode this placeholder through the official parser. Its Match is
			// replaced before startup, so it never triggers a second sniff.
			expanded = append(expanded, map[string]json.RawMessage{"action": json.RawMessage(`"sniff"`)})
		}
	}
	var err error
	route["rules"], err = json.Marshal(expanded)
	if err != nil {
		return "", nil, err
	}
	root["route"], err = json.Marshal(route)
	if err != nil {
		return "", nil, err
	}
	data, err := json.Marshal(root)
	return string(data), indices, err
}

// The router assigns the exact SnifferNames slice when it attempts this
// action, including on its UDP and fragmented-QUIC paths. Use a private
// backing array without changing the slice contents used for sniffing.
func applySniffCompatibility(router adapter.Router, indices []int) error {
	rules := router.Rules()
	for _, index := range indices {
		if index+1 >= len(rules) {
			return fmt.Errorf("sniff rule %d missing its companion", index)
		}
		action, ok := rules[index].Action().(*rule.RuleActionSniff)
		if !ok {
			return fmt.Errorf("route rule %d is not a sniff action", index)
		}
		if _, ok = rules[index+1].Action().(*rule.RuleActionSniff); !ok {
			return fmt.Errorf("route rule %d has an invalid sniff companion", index)
		}
		names := make([]string, len(action.SnifferNames), len(action.SnifferNames)+1)
		copy(names, action.SnifferNames)
		action.SnifferNames = names
		rules[index+1] = &sniffOverrideRule{Rule: rules[index+1], identity: &names[:1][0]}
	}
	return nil
}

type sniffOverrideRule struct {
	adapter.Rule
	identity *string
}

func (r *sniffOverrideRule) Match(metadata *adapter.InboundContext) bool {
	names := metadata.SnifferNames
	if cap(names) != 0 && &names[:1][0] == r.identity &&
		metadata.SniffError == nil && M.IsDomainName(metadata.Domain) {
		metadata.Destination = M.Socksaddr{
			Fqdn: metadata.Domain,
			Port: metadata.Destination.Port,
		}
	}
	// This companion performs only the opt-in metadata adjustment, then
	// lets the normal ordered route evaluation continue.
	return false
}
