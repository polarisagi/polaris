package pluginspec

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// agentPluginsNamePattern agent-plugins 1.0：小写字母数字，连字符/点分隔，不得连续。
var agentPluginsNamePattern = regexp.MustCompile(`^[a-z0-9]+([.-][a-z0-9]+)*$`)

// Plugin 归一化插件：三种清单 + 默认布局合并后的唯一内部模型（ADR-0103 决策二）。
type Plugin struct {
	UpstreamDigest string           `json:"upstream_digest,omitempty"`
	Root           string           `json:"root"`
	Formats        []ManifestFormat `json:"formats"`

	Name           string          `json:"name"`
	DisplayName    string          `json:"display_name,omitempty"`
	Version        string          `json:"version,omitempty"`
	Description    string          `json:"description,omitempty"`
	Author         *Author         `json:"author,omitempty"`
	Homepage       string          `json:"homepage,omitempty"`
	Repository     string          `json:"repository,omitempty"`
	License        string          `json:"license,omitempty"`
	Keywords       []string        `json:"keywords,omitempty"`
	DefaultEnabled bool            `json:"default_enabled"`
	Interface      *CodexInterface `json:"interface,omitempty"`

	Skills         []*Skill               `json:"skills,omitempty"` // 含由 commands 转换的技能
	Agents         []AgentFile            `json:"agents,omitempty"`
	Workbench      *protocol.Workbench    `json:"workbench,omitempty"`
	Experts        []Expert               `json:"experts,omitempty"`
	Hooks          []HookSource           `json:"hooks,omitempty"`
	MCPServers     []MCPServer            `json:"mcp_servers,omitempty"`
	Apps           []AppBinding           `json:"apps,omitempty"`
	UserConfig     []UserConfigOption     `json:"user_config,omitempty"`
	Channels       []Channel              `json:"channels,omitempty"`
	Dependencies   []Dependency           `json:"dependencies,omitempty"`
	Unsupported    []UnsupportedComponent `json:"unsupported,omitempty"`
	ScheduledTasks []ScheduledTask        `json:"scheduled_tasks,omitempty"`
	// SetupTool / StatusTool 插件自带的"设置向导"与"就绪状态"工具的插件内裸名（extensions["ai.polarisagi"]）。
	SetupTool      string   `json:"setup_tool,omitempty"`
	StatusTool     string   `json:"status_tool,omitempty"`
	DefaultPrompts []string `json:"default_prompts,omitempty"`

	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// LoadOptions 调用方提供的外部上下文。
type LoadOptions struct {
	// FallbackName 无清单或清单无 name 时的插件名（Claude：取市场条目名，否则目录名）。
	FallbackName string
	// RemoteBundles 安装层已下载的远程 MCP 包（https URL → 本地 .mcpb 路径），见 ListRemoteBundles。
	RemoteBundles map[string]string
	// Entry 从市场安装时的条目：与插件自身清单按 strict 规则组合（见 applyMarketplaceEntry）。
	Entry *MarketplaceEntry
}

// ErrNotAPlugin 目录既无任何清单也无任何默认布局组件。
var ErrNotAPlugin = apperr.New(apperr.CodeInvalidInput, "pluginspec: directory is not a plugin")

// ErrInvalidPlugin 插件级致命错误（名称非法等），组件级错误不走此错误而记入 Diagnostics。
var ErrInvalidPlugin = apperr.New(apperr.CodeInvalidInput, "pluginspec: invalid plugin")

// Load 解析插件目录。返回错误仅限插件级致命问题；组件级问题记入 Plugin.Diagnostics。
func Load(root string, opts LoadOptions) (*Plugin, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, "pluginspec.Load", err)
	}
	format, path := nativeLayout(abs)
	if format == "doubao" {
		return loadDoubao(abs)
	}
	if format == FormatWorkBuddy {
		return loadBuddy(abs, path)
	}
	return loadStandard(abs, opts)
}

func loadStandard(abs string, opts LoadOptions) (*Plugin, error) {
	var ds diagnostics
	if present(abs, "plugin.json") && present(abs, ".codebuddy-plugin/plugin.json") {
		var keys map[string]json.RawMessage
		if readLocalJSON(abs, "plugin.json", &keys) != nil {
			return nil, ErrInvalidPlugin
		}
		ds.warnf("manifest", abs, RuleManifestOverlay, "root manifest overrides WorkBuddy")
	}
	docs, err := applyMarketplaceEntry(readManifests(abs, &ds), opts.Entry, &ds)
	if err != nil {
		return nil, err
	}
	p := &Plugin{Root: abs, DefaultEnabled: true}
	for _, d := range docs {
		if d.format != FormatPolaris {
			p.Formats = append(p.Formats, d.format)
		}
	}
	applyIdentity(p, docs, opts, &ds)
	if !validPluginName(p.Name) {
		ds.errorf("manifest", abs, RuleManifestName, "plugin name %q is invalid", p.Name)
		p.Diagnostics = ds
		return p, apperr.Wrap(apperr.CodeInvalidInput, "pluginspec.Load: "+p.Name, ErrInvalidPlugin)
	}
	if !agentPluginsNamePattern.MatchString(p.Name) || len(p.Name) > 64 {
		ds.warnf("manifest", abs, RuleManifestName, "name %q should be 1-64 lowercase letters/digits separated by '-' or '.'", p.Name)
	}
	loadComponents(p, docs, opts, &ds)
	applyEntryDisplay(p, opts.Entry)
	if opts.Entry != nil {
		for i := range p.Experts {
			p.Experts[i].Aliases = opts.Entry.ExpertAliases[p.Experts[i].ID]
		}
	}
	p.Diagnostics = ds
	if len(docs) == 0 && p.isEmpty() {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, "pluginspec.Load: "+abs, ErrNotAPlugin)
	}
	return p, nil
}

func loadComponents(p *Plugin, docs []manifestDoc, opts LoadOptions, ds *diagnostics) {
	p.Skills = loadSkills(p.Root, p.Name, docs, ds)
	p.Skills = append(p.Skills, loadCommands(p.Root, docs, ds)...)
	p.Agents = loadAgents(p.Root, docs, ds)
	p.Workbench = loadWorkbench(docs, ds)
	p.Experts = loadExperts(docs, p.Agents, ds)
	p.Hooks = loadHooks(p.Root, docs, ds)
	var bundleOptions []UserConfigOption
	p.MCPServers, bundleOptions = loadMCPServers(p.Root, docs, opts, ds)
	p.Apps = loadApps(p.Root, docs, ds)
	p.UserConfig, p.Channels = loadUserConfigAndChannels(docs, ds)
	p.UserConfig = mergeUserConfig(p.UserConfig, bundleOptions)
	validateChannels(p, ds)
	p.Dependencies = loadDependencies(docs, ds)
	p.Unsupported = detectUnsupported(p.Root, docs)
	p.ScheduledTasks = loadScheduledTasks(docs, ds)
	p.SetupTool, p.StatusTool = loadSetupTools(docs, ds)
	p.DefaultPrompts = normalizeDefaultPrompts(p.Interface, firstDocPath(docs), ds)
}

func (p *Plugin) isEmpty() bool {
	return p.Workbench == nil && len(p.Skills) == 0 && len(p.Agents) == 0 && len(p.Experts) == 0 && len(p.Hooks) == 0 && len(p.MCPServers) == 0 && len(p.Apps) == 0 && len(p.ScheduledTasks) == 0
}

// HasErrors 是否存在组件级错误（UI 展示用；不影响其余组件的加载）。
func (p *Plugin) HasErrors() bool {
	for _, d := range p.Diagnostics {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// applyIdentity 身份字段按清单优先级取第一个非空值（agent-plugins > claude > codex）。
func applyIdentity(p *Plugin, docs []manifestDoc, opts LoadOptions, ds *diagnostics) {
	for _, d := range docs {
		w := d.wire
		p.Name = firstNonEmpty(p.Name, w.Name)
		p.DisplayName = firstNonEmpty(p.DisplayName, w.DisplayName)
		p.Version = firstNonEmpty(p.Version, w.Version)
		p.Description = firstNonEmpty(p.Description, w.Description)
		p.Homepage = firstNonEmpty(p.Homepage, w.Homepage)
		p.Repository = firstNonEmpty(p.Repository, parseRepository(w.Repository))
		p.License = firstNonEmpty(p.License, w.License)
		if p.Author == nil {
			p.Author = parseAuthor(w.Author, d.path, ds)
		}
		if len(p.Keywords) == 0 {
			p.Keywords = w.Keywords
		}
		if p.Interface == nil && w.Interface != nil {
			p.Interface = w.Interface
		}
		if w.DefaultEnabled != nil && (d.format == FormatClaude || d.format == FormatPolaris) {
			p.DefaultEnabled = *w.DefaultEnabled
		}
	}
	p.Name = strings.TrimSpace(firstNonEmpty(p.Name, opts.FallbackName, filepath.Base(p.Root)))
	if p.DisplayName == "" && p.Interface != nil {
		p.DisplayName = p.Interface.DisplayName
	}
}

// validPluginName Claude 规则：非空，不含空白、@、:、路径分隔符、控制与双向格式字符。
func validPluginName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiControl(r) || strings.ContainsRune(`@:/\`, r) {
			return false
		}
	}
	return true
}

// docsWithField 返回声明了某组件字段的清单（按优先级顺序）。
func docsWithField(docs []manifestDoc, pick func(manifestWire) json.RawMessage) []manifestDoc {
	var out []manifestDoc
	for _, d := range docs {
		if raw := pick(d.wire); len(raw) > 0 && string(raw) != "null" {
			out = append(out, d)
		}
	}
	return out
}

// rawPaths 解码 "路径或路径数组" 字段。
func rawPaths(raw json.RawMessage) ([]string, bool) {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, true
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many, true
	}
	return nil, false
}
