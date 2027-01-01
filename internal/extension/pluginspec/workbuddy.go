package pluginspec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/pkg/apperr"
)

const FormatWorkBuddy ManifestFormat = "workbuddy"

type buddyManifest struct {
	Name, Version, Description, ExpertType, AgentName, Avatar, Plugin string
	DisplayName, DisplayDescription, Profession, DefaultInitPrompt    map[string]string
	QuickPrompts, Agents, Skills, Dependencies, Rules                 json.RawMessage
	TeamInfo                                                          struct {
		LeadAgent    string
		MemberAgents []string
	}
	Members []struct{ ID string }
}

// 原始包采用单一清单，避免叠加其他布局里的可执行组件。
func nativeLayout(root string) (ManifestFormat, string) {
	const main = "plugin.json"
	const buddy = ".codebuddy-plugin/plugin.json"
	switch {
	case present(root, "com.doubao/workbench/manifest.json"):
		return "doubao", main
	case present(root, main):
		var keys map[string]json.RawMessage
		if readLocalJSON(root, main, &keys) == nil && keys["expertType"] != nil && keys["extensions"] == nil && keys["$schema"] == nil {
			return FormatWorkBuddy, main
		}
	case present(root, buddy):
		return FormatWorkBuddy, buddy
	}
	return "", ""
}

func present(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, rel))
	return !os.IsNotExist(err)
}

func readLocalJSON(root, rel string, v any) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ErrInvalidPlugin
	}
	defer dir.Close()
	info, err := dir.Stat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return ErrInvalidPlugin
	}
	data, err := dir.ReadFile(rel)
	if err != nil || json.Unmarshal(data, v) != nil {
		return ErrInvalidPlugin
	}
	return nil
}

func loadBuddy(root, path string) (*Plugin, error) {
	var w buddyManifest
	if readLocalJSON(root, path, &w) != nil || !validPluginName(w.Name) {
		return nil, ErrInvalidPlugin
	}
	p := &Plugin{Root: root, Name: w.Name, Version: w.Version, Description: w.Description, DisplayName: firstNonEmpty(w.DisplayName["zh"], w.DisplayName["en"], w.Name), Formats: []ManifestFormat{FormatWorkBuddy}, DefaultEnabled: true}
	var ds diagnostics
	doc := manifestDoc{format: FormatWorkBuddy, path: path, wire: manifestWire{Agents: w.Agents, Skills: w.Skills}}
	p.Agents = loadAgents(root, []manifestDoc{doc}, &ds)
	p.Skills = loadSkills(root, p.Name, []manifestDoc{doc}, &ds)
	if len(p.Skills) == 0 && len(p.Agents) == 0 && w.ExpertType == "" {
		p.Skills = buddyRuleCommands(root, w.Rules, &ds)
	}
	if w.Plugin != "" && w.Plugin != p.Name {
		ds.warnf("dependency", path, "workbuddy.plugin", "unbound plugin %q", w.Plugin)
	}
	if len(w.Dependencies) > 0 || len(w.Rules) > 0 || present(root, ".mcp.json") {
		ds.warnf("dependency", path, "workbuddy.dependencies", "no automatic rule injection or connector activation")
	}
	if present(root, ".claude-plugin/plugin.json") || present(root, ".codex-plugin/plugin.json") {
		ds.warnf("manifest", path, RuleManifestOverlay, "additional manifest ignored")
	}
	p.Experts = w.experts(p, path, &ds)
	p.Diagnostics = ds
	if p.isEmpty() {
		return p, apperr.Wrap(apperr.CodeInvalidInput, "no supported components", ErrInvalidPlugin)
	}
	return p, nil
}

func (w buddyManifest) experts(p *Plugin, path string, ds *diagnostics) []Expert {
	if w.ExpertType == "" {
		return nil
	}
	known := map[string]AgentFile{}
	for _, a := range p.Agents {
		if _, dup := known[a.Name]; dup {
			ds.errorf("agent", path, RuleAgentParse, "ambiguous agent %q", a.Name)
			return nil
		}
		known[a.Name] = a
	}
	return w.entries(p, known, path, ds)
}

func (w buddyManifest) entries(p *Plugin, known map[string]AgentFile, path string, ds *diagnostics) []Expert {
	lead := firstNonEmpty(w.TeamInfo.LeadAgent, w.AgentName)
	if lead == "" && len(known) == 1 {
		lead = p.Agents[0].Name
	}
	if lead == "" && w.ExpertType == "agent" && len(known) > 1 && len(w.Members) == 0 {
		out := make([]Expert, 0, len(p.Agents))
		for _, a := range p.Agents {
			out = append(out, Expert{ID: a.Name, EntryAgent: a.Name, Type: "agent", DisplayName: localized(nil, a.Name), Description: localized(nil, a.Description), Members: []string{a.Name}})
		}
		return out
	}
	a, ok := known[lead]
	if !ok || firstNonEmpty(w.AgentName, lead) != lead || !slices.Contains([]string{"agent", "team"}, w.ExpertType) {
		ds.errorf("agent", path, RuleExpertsShape, "missing or ambiguous entry %q", lead)
		return nil
	}
	e := Expert{ID: w.Name, EntryAgent: lead, Type: w.ExpertType, DisplayName: localized(w.DisplayName, a.Name), Description: localized(w.DisplayDescription, firstNonEmpty(w.Description, a.Description)), Greeting: w.DefaultInitPrompt, Members: []string{lead}, Profession: w.Profession}
	if w.Avatar != "" {
		if _, _, err := resolveComponentPath(p.Root, "./"+strings.TrimPrefix(w.Avatar, "./"), false); err == nil {
			e.Avatar = w.Avatar
		} else {
			ds.warnf("agent", path, RulePathContainment, "avatar unavailable")
		}
	}
	e.QuickPrompts = buddyPrompts(w.QuickPrompts, ds, path)
	if e.Type == "team" {
		e.Members = w.members(e.Members, known, path, ds)
	}
	return []Expert{e}
}

func localized(m map[string]string, fallback string) map[string]string {
	if len(m) == 0 {
		return map[string]string{"en": fallback}
	}
	return m
}

func buddyPrompts(raw json.RawMessage, ds *diagnostics, path string) []map[string]string {
	var out []map[string]string
	if len(raw) > 0 && json.Unmarshal(raw, &out) != nil {
		var one map[string]string
		if json.Unmarshal(raw, &one) == nil {
			return []map[string]string{one}
		}
		ds.warnf("agent", path, RuleExpertsShape, "unsupported quick prompts")
		return nil
	}
	return out
}

func (w buddyManifest) members(out []string, known map[string]AgentFile, path string, ds *diagnostics) []string {
	ids := w.TeamInfo.MemberAgents
	for _, m := range w.Members {
		if len(w.TeamInfo.MemberAgents) == 0 {
			ids = append(ids, m.ID)
		} else if m.ID != out[0] && !slices.Contains(ids, m.ID) {
			ds.warnf("agent", path, RuleExpertsShape, "undeclared member %q ignored", m.ID)
		}
	}
	for _, id := range ids {
		if _, ok := known[id]; !ok {
			ds.warnf("agent", path, RuleExpertsShape, "member %q unavailable", id)
			continue
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// NativePackage 标识不应预取远程组件的原生导入包。
func NativePackage(root string) bool { format, _ := nativeLayout(root); return format != "" }

// 纯规则包只提供用户主动调用的 Markdown 命令，禁止注入全局指令。
func buddyRuleCommands(root string, raw json.RawMessage, ds *diagnostics) []*Skill {
	paths, ok := rawPaths(raw)
	if !ok {
		return nil
	}
	var out []*Skill
	seen := map[string]bool{}
	for _, rel := range paths {
		file, rule, err := resolveComponentPath(root, rel, false)
		if err != nil {
			ds.errorf("rule", rel, rule, "rule not accessible")
			continue
		}
		name := strings.TrimSuffix(filepath.Base(file), ".md")
		if !strings.HasSuffix(file, ".md") || !validSkillName(name) || seen[name] {
			ds.errorf("rule", rel, RuleCommandShape, "invalid or duplicate rule")
			continue
		}
		s := parseSkillMarkdown(file, filepath.Dir(file), name, SkillKindCommand, ds)
		if s == nil {
			continue
		}
		if s.Hooks != nil || s.Shell != "" || strings.Contains(s.Body, "!`") {
			ds.warnf("rule", rel, RuleCommandShape, "executable rule blocked")
			continue
		}
		seen[name] = true
		out = append(out, &Skill{Kind: SkillKindCommand, Name: name, Dir: s.Dir, File: file, Description: s.Description, Body: s.Body, DisableModelInvocation: true, UserInvocable: true})
	}
	return out
}
