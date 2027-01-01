package plugin

import (
	"context"
	"net/http"

	"github.com/polarisagi/polaris/internal/action/hook"
	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/protocol"
)

// PluginHandler 插件生命周期域依赖。
type PluginHandler struct {
	ExtRepo              protocol.ExtensionRepository
	DB                   protocol.SQLQuerier
	HTTPClient           *http.Client
	InstallMgr           ExtensionInstaller
	HITLGateway          protocol.HITL
	ClearToolSchemaCache func()
	MCPMgr               MCPManager
	DataDir              string
	// StartMCPServer 按 mcp_servers 行 ID 启动连接（MCPManager.StartFromDB），行是配置权威源。
	StartMCPServer func(ctx context.Context, serverID string) error
	SkillReg       protocol.SkillRegistry
	PluginCreator  PluginGenerator
	PluginConfig   PluginConfigManager
	// HookRunner hooks.json 引擎（来源审阅 / 信任管理，ADR-0103 决策六）。
	HookRunner *hook.Runner
	// AgentDefs 子 Agent 定义来源（插件 agents/、项目/用户 agents 目录，ADR-0103 决策三）。
	AgentDefs AgentDefinitionLister
	// Channels Claude 插件 channels 启用管理（ADR-0103 决策三）。
	Channels PluginChannelManager
	// Dependencies 插件依赖加载期检查（启用阻断 / 级联停用）。
	Dependencies PluginDependencyManager

	// CatalogSync / Catalog 市场目录同步与目录安装（标准市场格式，ADR-0103 决策七）。
	CatalogSync CatalogSyncer
	Catalog     CatalogInstaller
	// RegistryClient 内置官方 MCP Registry 按需搜索与精确复核客户端；未显式注入时回退到 CatalogSync。
	RegistryClient BuiltinRegistryClient
	// CatalogOverlay 目录覆盖层（中文 + 四维分类，ADR-0123）；nil 时目录只显示上游原文。
	CatalogOverlay CatalogOverlaySyncer

	// AppTools / SetupStore 插件设置向导（POST /v1/plugins/{id}/setup、GET .../setup-status）的执行器与落库；
	// 任一为 nil 时接口返回 503/未知，不做静默降级。
	AppTools   AppToolExecutor
	SetupStore SetupStore

	// DocLocator 说明文档多源定位与解析（ADR-0123 2026-11-14 复核）。
	DocLocator *marketplace.DocLocator
	// DocTranslations 自定义扩展按需翻译持久调度服务。
	DocTranslations *marketplace.DocTranslationService
	// CustomEnrichment 自建/用户添加扩展的可选智能补全与手动分类服务（默认关闭自动调用、独立可关闭）。
	CustomEnrichment *marketplace.CustomEnrichmentService
	// DocIndex 说明文档集中索引同步器。
	DocIndex *marketplace.DocIndexSync

	// EmbeddingIndexer 市场同步后触发的向量预计算器（可 nil，禁用时降级 SQLite LIKE）。
	EmbeddingIndexer *EmbeddingIndexer
}

type Dependencies struct {
	ExtRepo              protocol.ExtensionRepository
	DB                   protocol.SQLQuerier
	HTTPClient           *http.Client
	InstallMgr           ExtensionInstaller
	HITLGateway          protocol.HITL
	ClearToolSchemaCache func()
	MCPMgr               MCPManager
	DataDir              string
	StartMCPServer       func(ctx context.Context, serverID string) error
	SkillReg             protocol.SkillRegistry
	PluginCreator        PluginGenerator
}

// NewPluginHandler 故意不做构造函数级 fail-closed nil 强制校验，结论与理由见
// chat.NewChatHandler 文档注释 + local_playground/reports/
// phase4-hard-dep-and-deadcode-followup-20260708.md（HTTP 路径有 PanicRecovery
// 中间件兜底，真正的进程级崩溃风险在后台 goroutine，非构造函数）。
func NewPluginHandler(deps Dependencies) *PluginHandler {
	return &PluginHandler{
		ExtRepo:              deps.ExtRepo,
		DB:                   deps.DB,
		HTTPClient:           deps.HTTPClient,
		InstallMgr:           deps.InstallMgr,
		HITLGateway:          deps.HITLGateway,
		ClearToolSchemaCache: deps.ClearToolSchemaCache,
		MCPMgr:               deps.MCPMgr,
		DataDir:              deps.DataDir,
		StartMCPServer:       deps.StartMCPServer,
		SkillReg:             deps.SkillReg,
		PluginCreator:        deps.PluginCreator,
	}
}
