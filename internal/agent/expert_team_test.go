package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/polarisagi/polaris/internal/execute/orchestrator"
	"github.com/polarisagi/polaris/pkg/types"
)

// 使用实际 FSM、委派工具和 SQLite 黑板，模型响应与两个成员的工作结果由夹具提供。
func TestExpertTeamRound(t *testing.T) {
	t.Setenv("POLARIS_LOOP_MODE", "agentic")
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{true: "partial", false: "complete"}[partial], func(t *testing.T) {
			db := setupTestDBWithRoundsSchema(t)
			bb := orchestrator.NewSQLiteBlackboard(db)
			a := NewAgentWithDefaults("team-round")
			a.InjectHandoffPoster(bb)
			a.InjectPolicyGate(&allowPolicyGate{})
			a.extQuerier = db
			a.InjectToolExecutor(newAwaitTestToolExecutor())
			a.SetAgentProfile(&types.AgentProfileSpec{Name: "desk:lead", Source: "plugin:pl_desk", AllowDelegation: true, AllowedAgentTargets: []string{"desk:first", "desk:second"}})
			summary := "one plus two"
			if partial {
				summary = "one only, second failed"
			}
			prov := &loopTestProvider{responses: []*types.ProviderResponse{
				{ToolCalls: []types.InferToolCall{{ID: "members", Name: "spawn_agents", Input: []byte(`{"tasks":[{"role":"first","prompt":"part A"},{"role":"second","prompt":"part B"}],"wait":"all"}`)}}},
				{Content: summary},
			}}
			a.InjectProvider(prov)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			require.NoError(t, a.SendIntent(types.TriggerIntentReceived))
			var ids []string
			require.Eventually(t, func() bool {
				a.sCtx.Mu.Lock()
				defer a.sCtx.Mu.Unlock()
				ids = append([]string(nil), a.sCtx.HandoffTaskIDs...)
				return len(ids) == 2
			}, 4*time.Second, 10*time.Millisecond)
			for i, id := range ids {
				ok, err := bb.ClaimTask(ctx, id, "worker")
				require.NoError(t, err)
				require.True(t, ok)
				if partial && i == 1 {
					require.NoError(t, bb.FailTask(ctx, id, "worker", []byte("member-unavailable")))
				} else {
					require.NoError(t, bb.CompleteTask(ctx, id, "worker", []byte([]string{"first-success", "second-success"}[i])))
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case err := <-done:
				require.NoError(t, err)
			}
			require.Equal(t, 2, prov.callCount())
			history, err := json.Marshal(prov.history[1])
			require.NoError(t, err)
			require.Contains(t, string(history), "first-success")
			if partial {
				require.Contains(t, string(history), "member-unavailable")
			} else {
				require.Contains(t, string(history), "second-success")
			}
		})
	}
}

func TestTeamCannotDelegateOutsideRoster(t *testing.T) {
	a := NewAgentWithDefaults("team")
	a.SetAgentProfile(&types.AgentProfileSpec{Name: "desk:lead", AllowDelegation: true, AllowedAgentTargets: []string{"desk:alpha"}})
	require.NoError(t, a.CheckProfileTool("spawn_agents", `["alpha"]`))
	require.Error(t, a.CheckProfileTool("spawn_agents", `["alpha","desk:unknown"]`))
	require.Error(t, a.CheckProfileTool("spawn_planner", ""))
	require.Error(t, a.CheckProfileTool("mcp__peer__a2a_delegate_async", ""))
}
