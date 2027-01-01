package lifecycle

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOriginalTeamInstall(t *testing.T) {
	repo := newTestExtRepo(t)
	ctx := t.Context()
	inst := NewPluginInstaller(repo, &recordingConnector{}, &recordingSkillRegistry{}).WithPolicyGate(allowAllGate{})
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".codebuddy-plugin/plugin.json"), `{"name":"group","expertType":"team","agentName":"lead","teamInfo":{"leadAgent":"lead","memberAgents":["a","b","missing"]}}`)
	for _, name := range []string{"a", "b", "lead", "unrelated"} {
		writeTestFile(t, filepath.Join(root, "agents", name+".md"), "---\nname: "+name+"\ndescription: Role\n---\nWork")
	}
	for _, id := range []string{"ext_demo", "ext_second"} {
		_, err := inst.Install(ctx, InstallReq{InstID: id, LocalPath: root})
		require.NoError(t, err)
	}
	provider := NewAgentDefinitionProvider(repo, t.TempDir(), nil, nil)
	roles, _, err := provider.ListExperts(ctx)
	require.NoError(t, err)
	require.Len(t, roles, 2)
	require.NotEqual(t, roles[0].Agent.Name, roles[1].Agent.Name)
	for _, role := range roles {
		lead, _, err := provider.ResolveNamedExpert(ctx, role.Agent.Name)
		require.NoError(t, err)
		require.True(t, lead.AllowDelegation)
		require.Equal(t, []string{role.PluginName + ":a", role.PluginName + ":b"}, lead.AllowedAgentTargets)
		for _, target := range lead.AllowedAgentTargets {
			member, err := provider.ResolveAgentProfile(ctx, target)
			require.NoError(t, err)
			require.False(t, member.AllowDelegation)
			require.Equal(t, lead.Source, member.Source)
		}
	}
}

func TestCommunityAgentScopes(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeTestFile(t, filepath.Join(home, ".claude/agents/shared.md"), "---\nname: shared\ndescription: user\n---\nUser")
	writeTestFile(t, filepath.Join(project, ".claude/agents/AGENTS.md"), "Instructions")
	writeTestFile(t, filepath.Join(project, ".codex/agents/shared.toml"), "name='shared'\ndescription='project'\ndeveloper_instructions='Project'\nsandbox_mode='read-only'")
	provider := NewAgentDefinitionProvider(newTestExtRepo(t), t.TempDir(), func() []string { return []string{project} }, nil)
	a, err := provider.ResolveAgentProfile(t.Context(), "shared")
	require.NoError(t, err)
	require.True(t, a.ReadOnly)
	require.Equal(t, "Project", a.Instructions)
	_, err = provider.ResolveAgentProfile(t.Context(), "AGENTS")
	require.Error(t, err)
}
