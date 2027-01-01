package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/internal/observability/metrics"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/security/policy"
	"github.com/polarisagi/polaris/internal/tool/catalog"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// SetAgentProfile 以子 Agent 角色运行（ADR-0103 决策三）。nil 清除角色（Pool 复用实例时
// 必须显式调用，防止上一次委派的角色泄漏到下一次执行）。角色只收窄能力：
// 工具白/黑名单与只读在执行入口硬拦截（checkProfileTool），可见性过滤仅减少模型误用。
func (a *Agent) SetAgentProfile(p *types.AgentProfileSpec) {
	var restriction *catalog.ToolRestriction
	if p != nil {
		restriction = catalog.NewToolRestriction(p.Tools, p.DisallowedTools)
	}
	a.profileTools.Store(restriction)

	a.sCtx.Mu.Lock()
	defer a.sCtx.Mu.Unlock()
	digest := agentProfileDigest(p)
	// 角色执行语义改变会话层内容；用内容摘要比较，避免等值 Profile 新指针清除缓存。
	if a.sCtx.AgentProfileDigest != digest {
		a.sCtx.SessionLayerSnapshot = nil
		a.sCtx.SessionLayerProfileDigest = ""
		a.sCtx.NotePrefixBreakLocked("session_refresh")
	}
	a.sCtx.AgentProfile = p
	a.sCtx.AgentProfileDigest = digest
	if p != nil && p.MaxTurns > 0 && (a.sCtx.MaxStepsLimit == 0 || a.sCtx.MaxStepsLimit > p.MaxTurns) {
		a.sCtx.MaxStepsLimit = p.MaxTurns
		a.sCtx.InitialMaxStepsLimit = p.MaxTurns
	}
	// agentic 下 FSM 步数不再截断（ADR-0115 C2），"最大轮数"语义落到失控保护轮数上。
	if p != nil && p.MaxTurns > 0 && (a.sCtx.LoopRunawayLimit <= 0 || a.sCtx.LoopRunawayLimit > p.MaxTurns) {
		a.sCtx.LoopRunawayLimit = p.MaxTurns
	}
}

func agentProfileDigest(p *types.AgentProfileSpec) string {
	if p == nil {
		return ""
	}
	b, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum[:])
}

func (a *Agent) agentProfile() *types.AgentProfileSpec {
	a.sCtx.Mu.RLock()
	defer a.sCtx.Mu.RUnlock()
	return a.sCtx.AgentProfile
}

// visibleCatalog 当前角色可见的工具目录（无角色时即完整目录）。
func (a *Agent) visibleCatalog() catalog.Catalog {
	if a.catalog == nil {
		return nil
	}
	p := a.agentProfile()
	if p == nil {
		return a.catalog
	}
	var view catalog.Catalog
	if p.AllowDelegation {
		view = catalog.Restrict(a.catalog, a.profileTools.Load())
	} else {
		// 禁止委派时委派工具也不展示：子 Agent 不应看到自己无权调用的工具。
		deny := append(append([]string(nil), p.DisallowedTools...), delegationTools()...)
		view = catalog.Restrict(a.catalog, catalog.NewToolRestriction(p.Tools, deny))
	}
	if p.ReadOnly || !p.AllowDelegation || len(p.AllowedAgentTargets) > 0 {
		// 只读角色看不到写类工具、禁止委派的角色看不到 MCP 委派通道（mcp__<peer>__a2a_delegate 等）：
		// 否则模型照样规划出 bash 之类的节点，在 S_VALIDATE 撞上污点闸门转成本机 HITL——对端
		// 节点委派来的任务会把审批弹给本机用户（ADR-0111 双实例实测发现）。
		view = catalog.Filter(view, func(e protocol.CatalogEntry) bool {
			if forbidsDelegationTool(p, e.Name) {
				return false
			}
			return !p.ReadOnly || !writesState(e.Name, types.Tool{Name: e.Name, Source: e.Source, Capability: e.Capability}, true)
		})
	}
	return view
}

// delegationTools 子 Agent 默认不得再委派（Claude 子 Agent 无 Agent 工具；Codex max_depth 默认 1）。
func delegationTools() []string {
	return []string{
		catalog.DelegateToolName,
		catalog.ListAgentsToolName,
		"spawn_planner",
		"spawn_agents",
		"agent_message",
		"agent_status",
		"agent_stop",
		"agent_result",
	}
}

// checkProfileTool 执行入口硬拦截：所有 DAG 工具节点（含 code_act / 委派 / spawn_planner 特判）
// 在分发前都经过这里。可见性过滤不是安全边界——模型可能按名称调用未展示的工具。
func (a *Agent) checkProfileTool(toolName, delegateTarget string) error {
	p := a.agentProfile()
	if p == nil {
		return nil
	}
	tool, known := a.toolMeta(toolName)
	var reason string
	switch {
	case forbidsDelegationTool(p, toolName):
		reason = "subagents cannot delegate to other agents"
	case !a.profileTools.Load().Permits(toolName, tool.Source):
		reason = "tool is not in this agent's tool list"
	case toolName == catalog.DelegateToolName && !permitsDelegationTargets(p, a.profileTools.Load(), toolName, delegateTarget):
		reason = fmt.Sprintf("delegation target %q is not allowed for this agent", delegateTarget)
	case toolName == "spawn_agents" && delegateTarget != "" && !permitsDelegationTargets(p, a.profileTools.Load(), toolName, delegateTarget):
		reason = fmt.Sprintf("delegation target %q is not allowed for this agent", delegateTarget)
	case p.ReadOnly && writesState(toolName, tool, known):
		reason = "agent runs in read-only mode"
	default:
		return nil
	}
	metrics.GlobalSubagentToolDeniedTotal.Add(1)
	return apperr.New(apperr.CodeForbidden, fmt.Sprintf("agent %s: tool %s denied: %s", p.Name, toolName, reason))
}

// checkPlanAgainstProfile 对整份计划逐节点做 checkProfileTool（无角色时恒通过）。
func (a *Agent) checkPlanAgainstProfile(plan *protocol.DAGPlan) error {
	if plan == nil || a.agentProfile() == nil {
		return nil
	}
	for _, n := range plan.Nodes {
		if err := a.checkProfileTool(n.ToolName, delegateTarget(n.ToolName, n.Args)); err != nil {
			return err
		}
	}
	return nil
}

// 固定成员名单只允许可逐项检查目标的委派路径。
func forbidsDelegationTool(p *types.AgentProfileSpec, name string) bool {
	if !p.AllowDelegation {
		return isDelegationTool(name)
	}
	return len(p.AllowedAgentTargets) > 0 && (isMCPDelegationTool(name) || name == "spawn_planner")
}

func isDelegationTool(name string) bool {
	return slices.Contains(delegationTools(), name) || isMCPDelegationTool(name)
}

// isMCPDelegationTool MCP 服务器暴露的 A2A 委派通道（ADR-0084 契约：a2a_delegate / a2a_list_agents，
// 以及客户端派生的 _async 变体）。经 MCP 直接调用它们与 transfer_to_agent 同样是「再委派」。
func isMCPDelegationTool(name string) bool {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return false
	}
	i := strings.LastIndex(rest, "__")
	if i < 0 {
		return false
	}
	tool := strings.TrimSuffix(rest[i+2:], "_async")
	return tool == "a2a_delegate" || tool == "a2a_list_agents"
}

// toolMeta 先查工具注册表；技能的模型调用名只在目录中（注册表内是 "skill__" 前缀名，见
// dispatch.route），回落目录取来源。
func (a *Agent) toolMeta(name string) (types.Tool, bool) {
	if a.toolRegistry != nil {
		if t, err := a.toolRegistry.Lookup(name); err == nil {
			return t, true
		}
	}
	if a.catalog != nil {
		if e, ok := a.catalog.Lookup(name); ok {
			return types.Tool{Name: e.Name, Source: e.Source, TrustTier: e.TrustTier, Capability: e.Capability}, true
		}
	}
	return types.Tool{}, false
}

// CheckProfileTool 导出给 CodeAct 工具桥或外部组件校验子 Agent 角色工具限制（R2-15）。
func (a *Agent) CheckProfileTool(toolName, delegateTarget string) error {
	return a.checkProfileTool(toolName, delegateTarget)
}

// writesState 复用 policy.WritesState 统一判定（R2-15）。
func writesState(name string, tool types.Tool, known bool) bool {
	return policy.WritesState(name, tool, known)
}

// delegateTarget 委派调用的目标名（仅用于 Agent(a, b) 白名单判定）；解析失败返回空串，
// 由 PermitsAgent 按不在名单处理。
func delegateTarget(toolName string, args []byte) string {
	if toolName == catalog.DelegateToolName {
		var in struct {
			Target string `json:"target_agent_role"`
		}
		if json.Unmarshal(args, &in) != nil {
			return ""
		}
		return in.Target
	}
	if toolName == "spawn_agents" {
		var in struct {
			Tasks []struct {
				Role string `json:"role"`
			} `json:"tasks"`
		}
		if json.Unmarshal(args, &in) != nil || len(in.Tasks) == 0 {
			return ""
		}
		roles := make([]string, 0, len(in.Tasks))
		for _, task := range in.Tasks {
			role := strings.TrimSpace(task.Role)
			if role == "" {
				role = "general-purpose"
			}
			roles = append(roles, role)
		}
		b, _ := json.Marshal(roles)
		return string(b)
	}
	return ""
}

func permitsDelegationTargets(profile *types.AgentProfileSpec, restriction *catalog.ToolRestriction, toolName, raw string) bool {
	if toolName == catalog.DelegateToolName {
		return restriction.Permits(catalog.DelegateToolName, types.ToolBuiltin) && permitsProfileTargets(profile, restriction, []string{raw})
	}
	var targets []string
	if json.Unmarshal([]byte(raw), &targets) != nil || len(targets) == 0 {
		return false
	}
	return permitsProfileTargets(profile, restriction, targets)
}

func permitsProfileTargets(profile *types.AgentProfileSpec, restriction *catalog.ToolRestriction, targets []string) bool {
	for _, raw := range targets {
		target := normalizeProfileTarget(profile, raw)
		if len(profile.AllowedAgentTargets) > 0 && !slices.Contains(profile.AllowedAgentTargets, target) {
			return false
		}
		short := target
		if profile != nil {
			if namespace, _, ok := strings.Cut(profile.Name, ":"); ok {
				short = strings.TrimPrefix(target, namespace+":")
			}
		}
		if !restriction.PermitsAgentTarget(target) && !restriction.PermitsAgentTarget(raw) && !restriction.PermitsAgentTarget(short) {
			return false
		}
	}
	return len(targets) > 0
}

func normalizeProfileTarget(profile *types.AgentProfileSpec, target string) string {
	target = strings.TrimSpace(target)
	if target == "" || profile == nil || len(profile.AllowedAgentTargets) == 0 {
		return target
	}
	if pluginName, _, ok := strings.Cut(profile.Name, ":"); ok {
		if slices.Contains(profile.AllowedAgentTargets, target) {
			return target
		}
		scoped := pluginName + ":" + target
		if slices.Contains(profile.AllowedAgentTargets, scoped) {
			return scoped
		}
	}
	return target
}

// inheritSessionLayer 回合间沿用上一回合 Agent 的会话层冻结快照（ADR-0120 决策二第 3 条）。
// 内核按回合新建 Agent（Pool.acquireInner），不继承则每回合都重渲染会话层，核心记忆块等
// 任何变化都让其后全部历史失去前缀缓存。快照随池条目存活，条目被 GC（会话空闲）后自然刷新。
func (a *Agent) inheritSessionLayer(prev *Agent) {
	if prev == nil || prev.sCtx == nil || a.sCtx == nil {
		return
	}
	prev.sCtx.Mu.RLock()
	snap, prefs, profileDigest := prev.sCtx.SessionLayerSnapshot, prev.sCtx.SessionPreferencesBlock, prev.sCtx.SessionLayerProfileDigest
	prev.sCtx.Mu.RUnlock()
	a.sCtx.Mu.Lock()
	a.sCtx.SessionLayerSnapshot = snap
	a.sCtx.SessionPreferencesBlock = prefs
	a.sCtx.SessionLayerProfileDigest = profileDigest
	a.sCtx.AgentProfileDigest = profileDigest
	a.sCtx.Mu.Unlock()
}
