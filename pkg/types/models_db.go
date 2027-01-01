package types

type

// ChatSessionRow 对应 chat_sessions 表一行。
ChatSessionRow struct {
	ID    string
	Title string
	// ProjectID 所属项目（ADR-0097）。空串在写入侧按 "default" 处理。
	ProjectID          string
	ThrashingIndex     float64
	AgentProfile       string
	AgentProfileSource string
	AgentProfileDigest string
	ExpertPluginID     string
	ExpertID           string
	ExpertType         string
	ExpertDisplayName  string
	CreatedAt          string
	UpdatedAt          string
	MessageCount       int
}

type

// ProjectRow 对应 projects 表一行（ADR-0097）。
ProjectRow struct {
	ID           string
	Name         string
	RootPath     string // 规范路径；空串 = 无目录项目
	Instructions string
	Trusted      bool
	Archived     bool
	CreatedAt    string
	UpdatedAt    string
	SessionCount int // 仅列表查询填充
}

type

// ChatMessageRow 对应 chat_messages 表一行。
ChatMessageRow struct {
	ID               int64
	SessionID        string
	Role             string
	Content          string
	ReasoningContent string
	ToolCalls        string
	FileOffset       int64
	FileLength       int64
	CreatedAt        string
	UpdatedAt        string
	// DedupeKey 幂等键（GD-13-004 复核修复）：SaveMessage 每次调用生成，
	// AppendMessageIdempotent 据此做 INSERT OR IGNORE，供 outbox 重试兜底路径
	// 使用；直接同步写入路径可留空（历史行为不变）。
	DedupeKey string
	// TurnID/Usage 产生本条 assistant 消息的回合 ID 与该回合用量摘要 JSON（ADR-0118），其余消息为空。
	TurnID string
	Usage  string
}

type

// ChatAppViewRow 对应 chat_app_views 表一行（M8f-1，MCP Apps
// io.modelcontextprotocol/ui 工具调用产生的 UI 视图快照）。ToolInput/ToolResult/
// WidgetState 均为 JSON 文本（DB 列本身是 TEXT，不在 Go 层强类型化，避免每次
// 读写都要编解码——消费方按需自行 json.Unmarshal）。
ChatAppViewRow struct {
	ViewID string
	// SessionID 与 PluginID 恰有其一非空：前者为会话视图，后者为插件设置视图（ADR-0125）。
	SessionID string
	PluginID  string
	// MessageID 为 nil 表示尚未关联到某条 assistant 消息（tool_ui 事件产生于
	// FSM 工具执行期，早于本轮消息落库，见 013_chat.sql 表注释）。
	MessageID   *int64
	ServerID    string
	ResourceURI string
	ToolName    string
	ToolInput   string
	ToolResult  string
	WidgetState string
	CreatedAt   string
}

type

// ProviderRow 对应 providers 表一行。
ProviderRow struct {
	ID        string
	Name      string
	Type      string
	BaseURL   string
	APIKey    string
	ProjectID string
	Location  string
	SAKeyJSON string
	Enabled   bool
	IsLocal   bool // 1=本地无需 API Key（sys_providers.is_local 或 providers.is_local）
	CatalogID string
	CreatedAt string
	UpdatedAt string
}

type

// ProviderModelRow 对应 provider_models 表一行。
ProviderModelRow struct {
	ID         string
	ProviderID string
	ModelID    string
	Name       string
	Role       string
	Enabled    bool
	CreatedAt  string
	UpdatedAt  string
}

type

// ExtInstanceRow 对应 extension_instances 表一行。
ExtInstanceRow struct {
	ID               string
	ExtType          string
	Origin           string
	CatalogID        string
	Name             string
	InstalledVersion string
	Publisher        string
	TrustTier        int
	RuntimeID        string
	InstallPath      string
	Config           string
	Status           string
	ErrorMsg         string
	CreatedAt        string
	UpdatedAt        string
}

type

// ExtCatalogRow 对应 extension_catalog 表一行。
ExtCatalogRow struct {
	ID            string
	MarketplaceID string
	Type          string
	Name          string
	Description   string
	Publisher     string
	TrustTier     int
	URL           string
	Version       string
	Payload       string
	UpdatedAt     string
}

type

// ExtCatalogOverlayRow 对应 extension_catalog_overlay 表一行（目录覆盖层，ADR-0123）。
// 四个分类字段均为 JSON 字符串数组。
ExtCatalogOverlayRow struct {
	CatalogID     string
	SrcHash       string
	NameZh        string
	SummaryZh     string
	SummaryEn     string
	DescriptionZh string
	DescriptionEn string
	Topics        string
	Departments   string
	Industries    string
	Life          string
	Featured      int
	UpdatedAt     string
}

type (
	// ExtDocIndexRow 对应 extension_doc_index 表一行（扩展说明文档索引，ADR-0123 2026-11-14 复核）。
	ExtDocIndexRow struct {
		CatalogID        string
		MarketplaceID    string
		DocumentKey      string
		SourceRepoURL    string
		SourceRevision   string
		SourcePath       string
		SourceKind       string
		SourceSHA256     string
		SourceBaseURL    string
		CatalogRevision  string
		ZhPath           string
		ZhSHA256         string
		ZhOrigin         string
		ZhReview         string
		ZhSourceSHA256   string
		GeneratorVersion string
		ProvenancePath   string
		RightsID         string
		UpdatedAt        string
	}

	// ExtDocTranslationTaskRow 对应 extension_doc_translation_tasks 表一行（自定义扩展中文翻译持久任务）。
	ExtDocTranslationTaskRow struct {
		TaskID           string
		PrincipalID      string
		CatalogID        string
		SourceSHA256     string
		Locale           string
		GeneratorVersion string
		Status           string
		ErrorCode        string
		RetryAfter       int
		Attempts         int
		ResultCachePath  string
		CreatedAt        string
		UpdatedAt        string
	}

	// ExtUserClassificationRow 对应 extension_user_classifications 表一行（用户手动/采用分类覆盖）。
	ExtUserClassificationRow struct {
		PrincipalID  string
		SourceKey    string
		SourceFP     string
		CatalogID    string
		Topics       string
		Departments  string
		Industries   string
		Life         string
		Cleared      int
		NameZh       string
		SummaryZh    string
		SummaryEn    string
		Origin       string
		PreviousJSON string
		UpdatedAt    string
	}

	// ExtUserDocRow 对应 extension_user_docs 表一行（用户采用的私有中文说明正文）。
	ExtUserDocRow struct {
		PrincipalID    string
		CatalogID      string
		SourceKey      string
		SourceFP       string
		InstanceKey    string
		SourceRevision string
		SourceSHA256   string
		DocZh          string
		ModelID        string
		DraftID        string
		UpdatedAt      string
	}

	// ExtEnrichmentPolicyRow 对应 extension_enrichment_policies 表一行（自建扩展智能补全开关与外发授权）。
	ExtEnrichmentPolicyRow struct {
		PrincipalID          string
		SourceKey            string
		Enabled              int
		AutoDraftEnabled     int
		AllowPrivateOutbound int
		ConsentModel         string
		ConsentScope         string
		ConsentAt            string
		UpdatedAt            string
	}

	// ExtEnrichmentDraftRow 对应 extension_enrichment_drafts 表一行（自建扩展智能补全草稿与任务状态）。
	ExtEnrichmentDraftRow struct {
		DraftID              string
		PrincipalID          string
		SourceKey            string
		InstanceKey          string
		CatalogID            string
		SourceRevision       string
		ContentHash          string
		TaxonomyVersion      int
		PromptVersion        string
		Mode                 string
		Status               string
		SourceKind           string
		ModelID              string
		SuggestedTopics      string
		SuggestedDepartments string
		SuggestedIndustries  string
		SuggestedLife        string
		SuggestedNameZh      string
		SuggestedSummaryZh   string
		SuggestedDocZh       string
		Rationale            string
		Confidence           string
		ErrorCode            string
		Attempts             int
		CreatedAt            string
		UpdatedAt            string
	}
)

type

// MCPServerRow 对应 mcp_servers 表一行。
MCPServerRow struct {
	ID              string
	Name            string
	Transport       string
	Command         string
	Args            string
	Env             string
	URL             string
	Headers         string // JSON object；远程传输请求头，可含 ${user_config.*} 占位
	Enabled         bool
	Timeout         int
	TrustTier       int
	CatalogID       string
	PluginID        string
	WorkDir         string
	RequiresNetwork bool
	// OAuth 预注册 OAuth 客户端配置（JSON object）：{"client_id","client_secret_enc",
	// "auth_server_metadata_url","scopes":[...]}。client_secret 经 credential.Vault 加密后
	// 存 client_secret_enc，不落明文（basic_authorization_client-registration.md §Pre-registration）。
	OAuth     string
	CreatedAt string
	UpdatedAt string
}

type

// MCPOAuthClientRow 对应 mcp_oauth_clients 表一行：Dynamic Client Registration（DCR）
// 得到的客户端，主键 (Issuer, RedirectURI)——授权服务器变更时天然不会复用旧客户端
// （basic_authorization_client-registration.md §Authorization Server Binding）。
MCPOAuthClientRow struct {
	Issuer             string
	RedirectURI        string
	ClientID           string
	ClientSecretEnc    string // credential.Vault 密文；公开客户端（token_endpoint_auth_method=none）为空
	RegistrationMethod string // 目前恒为 "dcr"
	CreatedAt          string
}

type

// MCPOAuthTokenRow 对应 mcp_oauth_tokens 表一行：每个 MCP Server 当前持有的令牌（一对一）。
MCPOAuthTokenRow struct {
	ServerID        string
	Issuer          string
	Resource        string
	ClientID        string // 签发该令牌的客户端；刷新请求必须携带
	RedirectURI     string // 与 Issuer 一起定位 DCR 客户端密钥
	AccessTokenEnc  string // credential.Vault 密文
	RefreshTokenEnc string // credential.Vault 密文；可空（AS 未签发 refresh_token 时）
	TokenType       string
	Scopes          string // 空格分隔，已请求 scope 集合的并集（用于 step-up 取并集）
	ExpiresAt       string // RFC3339；空串=未知/不过期
	UpdatedAt       string
}

type

// PluginUserConfigRow 对应 plugin_user_config 表一行（021）。Value 为 JSON 编码值；
// Sensitive 时 Value 是 credential.Vault 密文。
PluginUserConfigRow struct {
	PluginID  string
	Scope     string // '' 插件级；非空为 channel 绑定的 MCP 服务器名
	Key       string
	Value     string
	Sensitive bool
}

type

// PluginRow 对应 plugins 表一行（021）。Manifest 为 pluginspec 归一化模型快照（含诊断）。
PluginRow struct {
	ID          string
	Name        string
	Version     string
	DisplayName string
	Description string
	Publisher   string
	Homepage    string
	InstallPath string
	Enabled     bool
	TrustTier   int
	CatalogID   string
	MCPPolicy   string
	Manifest    string
	CreatedAt   string
	UpdatedAt   string
}

type

// AuditEventRow 审计日志单条记录。
AuditEventRow struct {
	ID        string
	Action    string
	Actor     string
	Resource  string
	Meta      string // JSON
	CreatedAt string
}

type

// TokenCostAgg 按任务聚合的 Token 费用统计。
TokenCostAgg struct {
	Pool         string
	TotalInput   int64
	TotalOutput  int64
	TotalCacheRd int64
	TotalCostUSD float64
}

// PluginChannelState 对应 plugin_channels 表一行（021）：插件 channel 的用户启用状态。
type PluginChannelState struct {
	PluginID        string
	Server          string
	Enabled         bool
	PermissionRelay bool
}

// PluginAppBinding 对应 plugin_app_bindings 表一行（021）：Codex 应用绑定。
type PluginAppBinding struct {
	PluginID      string `json:"plugin_id"`
	Alias         string `json:"alias"`
	ConnectorRef  string `json:"connector_ref"`
	BoundServerID string `json:"bound_server_id"`
	Status        string `json:"status"` // bound / unbound
}
