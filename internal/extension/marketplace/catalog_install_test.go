package marketplace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/internal/store"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

type memSkills struct{ names []string }

func (m *memSkills) Register(_ context.Context, meta types.SkillMeta) error {
	m.names = append(m.names, meta.Name)
	return nil
}
func (m *memSkills) Get(context.Context, string, string) (*types.SkillMeta, error) { return nil, nil }
func (m *memSkills) List(context.Context, types.SkillFilter) ([]types.SkillMeta, error) {
	return nil, nil
}
func (m *memSkills) Deprecate(context.Context, string, string, string) error { return nil }

type nopConnector struct{}

func (nopConnector) StartFromDB(context.Context, string) error { return nil }
func (nopConnector) GetClient(string) protocol.MCPClient       { return nil }
func (nopConnector) Remove(string)                             {}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCatalog_SyncAndInstallWithDependencies(t *testing.T) {
	ctx := context.Background()
	s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "p.db"), schema.FS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	extRepo := repo.NewSQLiteExtensionRepository(s.DB())
	data := t.TempDir()

	mkt := filepath.Join(t.TempDir(), "mkt")
	writeTree(t, mkt, map[string]string{
		".claude-plugin/marketplace.json": `{"name":"team","owner":{"name":"T"},"plugins":[
		  {"name":"app","source":"./plugins/app"},
		  {"name":"lib","source":"./plugins/lib","version":"1.0.0"},
		  {"name":"loop-a","source":"./plugins/loop-a"},
		  {"name":"loop-b","source":"./plugins/loop-b"},
		  {"name":"far","source":"./plugins/far"},
		  {"name":"needs-new","source":"./plugins/needs-new"}]}`,
		"plugins/app/.claude-plugin/plugin.json":       `{"name":"app","dependencies":["lib"]}`,
		"plugins/app/skills/a/SKILL.md":                "---\nname: a\ndescription: d\n---\nx",
		"plugins/lib/.claude-plugin/plugin.json":       `{"name":"lib","version":"1.0.0"}`,
		"plugins/lib/skills/l/SKILL.md":                "---\nname: l\ndescription: d\n---\nx",
		"plugins/loop-a/.claude-plugin/plugin.json":    `{"name":"loop-a","dependencies":["loop-b"]}`,
		"plugins/loop-b/.claude-plugin/plugin.json":    `{"name":"loop-b","dependencies":["loop-a"]}`,
		"plugins/far/.claude-plugin/plugin.json":       `{"name":"far","dependencies":[{"name":"x","marketplace":"other"}]}`,
		"plugins/far/skills/f/SKILL.md":                "---\nname: f\ndescription: d\n---\nx",
		"plugins/needs-new/.claude-plugin/plugin.json": `{"name":"needs-new","dependencies":[{"name":"lib","version":"^2.0"}]}`,
	})
	skills := filepath.Join(t.TempDir(), "skills")
	writeTree(t, skills, map[string]string{"skills/.curated/pdf/SKILL.md": "---\nname: pdf\ndescription: PDF tools\n---\nbody"})

	sync := NewCatalogSync(extRepo, nil, network.NewSafeHTTPClient(nil), filepath.Join(data, "cache"))
	if rows, err := sync.Sync(ctx, protocol.Marketplace{ID: "org/team", Type: "plugin", RepoURL: mkt, TrustTier: 2}, false); err != nil || len(rows) != 6 {
		t.Fatalf("plugin sync: %d %v", len(rows), err)
	}
	if rows, err := sync.Sync(ctx, protocol.Marketplace{ID: "org/skills", Type: "skill", RepoURL: skills, TrustTier: 2}, false); err != nil ||
		len(rows) != 1 || rows[0].ID != "org/skills/skills/.curated/pdf" {
		t.Fatalf("skill sync: %+v %v", rows, err)
	}

	fsm := lifecycle.NewInstallFSM(extRepo)
	fsm.RegisterInstaller(lifecycle.NewPluginInstaller(extRepo, nopConnector{}, nil))
	skillReg := &memSkills{}
	fsm.RegisterInstaller(lifecycle.NewSkillInstaller(extRepo, skillReg))
	mgr := NewManager(extRepo, nil, &mockPolicyGate{allowed: true}, &mockPrefs{}, nil, nil, &mockOutbox{}).WithInstallFSM(fsm)
	inst := NewCatalogInstaller(mgr, extRepo, NewSourceFetcher(network.NewSafeHTTPClient(nil), t.TempDir()), sync, filepath.Join(data, "extensions"))

	appExt, err := inst.Install(ctx, CatalogInstallRequest{CatalogID: "org/team/app", Principal: "user"})
	if err != nil {
		t.Fatal(err)
	}
	enabled := map[string]bool{}
	plugins, _ := extRepo.ListPlugins(ctx)
	for _, p := range plugins {
		enabled[p.Name] = p.Enabled
	}
	if !enabled["lib"] || !enabled["app"] {
		t.Fatalf("dependency must be installed first and both enabled: %v", enabled)
	}
	if _, err := inst.Install(ctx, CatalogInstallRequest{CatalogID: "org/team/loop-a", Principal: "user"}); err == nil ||
		!strings.Contains(err.Error(), "circular") {
		t.Fatalf("circular dependency must fail: %v", err)
	}
	if _, err := inst.Install(ctx, CatalogInstallRequest{CatalogID: "org/team/far", Principal: "user"}); err != nil {
		t.Fatal(err)
	}
	plugins, _ = extRepo.ListPlugins(ctx)
	for _, p := range plugins {
		if p.Name == "far" && p.Enabled {
			t.Fatal("unresolvable cross-marketplace dependency: installed but disabled")
		}
	}
	// 已装 lib 1.0.0 不满足 ^2.0，且无满足全部范围的版本：冲突，原安装不动。
	if _, err := inst.Install(ctx, CatalogInstallRequest{CatalogID: "org/team/needs-new", Principal: "user"}); err == nil ||
		!strings.Contains(err.Error(), "conflicting version requirements") {
		t.Fatalf("conflicting constraints must fail: %v", err)
	}
	// 依赖方移除后，作为依赖自动安装的 lib 可被 prune；用户直接安装的 app 不受影响。
	if err := extRepo.UninstallCleanup(ctx, "pl_"+strings.TrimPrefix(appExt, "ext_"), "", "plugin"); err != nil {
		t.Fatal(err)
	}
	pruned, err := inst.Prune(ctx)
	if err != nil || len(pruned) != 1 || pruned[0] != "org/team/lib" {
		t.Fatalf("prune: %v %v", pruned, err)
	}
	if _, err := inst.Install(ctx, CatalogInstallRequest{CatalogID: "org/skills/skills/.curated/pdf", Principal: "user"}); err != nil {
		t.Fatalf("skill install: %v", err)
	}
	if len(skillReg.names) != 1 || skillReg.names[0] != "skill:pdf" {
		t.Fatalf("skill registered: %v", skillReg.names)
	}
}

func TestKnowledgeWorkAliasIdentityConflicts(t *testing.T) {
	const legacyData = "polarisagi/polaris-official/polaris-knowledge-work-data"
	const legacyFinance = "polarisagi/polaris-official/polaris-knowledge-work-finance"
	const dataID = "anthropic/knowledge-work-plugins/data"
	const financeID = "anthropic/knowledge-work-plugins/finance"
	source := protocol.Marketplace{ID: KnowledgeWorkPluginsMarketplaceID, RepoURL: "https://github.com/anthropics/knowledge-work-plugins", ComponentPolicy: ComponentPolicySkillsOnly,
		CatalogAliases: map[string]string{legacyData: dataID, legacyFinance: financeID}}

	newInstaller := func(t *testing.T, catalogID, instanceID string) (*CatalogInstaller, context.Context, func()) {
		t.Helper()
		ctx := context.Background()
		storeDB, err := store.OpenSQLite(filepath.Join(t.TempDir(), "aliases.db"), schema.FS)
		if err != nil {
			t.Fatal(err)
		}
		extRepo := repo.NewSQLiteExtensionRepository(storeDB.DB())
		sync := NewCatalogSync(extRepo, nil, network.NewSafeHTTPClient(nil), t.TempDir())
		sync.trusted = map[string]protocol.Marketplace{source.ID: source}
		installer := NewCatalogInstaller(nil, extRepo, nil, sync, t.TempDir())
		if instanceID != "" {
			_, err = storeDB.DB().Exec(`INSERT INTO extension_instances(id,ext_type,origin,catalog_id,name,installed_version,trust_tier,runtime_id,config,status) VALUES(?,?,?,?,?,?,?,?,?,?)`, instanceID, "plugin", "marketplace", catalogID, catalogID, "", 3, "", "{}", "installed")
			if err != nil {
				t.Fatal(err)
			}
		}
		return installer, ctx, func() { _ = storeDB.Close() }
	}

	t.Run("different packages coexist", func(t *testing.T) {
		inst, ctx, closeDB := newInstaller(t, financeID, "finance-instance")
		defer closeDB()
		if err := inst.rejectDuplicateAliasInstall(ctx, dataID, "data-instance"); err != nil {
			t.Fatalf("data and finance must coexist: %v", err)
		}
	})
	t.Run("same package legacy and upstream conflict", func(t *testing.T) {
		inst, ctx, closeDB := newInstaller(t, legacyFinance, "finance-instance")
		defer closeDB()
		if err := inst.rejectDuplicateAliasInstall(ctx, financeID, "new-instance"); err == nil {
			t.Fatal("expected duplicate alias install to be rejected")
		}
	})
	t.Run("same instance can migrate in place", func(t *testing.T) {
		inst, ctx, closeDB := newInstaller(t, legacyFinance, "finance-instance")
		defer closeDB()
		if err := inst.rejectDuplicateAliasInstall(ctx, legacyFinance, "finance-instance"); err != nil {
			t.Fatalf("same-instance upgrade rejected: %v", err)
		}
	})
}
