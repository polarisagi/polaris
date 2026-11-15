// ToolBundle records the tool-layer services shared between boot stages.
package main

import (
	"github.com/polarisagi/polaris/internal/action"
	"github.com/polarisagi/polaris/internal/action/hook"
	"github.com/polarisagi/polaris/internal/agent"
	"github.com/polarisagi/polaris/internal/automation/hitl"
	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/extension/mcp"
	"github.com/polarisagi/polaris/internal/extension/native"
	"github.com/polarisagi/polaris/internal/gateway/elicitation"
	"github.com/polarisagi/polaris/internal/gateway/server/chat"
	"github.com/polarisagi/polaris/internal/knowledge/connector"
	"github.com/polarisagi/polaris/internal/learning/harnessoverlay"
	"github.com/polarisagi/polaris/internal/memory/consolidation"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/sandbox"
	"github.com/polarisagi/polaris/internal/security/guard"
	"github.com/polarisagi/polaris/internal/security/token"
	"github.com/polarisagi/polaris/internal/store/repo"
	polartool "github.com/polarisagi/polaris/internal/tool"
	"github.com/polarisagi/polaris/internal/tool/catalog"
	"github.com/polarisagi/polaris/internal/tool/dispatch"
	"github.com/polarisagi/polaris/internal/vfs"
)

// ToolBundle 持有 §6~§6.8 所有工具层产物。
type ToolBundle struct {
	TTSBridge             *ttsBridge                // tts 内置工具 ↔ TTS 引擎的晚绑定（bootServer 里 Bind）
	AutomationBridge      *automationBridge         // automation_* 内置工具 ↔ 自动化管理服务门面的晚绑定（bootServer 里 Bind）
	ContainerSandbox      *sandbox.ContainerSandbox // 可 nil（<Tier1 或 FeatureL3Sandbox 未启用）
	InProcSandbox         *sandbox.InProcessSandbox
	SandboxRouter         *sandbox.SandboxRouter
	Envelope              *sandbox.ExecEnvelope
	ToolReg               *polartool.InMemoryToolRegistry
	MCPMgr                *mcp.MCPManager
	MktClient             *marketplace.MCPMarketplaceClient
	HITLGateway           *hitl.GatewayImpl
	SysRepo               *repo.SQLiteSystemRepository
	ExtRepo               *repo.SQLiteExtensionRepository
	AgentDefs             *lifecycle.AgentDefinitionProvider // 子 Agent 定义（委派解析 / 列表 API）
	PluginChannels        *lifecycle.ChannelService          // Claude 插件 channels（入站事件 / 审批转发）
	PluginDeps            *lifecycle.PluginDependencies      // 插件依赖加载期检查
	CatalogSync           *marketplace.CatalogSync
	CatalogOverlay        *marketplace.OverlaySync
	CatalogInstaller      *marketplace.CatalogInstaller
	InstallMgr            *marketplace.Manager
	InstallFSM            *lifecycle.InstallFSM
	HookRunner            *hook.Runner
	HookEvaluator         *hookPromptEvaluator // agent 类型 hook 待 Agent 池就绪后绑定子 Agent 执行器
	PluginConfig          *lifecycle.PluginConfigService
	SkillRegistry         protocol.SkillRegistry
	SkillExecutor         protocol.SkillExecutor // ScriptSkillExecutor；注入 Agent FastPath（M4 System 1）
	ConsolidationPipeline *consolidation.ConsolidationPipeline
	ForgettingManager     *consolidation.ForgettingManager
	ToolRefOffloader      chat.ToolRefOffloader
	NativeCogn            native.CognitiveSearcher // 可 nil（SurrealDB 未启用时）
	EmbedFn               native.EmbedFn           // 可 nil（Ollama 未启用时；ExtensionActivator 降级为纯 FTS）
	PIIDesensitizer       *guard.PIIDesensitizer
	PIIDetector           *guard.PIIDetector
	PIITokenVault         *guard.PIITokenVault // M11 §5.1：会话级可逆 PII 令牌 vault，注入 ToolRegistry 供工具执行前还原
	KnowledgeConnRegistry *connector.Registry  // M10 Task17：MCP 知识源连接器注册表，boot_agent.go 消费 GetAll() 接入 SyncScheduler
	RecoveryHandler       *agent.ProviderRecoveryHandler
	Catalog               catalog.Catalog // 统一工具目录
	Activator             *native.ExtensionActivator
	// PolicyEvolver 工具自进化闭环（2026-07-12 补齐接线）：bootAgent 经
	// fsm.ToolHintProvider 消费其 BuildSystemHintBlock() 注入 System Prompt。
	PolicyEvolver *action.PolicyEvolver
	// LLMInfer 通用 LLM 推理闭包（封装 sb.Router），供 SemanticCompressHandler/
	// ExtensionLibrarianHandler/CodeAct SecurityAuditAgent(L2) 等多个消费方复用，
	// 避免每处各自重新实现一份"prompt string → sb.Router.Infer" 的桥接闭包。
	LLMInfer   protocol.LLMInferFunc
	Dispatcher *dispatch.Dispatcher
	// VFSWorkspace 供 boot_server.go 注入 CodeAct（临时脚本落盘，批次4 XR-11
	// 复核修复）等下游需要 VFS 隔离边界的消费方；bootTools 早于 bootServer 执行，
	// 构造顺序天然满足依赖。
	VFSWorkspace *vfs.WorkspaceManager
	// ExemptionVault HITL 豁免令牌共享存储（2026-07-14）：与 toolReg 出口污点检查、
	// hitlGateway 铸造端共享同一实例；boot_agent.go buildAgent 额外注入 Agent 作为
	// S_VALIDATE TaintGate 的 TaintReviewChecker（M11 §2.5 SanitizeByUserReview）。
	ExemptionVault *token.ExemptionVault
	// PersistentSandbox D4/ADR-0008：Sbx-L4 长驻会话池；nil 表示未开启
	// （sandbox.l4_enabled=false 或 hwTier<2，Tier-0/1 默认状态）。main.go 优雅
	// 关闭时需对非 nil 值调用 Shutdown() 终止所有存活会话进程。
	PersistentSandbox *sandbox.PersistentSandbox
	// ElicitationBroker ADR-0103 决策八：MCP elicitation 网关侧 broker，boot_server.go 经
	// httpServer.SetElicitationBroker 注入，启用 /v1/elicitations 系列 API。
	ElicitationBroker *elicitation.Broker
	// HarnessOverlayMgr ADR-0115 WP6：覆盖层 Git 管理器（skills/prompt_addenda/tool_notes）。
	HarnessOverlayMgr harnessoverlay.HarnessOverlayManager
}
