package marketplace

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
)

type agentBindings struct {
	Version  int
	Upstream map[string]map[string]string
	Aliases  map[string]string
}

// 身份映射只来自同一官方快照。历史别名挂在目标入口上，不复制卡片。
func applyBindings(root string, rows []protocol.RegistryEntry) error {
	path := root + "/catalog/agent-bindings.json"
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	if !resolvedPathWithinRoot(root, path) {
		return invalidSource("binding path")
	}
	raw, err := os.ReadFile(path)
	var b agentBindings
	if err != nil || !uniqueJSON(raw) || json.Unmarshal(raw, &b) != nil || b.Version != 1 {
		return invalidSource("agent bindings")
	}
	return b.bind(rows)
}

func (b agentBindings) bind(rows []protocol.RegistryEntry) error {
	targets := map[string]*protocol.PluginExpert{}
	for i := range rows {
		r := &rows[i]
		if r.Type == "plugin" && len(r.Upstream) > 0 {
			for _, id := range slices.Sorted(maps.Keys(b.Upstream[r.Name])) {
				name := b.Upstream[r.Name][id]
				if id == "" || name == "" || strings.Contains(id, ":") {
					return invalidSource("invalid expert binding")
				}
				r.Experts = append(r.Experts, protocol.PluginExpert{ID: id, Type: "agent", EntryAgent: name, DisplayName: map[string]string{"en": id}, Description: map[string]string{"zh": r.SummaryZh}, Members: []string{name}})
			}
		}
		for j := range r.Experts {
			e := &r.Experts[j]
			targets[r.Name+":"+e.ID] = e
		}
	}
	if err := b.attach(targets); err != nil {
		return err
	}
	return persistAliases(rows)
}

func (b agentBindings) attach(targets map[string]*protocol.PluginExpert) error {
	for _, from := range slices.Sorted(maps.Keys(b.Aliases)) {
		to := b.Aliases[from]
		if strings.Count(from, ":") != 1 || targets[from] != nil || targets[to] == nil || b.Aliases[to] != "" {
			return invalidSource("invalid agent alias " + from)
		}
		targets[to].Aliases = append(targets[to].Aliases, from)
	}
	return nil
}

func bindExternal(p *pluginspec.Plugin, entries []protocol.PluginExpert) error {
	for _, s := range p.Skills {
		if s.Hooks != nil || s.Shell != "" {
			return invalidSource("技能声明了额外的执行权限，需要单独审查")
		}
	}
	if len(entries) == 0 {
		return nil
	}
	names := map[string]int{}
	for _, a := range p.Agents {
		if a.Format == pluginspec.AgentFormatClaude && a.Fields["name"] == a.Name {
			names[a.Name]++
		}
	}
	for _, e := range entries {
		if names[e.EntryAgent] != 1 {
			return invalidSource("missing or ambiguous YAML agent " + e.EntryAgent)
		}
	}
	p.Experts = entries
	return nil
}

func persistAliases(rows []protocol.RegistryEntry) error {
	for i, r := range rows {
		if len(r.Entry) == 0 {
			continue
		}
		aliases := map[string][]string{}
		for _, e := range r.Experts {
			if len(e.Aliases) > 0 {
				aliases[e.ID] = e.Aliases
			}
		}
		if len(aliases) == 0 {
			continue
		}
		var entry pluginspec.MarketplaceEntry
		if json.Unmarshal(r.Entry, &entry) != nil {
			return invalidSource("invalid target package")
		}
		entry.ExpertAliases = aliases
		data, err := json.Marshal(entry)
		if err != nil {
			return invalidSource("invalid alias metadata")
		}
		rows[i].Entry = data
	}
	return nil
}
