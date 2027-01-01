package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// ============================================================================
// M7 Extensions — Plugin, Skill, MCP, Marketplace 模型
// ============================================================================

// RegistryEntry 插件目录条目（ADR-0016：Publisher/TrustTier/Type 字段）。
// ============================================================================

// FindPluginManifest 尝试在插件目录下寻找官方、Claude Code 或 Codex 的 manifest。
func FindPluginManifest(dir string) (string, error) {
	candidates := []string{
		filepath.Join(dir, ".polaris-plugin", "plugin.json"),
		filepath.Join(dir, ".claude-plugin", "plugin.json"),
		filepath.Join(dir, ".codex-plugin", "plugin.json"),
		filepath.Join(dir, "plugin.json"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", os.ErrNotExist
}

// FindMCPConfig 尝试在插件目录下寻找标准的 MCP 配置文件。
func FindMCPConfig(dir string) (string, error) {
	candidates := []string{
		filepath.Join(dir, ".mcp.json"),
		filepath.Join(dir, "mcp.json"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", os.ErrNotExist
}

type RegistryEntry struct {
	Delisted        bool            `json:"delisted,omitempty" yaml:"-"`
	AutoUpdate      bool            `json:"auto_update,omitempty" yaml:"-"`
	CanRollback     bool            `json:"can_rollback,omitempty" yaml:"-"`
	InstalledSource json.RawMessage `json:"installed_source,omitempty" yaml:"-"`

	Upstream     json.RawMessage `json:"upstream,omitempty" yaml:"-"`
	SourcePin    string          `json:"source_pin,omitempty" yaml:"-"`
	InstalledPin string          `json:"installed_pin,omitempty" yaml:"-"`

	// ID 全局唯一 slug，格式："{publisher}/{name}" 或 "mcp/{name}"
	ID        string `json:"id" yaml:"id"`
	Publisher string `json:"publisher" yaml:"publisher"`
	// Type "mcp" | "skill" | "plugin"
	Type      string `json:"type" yaml:"type"`
	TrustTier int    `json:"trust_tier" yaml:"trust_tier"`

	// MarketplaceID 来源市场 ID（关联得出，不依赖 publisher 单独判断）
	MarketplaceID string         `json:"marketplace_id,omitempty" yaml:"marketplace_id,omitempty"`
	Workbench     *Workbench     `json:"workbench,omitempty" yaml:"-"`
	Experts       []PluginExpert `json:"experts,omitempty" yaml:"-"`
	// 浏览分类独立于安装类型。
	BrowseKinds []string `json:"browse_kinds,omitempty" yaml:"browse_kinds,omitempty"`

	Name        string            `json:"name" yaml:"name"`
	Description string            `json:"description" yaml:"description"`
	Transport   string            `json:"transport,omitempty" yaml:"transport,omitempty"`
	Command     string            `json:"command,omitempty" yaml:"command,omitempty"`
	Args        []string          `json:"args,omitempty" yaml:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	URL         string            `json:"url,omitempty" yaml:"url,omitempty"`
	// Checksum 下载包的 SHA-256 校验值（hex 编码）；空字符串表示无校验（社区来源警告）。
	Checksum string `json:"checksum,omitempty" yaml:"checksum,omitempty"`
	// ChecksumURL 替代 Checksum 的远端校验文件 URL；优先级低于 Checksum。
	ChecksumURL string   `json:"checksum_url,omitempty" yaml:"checksum_url,omitempty"`
	Tags        []string `json:"tags" yaml:"tags"`
	Homepage    string   `json:"homepage,omitempty" yaml:"homepage,omitempty"`
	Timeout     int      `json:"timeout" yaml:"timeout"`
	// UI 展示元数据（来自 interface 块 或 agents/openai.yaml）
	DisplayName      string `json:"display_name,omitempty" yaml:"display_name,omitempty"`
	ShortDescription string `json:"short_description,omitempty" yaml:"short_description,omitempty"`
	Icon             string `json:"icon,omitempty" yaml:"icon,omitempty"`
	// 运行时叠加：是否已安装（extension_instances 表中存在同 catalog_id）
	Installed bool `json:"installed" yaml:"installed"`
	// 版本标识，若原数据无则自动填充为所在 repo 的 commit hash前缀
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
	// 运行时叠加：本地已安装的版本标识
	InstalledVersion string `json:"installed_version,omitempty" yaml:"-"`
	// 运行时叠加：已安装实例 ID（原地升级接口用）与是否有新版本（目录版本 ≠ 已装版本，已装版本未知亦算）
	InstallStatus   string `json:"install_status,omitempty" yaml:"-"`
	InstallError    string `json:"install_error,omitempty" yaml:"-"`
	InstanceID      string `json:"instance_id,omitempty" yaml:"-"`
	UpdateAvailable bool   `json:"update_available,omitempty" yaml:"-"`
	// 运行时叠加：所属市场的排序权重（用于列表展示）
	MarketplaceSortOrder int `json:"marketplace_sort_order,omitempty" yaml:"-"`

	// ── 市场标准格式（ADR-0103 决策七）────────────────────────────────────────
	// MarketplaceName 市场清单 name（插件依赖按"同市场"解析）。
	MarketplaceName string `json:"marketplace_name,omitempty" yaml:"-"`
	// Entry 插件条目（pluginspec.MarketplaceEntry JSON）：来源与 strict 组合的唯一依据。
	Entry json.RawMessage `json:"entry,omitempty" yaml:"-"`
	// AllowCrossDeps 所属市场的 allowCrossMarketplaceDependenciesOn。
	AllowCrossDeps []string `json:"allow_cross_deps,omitempty" yaml:"-"`
	// SourceDir 技能条目在市场缓存中的目录（绝对路径）。
	SourceDir string `json:"source_dir,omitempty" yaml:"-"`
	// ComponentPolicy 只读目录展示策略；安装器必须从可信内置配置独立读取。
	ComponentPolicy     string   `json:"component_policy,omitempty" yaml:"-"`
	LegacyCatalogIDs    []string `json:"legacy_catalog_ids,omitempty" yaml:"-"`
	SourceConflict      bool     `json:"source_conflict,omitempty" yaml:"-"`
	ConflictInstanceIDs []string `json:"conflict_instance_ids,omitempty" yaml:"-"`

	// ── 目录覆盖层（ADR-0123）：网关读目录时按 catalog_id 运行时叠加，不进 payload ──────────
	// NameZh / SummaryZh / SummaryEn 中文名称与双语一句话短摘要（可空）；DescriptionZh 仅兼容保留，不再由目录接口下发。
	NameZh        string `json:"name_zh,omitempty" yaml:"-"`
	SummaryZh     string `json:"summary_zh,omitempty" yaml:"-"`
	SummaryEn     string `json:"summary_en,omitempty" yaml:"-"`
	DescriptionZh string `json:"description_zh,omitempty" yaml:"-"`
	// Topics / Departments / Industries / Life 四维分类取值 ID（词表见目录接口返回的 taxonomy）。
	Topics      []string `json:"topics,omitempty" yaml:"-"`
	Departments []string `json:"departments,omitempty" yaml:"-"`
	Industries  []string `json:"industries,omitempty" yaml:"-"`
	Life        []string `json:"life,omitempty" yaml:"-"`
	// PurposesCleared 用户主动清空了该条目的分类：前端与业务层须跳过标签、规则与 AI 自动回填，
	// 标签仍保留用于搜索。未设置（false）与清空（true）必须可区分。
	PurposesCleared bool `json:"purposes_cleared,omitempty" yaml:"-"`
	// Featured 精选权重，越大越靠前；0 = 非精选。
	Featured int `json:"featured,omitempty" yaml:"-"`
	// I18nStale 上游文本已变而中文尚未重新生成：前端应以英文原文为主。
	I18nStale bool `json:"i18n_stale,omitempty" yaml:"-"`
}

// Marketplace 市场配置。
type Marketplace struct {
	ID          string `json:"id" yaml:"id"`
	Name        string `json:"name" yaml:"name"`
	Type        string `json:"type" yaml:"type"`
	Publisher   string `json:"publisher" yaml:"publisher"`
	RepoURL     string `json:"repo_url" yaml:"repo_url"`
	Description string `json:"description" yaml:"description"`
	IsBuiltin   int    `json:"is_builtin" yaml:"is_builtin"`
	TrustTier   int    `json:"trust_tier" yaml:"trust_tier"`
	Enabled     int    `json:"enabled" yaml:"enabled"`
	SortOrder   int    `json:"sort_order" yaml:"sort_order"` // 展示排序权重，值越小越靠前
	CreatedAt   string `json:"created_at" yaml:"created_at"`
	// ComponentPolicy 仅由内置来源配置提供；技能专用市场不得安装其他组件。
	ComponentPolicy string            `json:"component_policy,omitempty" yaml:"component_policy,omitempty"`
	CatalogAliases  map[string]string `json:"catalog_aliases,omitempty" yaml:"catalog_aliases,omitempty"`
}

// PluginInstallRequest 一键安装请求体。
type PluginInstallRequest struct {
	CatalogID string `json:"catalog_id"`
	// 可选覆盖：不传则使用 catalog 默认值
	Name    string            `json:"name,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Timeout int               `json:"timeout,omitempty"`
	// ExpectedVersion / ExpectedPin 供按需外部注册表安装时复核所见版本与内容指纹，防搜索后漂移。
	ExpectedVersion string `json:"expected_version,omitempty"`
	ExpectedPin     string `json:"expected_pin,omitempty"`
}

// ExtensionInstallRequest 描述一个扩展安装的请求。
// 用于 sysadmin 层与 marketplace 层间的解耦通信。
type ExtensionInstallRequest struct {
	Principal   string
	ExtensionID string // Instance ID (ext_...)
	CatalogID   string
	Name        string
	ExtType     string // plugin, skill, mcp
	TrustTier   int
	Publisher   string
	HasHooks    bool
	Target      any // Catalog 查找结果，installer 用它定位下载包
	Config      string
	BypassAuth  bool
	RuntimeID   string
	LocalPath   string
	// MarketplaceEntry 从市场安装插件时的条目（pluginspec.MarketplaceEntry JSON），按 strict 规则与插件清单组合。
	MarketplaceEntry json.RawMessage
	ComponentPolicy  string
	SkillNamespace   string
}

type PluginExpert struct {
	Aliases      []string            `json:"aliases,omitempty"`
	Profession   map[string]string   `json:"profession,omitempty"`
	Avatar       string              `json:"avatar,omitempty"`
	ID           string              `json:"id"`
	Type         string              `json:"type"`
	EntryAgent   string              `json:"entryAgent"`
	DisplayName  map[string]string   `json:"displayName"`
	Description  map[string]string   `json:"description"`
	QuickPrompts []map[string]string `json:"quickPrompts,omitempty"`
	Members      []string            `json:"members,omitempty"`
	Greeting     map[string]string   `json:"greeting,omitempty"`
}

type WorkbenchResource struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Source string `json:"source"`
}

type WorkbenchCall struct {
	Server    string         `json:"server"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type Workbench struct {
	Icon         string              `json:"icon,omitempty"`
	Servers      []string            `json:"servers,omitempty"`
	StartupCalls []WorkbenchCall     `json:"startup_calls,omitempty"`
	Mode         string              `json:"mode,omitempty"`
	Theme        string              `json:"theme,omitempty"`
	HomeHTML     string              `json:"home_html,omitempty"`
	Resources    []WorkbenchResource `json:"resources,omitempty"`
	Limitations  []string            `json:"limitations,omitempty"`
	Version      int                 `json:"version"`
	Name         string              `json:"name"`
	Description  string              `json:"description"`
	Greeting     string              `json:"greeting"`
	Context      string              `json:"context"`
	Tasks        []WorkbenchTask     `json:"tasks"`
}
type WorkbenchTask struct {
	Icon      string          `json:"icon,omitempty"`
	Tool      *WorkbenchCall  `json:"tool,omitempty"`
	Scope     string          `json:"scope,omitempty"`
	Link      string          `json:"link,omitempty"`
	Questions []WorkbenchTask `json:"questions,omitempty"`
	Title     string          `json:"title"`
	Prompt    string          `json:"prompt"`
	Target    string          `json:"target"`
	Invalid   bool            `json:"invalid,omitempty"`
}
