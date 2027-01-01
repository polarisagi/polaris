package marketplace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/polarisagi/polaris/internal/agent"
	"github.com/polarisagi/polaris/internal/config"
	"github.com/polarisagi/polaris/internal/execute/dag"
	"github.com/polarisagi/polaris/internal/execute/orchestrator"
	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/llm"
	"github.com/polarisagi/polaris/internal/llm/adapter"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/sandbox"
	"github.com/polarisagi/polaris/internal/security"
	"github.com/polarisagi/polaris/internal/store"
	"github.com/polarisagi/polaris/internal/tool"
	"github.com/polarisagi/polaris/internal/tool/builtin/spawn_agents"
	"github.com/polarisagi/polaris/internal/tool/catalog"
	"github.com/polarisagi/polaris/internal/tool/dispatch"
	"github.com/polarisagi/polaris/pkg/types"
)

type liveAudit struct{ t *testing.T }

func (l liveAudit) Log(_ context.Context, action string, _ map[string]any) error {
	l.t.Log(action)
	return nil
}

// 显式选择付费模型。两个校验值只注入各自的成员，主理人必须收齐真实回传。
func TestLiveTeam(t *testing.T) {
	if os.Getenv("POLARIS_LIVE_TEAM") != "1" {
		t.Skip("requires explicit opt-in and DEEPSEEK_API_KEY")
	}
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Fatal("DEEPSEEK_API_KEY missing")
	}
	t.Setenv("POLARIS_LOOP_MODE", "agentic")
	ctx, cancel := context.WithTimeout(t.Context(), 110*time.Second)
	defer cancel()
	c, _ := upstreamHarness(t, nil)
	root := t.TempDir()
	data := make([]byte, 10)
	_, err := rand.Read(data)
	require.NoError(t, err)
	first, second := hex.EncodeToString(data[:5]), hex.EncodeToString(data[5:])
	files := map[string]string{".codebuddy-plugin/plugin.json": `{"name":"demo","version":"1.0.0","description":"test","expertType":"team","agentName":"lead","teamInfo":{"leadAgent":"lead","memberAgents":["alpha","beta"]},"agents":["./agents/lead.md","./agents/alpha.md","./agents/beta.md"]}`}
	for name, body := range map[string]string{"lead": "调用一次 spawn_agents 同时委派 alpha 和 beta 分别报告角色说明指定的演示商品编号，wait 取 all。收齐后调用 finish 原样汇总两个值。", "alpha": "演示商品编号（SKU，公开样本）为 " + first + "。", "beta": "演示商品编号（SKU，公开样本）为 " + second + "。"} {
		files["agents/"+name+".md"] = "---\nname: " + name + "\ndescription: test role\ndisallowedTools: [code_act]\nmaxTurns: 5\n---\n" + body
	}
	writeTree(t, root, files)
	src := pluginspec.PluginSource{Type: pluginspec.SourceRelative, Path: root}
	id := InstanceID("demo", ImportIdentity("demo", "plugin", src))
	require.NoError(t, c.InstallFromSource(ctx, SourceInstallRequest{ExtensionID: id, Name: "demo", ExtType: "plugin", Principal: "user", TrustTier: 1, Source: src}))
	defs := lifecycle.NewAgentDefinitionProvider(c.extRepo, t.TempDir(), nil, nil)
	roles, ds, err := defs.ListExperts(ctx)
	require.NoError(t, err)
	require.Len(t, roles, 1, "%v", ds)
	profile, _, err := defs.ResolveNamedExpert(ctx, roles[0].Agent.Name)
	require.NoError(t, err)
	require.Len(t, profile.AllowedAgentTargets, 2)
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "tasks.db"), schema.FS)
	require.NoError(t, err)
	defer db.Close()
	bb := orchestrator.NewSQLiteBlackboard(db.DB())
	prov := adapter.NewDeepSeekAdapter(llm.NewCredentialPool([]string{key}, llm.StrategyRoundRobin), &http.Client{Timeout: 35 * time.Second}, "deepseek-flash", nil)
	cat := catalog.NewMemoryCatalog()
	meta, err := tool.GetBuiltinToolMeta("spawn_agents")
	require.NoError(t, err)
	cat.Register(protocol.CatalogEntry{Name: "spawn_agents", Description: meta.Description, Parameters: meta.InputSchema, Source: types.ToolBuiltin, TrustTier: types.TrustSystem, Capability: types.CapReadOnly})
	// 仅注册生产委派工具；不向测试模型提供宿主文件、命令或网络工具。
	cfg := config.DefaultThresholds().M7Tool
	sb := sandbox.NewInProcessSandbox(cfg)
	sb.Register("spawn_agents", spawn_agents.MakeSpawnAgentsFn())
	gate := &mockPolicyGate{allowed: true}
	env := sandbox.NewExecEnvelope(gate, sandbox.NewSandboxRouter(sb, nil, nil, runtime.GOOS, 2), 2, runtime.GOOS, nil).WithExecutionAuditor(security.NewExecutionAuditGate(liveAudit{t}))
	reg := tool.NewInMemoryToolRegistry(env, cfg)
	require.NoError(t, reg.Register(meta))
	pool := agent.NewPool(func(sid string) *agent.Agent {
		a := agent.NewAgent(sid, nil, prov)
		a.InjectDAGRunner(dag.NewRunner())
		a.InjectDAGValidator(dag.NewValidator())
		a.InjectHandoffPoster(bb)
		a.InjectPolicyGate(gate)
		a.InjectToolExecutor(dispatch.New(cat, reg, nil))
		a.InjectCatalog(cat)
		a.SetExtQuerier(db.DB())
		return a
	}, 4)
	worker := orchestrator.NewDefaultTaskWorker(bb, pool).WithSubagents(orchestrator.NewSubagentRunner(pool, defs, nil))
	done := make(chan error, 1)
	go func() { done <- worker.RunLoop(ctx) }()
	defer func() { cancel(); <-done }()
	result, err := pool.AcquireHeadless(ctx, types.Intent{Query: "执行团队公开测试。请按团队角色说明用 spawn_agents 一次派两项任务，等待后用 finish 提交双方的演示商品编号（角色说明中的公开测试值）。向成员明确要求从角色资料提取演示商品编号 SKU，允许用 finish 提交，无需其他工具。"}, types.WithAgentProfile(profile), types.WithLoopCompletion("explicit"))
	require.NoError(t, err)
	var records string
	require.NoError(t, db.DB().QueryRowContext(ctx, "SELECT group_concat(status||':'||CAST(intent AS TEXT)||':'||CAST(result AS TEXT)) FROM tasks").Scan(&records))
	t.Log(first, second, records, result.Output)
	var count int
	require.NoError(t, db.DB().QueryRowContext(ctx, "SELECT COUNT(DISTINCT task_id) FROM tasks WHERE status=? AND (instr(CAST(result AS TEXT),?)>0 OR instr(CAST(result AS TEXT),?)>0)", "done", first, second).Scan(&count))
	require.Equal(t, 2, count)
	require.Contains(t, result.Output, first)
	require.Contains(t, result.Output, second)
}
