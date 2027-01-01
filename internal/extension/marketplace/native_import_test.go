package marketplace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
)

// 只在临时目录注册副本，使用内存技能注册表和空连接器，不启动样本中的工具。
func TestOriginalImports(t *testing.T) {
	root := os.Getenv("POLARIS_RAW_ROOT")
	if root == "" {
		t.Skip("optional original packages")
	}
	c, _ := upstreamHarness(t, nil)
	ctx := t.Context()
	ids := map[string]string{}
	for _, rel := range []string{"experts/arxiv-watcher", "experts/a-share-analysis", "experts/engineering-tools-experts", "experts/software-company", "experts/llm-wiki", "experts/chuangye-manor", "teams/a-share-analysis", "teams/deep-research"} {
		src := pluginspec.PluginSource{Type: pluginspec.SourceRelative, Path: filepath.Join(root, rel)}
		name := filepath.Base(rel)
		id := InstanceID(name, ImportIdentity(name, "plugin", src))
		pid := lifecycle.PluginRuntimeID(id)
		require.Empty(t, ids[pid])
		ids[pid] = rel
		err := c.InstallFromSource(ctx, SourceInstallRequest{ExtensionID: id, Name: name, ExtType: "plugin", Principal: "user", TrustTier: 1, Source: src})
		require.NoError(t, err, rel)
	}
	rows, err := c.extRepo.ListPlugins(ctx)
	require.NoError(t, err)
	require.Len(t, rows, len(ids))
	provider := lifecycle.NewAgentDefinitionProvider(c.extRepo, t.TempDir(), nil, nil)
	experts, _, err := provider.ListExperts(ctx)
	require.NoError(t, err)
	seen := map[string]int{}
	for _, e := range experts {
		rel := ids[e.PluginID]
		require.True(t, strings.HasPrefix(rel, "experts/"))
		seen[rel]++
		profile, _, err := provider.ResolveNamedExpert(ctx, e.Agent.Name)
		require.NoError(t, err, rel)
		require.NotEmpty(t, profile.Instructions)
		require.Equal(t, e.Type == "team", profile.AllowDelegation)
	}
	require.Len(t, seen, 6)
	t.Logf("installed=%d resolved=%v", len(rows), seen)
}

func TestImportLocalArchive(t *testing.T) {
	c, _ := upstreamHarness(t, nil)
	file := filepath.Join(t.TempDir(), "desk.zip")
	require.NoError(t, os.WriteFile(file, zipBytes(t, map[string]string{
		"desk/plugin.json":                        `{"name":"desk"}`,
		"desk/com.doubao/workbench/manifest.json": `{"schemaVersion":"1.0","reconfig":{"home":{"mode":"overlay","welcome":{"title":"Hi"}}}}`,
	}), 0600))
	src, err := pluginspec.ParseSourceSpec(file)
	require.NoError(t, err)
	preview, digest, err := PreviewLocal(src)
	require.NoError(t, err)
	require.Equal(t, "Hi", preview.Workbench.Greeting)
	id := InstanceID("desk", ImportIdentity("desk", "plugin", src))
	require.NoError(t, c.InstallFromSource(t.Context(), SourceInstallRequest{ExtensionID: id, PreviewDigest: digest, Name: "desk", ExtType: "plugin", Principal: "user", TrustTier: 1, Source: src}))
	rows, err := c.extRepo.ListPlugins(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Contains(t, rows[0].Manifest, `"greeting":"Hi"`)
}
