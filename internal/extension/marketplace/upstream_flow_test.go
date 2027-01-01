package marketplace

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/polarisagi/polaris/internal/downloader"

	"github.com/stretchr/testify/require"

	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/store"
	"github.com/polarisagi/polaris/internal/store/repo"
)

const cardFixture = `"mode":"upstream","card":{"zh":{"name":"测试","summary":"摘要"},"topic":["example"]}`
const remoteFixture = `{"kind":"mcp",` + cardFixture + `,"source":{"type":"mcp","mcpServers":{"demo":{"type":"streamable-http","url":"https://example.org/mcp","headers":{"Authorization":"Bearer ${user_config.token}"}}},"userConfig":{"token":{"type":"string","required":true,"sensitive":true}}}}`

func catalogFixture(items string) string { return `{"version":2,"entries":{` + items + `}}` }

func TestUpstreamValidation(t *testing.T) {
	for _, raw := range []string{`{"version":3,"entries":{}}`, catalogFixture(`"a":` + remoteFixture + `,"a":` + remoteFixture), catalogFixture(`"a":` + strings.Replace(remoteFixture, `"kind":`, `"kind":"skill","kind":`, 1)), catalogFixture(`"a":` + strings.Replace(remoteFixture, "user_config.token", "user_config.other", 1))} {
		_, _, err := parseUpstreams([]byte(raw))
		require.Error(t, err)
	}
	rows, bad, err := parseUpstreams([]byte(catalogFixture(`"skill-prefix":` + remoteFixture + `,"bad":{"kind":"skill"},"local":{"kind":"plugin","mode":"local","reason":"wrapper"},"other":{"kind":"mcp","mode":"review","reason":"source"}`)))
	require.NoError(t, err)
	require.Len(t, bad, 1)
	require.Len(t, rows, 1)
	require.Equal(t, "mcp", rows[0].Type)
	changed, _, err := parseUpstreams([]byte(catalogFixture(`"skill-prefix":` + strings.Replace(remoteFixture, "测试", "修改", 1))))
	require.NoError(t, err)
	require.Equal(t, rows[0].SourcePin, changed[0].SourcePin)
}

func upstreamHarness(t *testing.T, files mapTransport) (*CatalogInstaller, func(string) error) {
	ctx := t.Context()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "p.db"), schema.FS)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	r := repo.NewSQLiteExtensionRepository(db.DB())
	mp := protocol.Marketplace{ID: officialID, RepoURL: officialURL, Type: "plugin", TrustTier: 3, IsBuiltin: 1, Enabled: 1}
	require.NoError(t, r.SeedMarketplace(ctx, mp))
	fetch := testFetcher(t, files)
	syncer := NewCatalogSync(r, nil, fetch.http, t.TempDir())
	pg := &mockPolicyGate{allowed: true}
	fsm := lifecycle.NewInstallFSM(r)
	fsm.RegisterInstaller(lifecycle.NewPluginInstaller(r, nopConnector{}, &memSkills{}).WithPolicyGate(pg))
	mgr := NewManager(r, nil, pg, &mockPrefs{}, nil, nil, &mockOutbox{}).WithInstallFSM(fsm)
	return NewCatalogInstaller(mgr, r, fetch, syncer, t.TempDir()), func(raw string) error {
		root := syncer.MarketplaceDir(mp.ID)
		writeTree(t, root, map[string]string{"catalog/upstreams.json": raw})
		_, err := syncer.Sync(ctx, mp, true)
		return err
	}
}

func TestUpstreamRemote(t *testing.T) {
	ctx := t.Context()
	c, syncer := upstreamHarness(t, nil)
	require.NoError(t, syncer(catalogFixture(`"service":`+remoteFixture)))
	servers, err := c.extRepo.ListMCPServers(ctx)
	require.NoError(t, err)
	require.Empty(t, servers)
	req := CatalogInstallRequest{CatalogID: officialID + "/service", Principal: "user"}
	id, err := c.Install(ctx, req)
	require.NoError(t, err)
	servers, err = c.extRepo.ListMCPServers(ctx)
	require.NoError(t, err)
	require.Len(t, servers, 1)
	require.False(t, servers[0].Enabled)
	cfg := lifecycle.NewPluginConfigService(c.extRepo, nil)
	pid := lifecycle.PluginRuntimeID(id)
	_, missing, err := cfg.ResolveStrings(ctx, pid, "", true)
	require.NoError(t, err)
	require.Equal(t, []string{"token"}, missing)
	require.Error(t, cfg.SaveValues(ctx, pid, []lifecycle.ConfigUpdate{{Key: "token", Value: json.RawMessage(`"secret"`)}}))
	require.Error(t, syncer("{}"))
	_, err = c.ResolveVersion(ctx, req.CatalogID)
	require.NoError(t, err)
	require.NoError(t, syncer(catalogFixture(`"service":`+strings.Replace(remoteFixture, "example.org", "other.org", 1))))
	req.ExtensionID = id
	require.Error(t, c.Upgrade(ctx, req))
	require.NoError(t, c.mgr.UninstallExtension(ctx, req.CatalogID))
}

func releaseFixture(t *testing.T, files mapTransport, version string) string {
	url := "https://api.skillhub.cn/api/v1/download?slug=@owner/name&version=" + version
	files[url] = zipBytes(t, map[string]string{"SKILL.md": "---\nname: first\ndescription: test\n---\n" + version, "_meta.json": `{"slug":"@owner/name","version":"` + version + `"}`})
	return catalogFixture(fmt.Sprintf(`"demo":{"kind":"skill",%s,"source":{"type":"archive","url":"%s","sha256":"%x"}}`, cardFixture, url, sha256.Sum256(files[url])))
}

func TestUpstreamUpgradeRollback(t *testing.T) {
	ctx := t.Context()
	files := mapTransport{}
	c, syncer := upstreamHarness(t, files)
	require.NoError(t, syncer(releaseFixture(t, files, "1.0.0")))
	req := CatalogInstallRequest{CatalogID: officialID + "/demo", Principal: "user"}
	id, err := c.Install(ctx, req)
	require.NoError(t, err)
	req.ExtensionID = id
	require.NoError(t, syncer(releaseFixture(t, files, "2.0.0")))
	require.NoError(t, c.Upgrade(ctx, req))
	req.Rollback = true
	require.NoError(t, c.Upgrade(ctx, req))
	row, err := c.extRepo.GetInstance(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "1.0.0", row.InstalledVersion)
	req.Rollback = false
	raw := releaseFixture(t, files, "3.0.0")
	require.NoError(t, syncer(raw))
	for url := range files {
		files[url] = []byte("tampered")
	}
	require.Error(t, c.Upgrade(ctx, req))
	row, err = c.extRepo.GetInstance(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "installed", row.Status)
	require.Equal(t, "1.0.0", row.InstalledVersion)
	writeTree(t, row.InstallPath, map[string]string{"local": "edited"})
	require.ErrorContains(t, c.Upgrade(ctx, req), "本地修改")
}

func TestUpstreamClawEvidence(t *testing.T) {
	for _, slug := range []string{"multi-search-engine", "shippage", "erdmannsilva-perplexity"} {
		t.Run(slug, func(t *testing.T) {
			u := "https://clawhub.ai/api/v1/download?slug=" + slug + "&owner=alice&version=2.0.0"
			base := "https://clawhub.ai/api/v1/skills/" + slug
			meta := `{"slug":"perplexity","version":"1.0.0"}`
			content := "---\nname: example\ndescription: test\n---\n"
			files := mapTransport{base + "?ownerHandle=alice": []byte(`{"skill":{"slug":"` + slug + `"},"owner":{"handle":"alice"}}`), base + "/versions/2.0.0?ownerHandle=alice": []byte(fmt.Sprintf(`{"version":{"version":"2.0.0","files":[{"path":"SKILL.md","sha256":"%x"},{"path":"_meta.json","sha256":"%x"}]}}`, sha256.Sum256([]byte(content)), sha256.Sum256([]byte(meta))))}
			for _, text := range []string{content, "changed"} {
				files[u] = zipBytes(t, map[string]string{"SKILL.md": text, "_meta.json": meta})
				s := upstreamSource{Type: "archive", URL: u, SHA256: fmt.Sprintf("%x", sha256.Sum256(files[u]))}
				err := testFetcher(t, files).fetchRelease(t.Context(), s, t.TempDir())
				if text == content {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
				}
			}
		})
	}
}

func TestUpstreamFiles(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: test\n---\nx", "skills/b/SKILL.md": "---\nname: b\ndescription: test\n---\ny"})
	require.NoError(t, checkGitTree(root, "skills/a"))
	require.Error(t, checkGitTree(root, "../other"))
	skills, err := pluginspec.UpstreamSkills(root)
	require.NoError(t, err)
	require.Len(t, skills, 2)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(root, "escape")))
	require.Error(t, checkGitTree(root, "."))
	bad := filepath.Join(t.TempDir(), "bad.zip")
	require.NoError(t, os.WriteFile(bad, zipBytes(t, map[string]string{"../file": "x"}), 0600))
	require.Error(t, checkZip(bad))
}

func TestUpstreamNPM(t *testing.T) {
	tgz := tgzBytes(t, map[string]string{"package/package.json": `{"name":"demo","version":"1.0.0","bin":"bin.js"}`, "package/bin.js": "// fixture"})
	sum := sha512.Sum512(tgz)
	sri := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	files := mapTransport{defaultNPMRegistry + "/demo": []byte(`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.npmjs.org/demo.tgz","integrity":"` + sri + `"}}}}`), defaultNPMRegistry + "/demo.tgz": tgz}
	srv := pluginspec.MCPServer{Type: "stdio", Command: "npx", Args: []string{"-y", "demo@1.0.0", "--mcp"}}
	s := upstreamSource{Type: "mcp", Integrity: sri, MCPServers: map[string]pluginspec.MCPServer{"server": srv}}
	f := testFetcher(t, files)
	dest := filepath.Join(t.TempDir(), "test")
	require.NoError(t, f.stageUpstream(context.Background(), s, dest))
	require.NoError(t, pinNode(dest, &srv))
	require.True(t, filepath.IsAbs(srv.Command))
	require.Contains(t, srv.Args, filepath.Join(dest, "bin.js"))
	s.Integrity = "sha512-invalid"
	require.Error(t, f.stageUpstream(t.Context(), s, filepath.Join(t.TempDir(), "test")))
}

func TestUpstreamSubscribedAndCancelled(t *testing.T) {
	ctx := t.Context()
	files := mapTransport{}
	c, syncer := upstreamHarness(t, files)
	require.NoError(t, syncer(releaseFixture(t, files, "1.0.0")))
	req := CatalogInstallRequest{CatalogID: officialID + "/demo", Principal: "user"}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	_, err := c.Install(stopped, req)
	require.Error(t, err)
	c.pending.Store(req.CatalogID, true)
	_, err = c.Install(ctx, req)
	require.ErrorContains(t, err, "in progress")
	c.pending.Delete(req.CatalogID)
	id, err := c.Install(ctx, req)
	require.NoError(t, err)
	_, entry, err := c.catalogEntryDirect(ctx, req.CatalogID)
	require.NoError(t, err)
	enable := true
	req.ExtensionID, req.AutoUpdate, req.SourcePin = id, &enable, entry.SourcePin
	require.NoError(t, c.Upgrade(ctx, req))
	require.NoError(t, syncer(releaseFixture(t, files, "1.1.0")))
	require.NoError(t, c.UpdateSubscriptions(ctx))
	row, err := c.extRepo.GetInstance(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "1.1.0", row.InstalledVersion)
}

func TestUpstreamExpertBinding(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"catalog/agent-bindings.json": `{"version":1,"upstream":{"suite":{"research":"real-name"}},"aliases":{"legacy:old":"suite:research","old:local":"local:lead"}}`,
		"agents/other.md":             "---\nname: real-name\ndescription: research\n---\nResearch.",
	})
	rows := []protocol.RegistryEntry{{Name: "suite", Type: "plugin", Upstream: json.RawMessage(`{}`)}, {Name: "local", Entry: json.RawMessage(`{"name":"local"}`), Experts: []protocol.PluginExpert{{ID: "lead"}}}}
	require.NoError(t, applyBindings(root, rows))
	p, err := pluginspec.Load(root, pluginspec.LoadOptions{})
	require.NoError(t, err)
	require.NoError(t, bindExternal(p, rows[0].Experts))
	require.Equal(t, []string{"legacy:old"}, p.Experts[0].Aliases)
	require.Contains(t, string(rows[1].Entry), "old:local")
	p.Agents = nil
	require.Error(t, bindExternal(p, rows[0].Experts))
	require.Error(t, agentBindings{Aliases: map[string]string{"old:x": "new:y"}}.attach(nil))
}

func TestUpstreamGitSnapshot(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	writeTree(t, dir, map[string]string{"sub/plugin.json": `{"name":"example"}`, "sub/agents/file.md": "---\nname: test\ndescription: Demo\n---\nTask"})
	git("add", "sub")
	git("-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture")
	sha := git("rev-parse", "HEAD")
	require.Equal(t, sha, downloader.GitHeadHash(dir))
	require.NoError(t, checkGitTree(dir, "sub"))
	p, err := loadReviewedPlugin(filepath.Join(dir, "sub"))
	require.NoError(t, err)
	require.Equal(t, "test", p.Agents[0].Name)
}
