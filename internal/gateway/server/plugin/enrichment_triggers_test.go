package plugin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

type countingEnrichProvider struct {
	calls atomic.Int32
}

func (p *countingEnrichProvider) ID() string      { return "counting-fake" }
func (p *countingEnrichProvider) ModelID() string { return "counting-model-v1" }
func (p *countingEnrichProvider) Capabilities() types.ProviderCapabilities {
	return types.ProviderCapabilities{}
}
func (p *countingEnrichProvider) Tokenizer() protocol.TokenizerAdapter { return nil }
func (p *countingEnrichProvider) StreamInfer(_ context.Context, _ []types.Message, _ ...types.InferOption) (<-chan types.StreamEvent, error) {
	ch := make(chan types.StreamEvent)
	close(ch)
	return ch, nil
}
func (p *countingEnrichProvider) Infer(_ context.Context, _ []types.Message, _ ...types.InferOption) (*types.ProviderResponse, error) {
	p.calls.Add(1)
	return &types.ProviderResponse{
		Content: `{"name_zh":"自动草稿工具","summary_zh":"用于验证自动触发草稿。","topic":["databases"],"department":["data"],"industry":[],"life":[],"rationale":"自动测试","confidence":"high","doc_zh":"# 自动草稿工具\n\n仅作草稿预览。"}`,
	}, nil
}

type stubTriggerInstaller struct {
	ExtensionInstaller
	repo protocol.ExtensionRepository
}

func (s *stubTriggerInstaller) Authorize(_ context.Context, _ protocol.ExtensionInstallRequest) error {
	return nil
}
func (s *stubTriggerInstaller) AuthorizeAction(_ context.Context, _, _ string, _ any) error {
	return nil
}
func (s *stubTriggerInstaller) InstallExtension(ctx context.Context, req protocol.ExtensionInstallRequest) error {
	return s.repo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID:               req.ExtensionID,
		ExtType:          req.ExtType,
		Origin:           cond(req.CatalogID == "", "user", "marketplace"),
		CatalogID:        req.CatalogID,
		Name:             req.Name,
		InstalledVersion: "1.0.0",
		Publisher:        req.Publisher,
		TrustTier:        req.TrustTier,
		RuntimeID:        req.RuntimeID,
		InstallPath:      req.LocalPath,
		Config:           req.Config,
		Status:           "installed",
	})
}
func (s *stubTriggerInstaller) UninstallExtension(_ context.Context, _ string) error { return nil }
func (s *stubTriggerInstaller) UpdateInstance(_ context.Context, _ string, _ marketplace.InstanceUpdate) error {
	return nil
}
func (s *stubTriggerInstaller) ListInstances(ctx context.Context) ([]types.ExtInstanceRow, error) {
	return s.repo.ListInstances(ctx)
}

type stubCatalogInstaller struct {
	CatalogInstaller
	repo       protocol.ExtensionRepository
	installDir string
}

func (s *stubCatalogInstaller) Install(ctx context.Context, req marketplace.CatalogInstallRequest) (string, error) {
	dir := filepath.Join(s.installDir, req.ExtensionID)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Installed Plugin\n\nRuns PostgreSQL analytics."), 0o644)
	_ = s.repo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID: req.ExtensionID, ExtType: "plugin", Origin: "marketplace", CatalogID: req.CatalogID,
		Name: "installed-plugin", InstalledVersion: "1.0.0", Status: "installed", InstallPath: dir,
	})
	return req.ExtensionID, nil
}
func (s *stubCatalogInstaller) Upgrade(_ context.Context, _ marketplace.CatalogInstallRequest) error {
	return nil
}
func (s *stubCatalogInstaller) ResolveVersion(_ context.Context, _ string) (string, error) {
	return "", nil
}
func (s *stubCatalogInstaller) InstallFromSource(ctx context.Context, req marketplace.SourceInstallRequest) error {
	dir := filepath.Join(s.installDir, req.ExtensionID)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Custom Skill\n\nAutomates git pull requests."), 0o644)
	return s.repo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID: req.ExtensionID, ExtType: req.ExtType, Origin: "user",
		Name: req.Name, InstalledVersion: "1.0.0", Status: "installed", InstallPath: dir,
	})
}

type stubMutableSync struct {
	repo protocol.ExtensionRepository
	mu   sync.Mutex
	rows map[string][]types.ExtCatalogRow
}

func (s *stubMutableSync) Sync(ctx context.Context, mp protocol.Marketplace, _ bool) ([]types.ExtCatalogRow, error) {
	s.mu.Lock()
	rows := append([]types.ExtCatalogRow(nil), s.rows[mp.ID]...)
	s.mu.Unlock()
	if _, err := s.repo.ReplaceMarketplaceCatalog(ctx, mp.ID, rows); err != nil {
		return nil, err
	}
	return rows, nil
}
func (s *stubMutableSync) LegacyCatalogAliases() map[string]string { return nil }

func setupTriggerTestEnv(t *testing.T) (*PluginHandler, *countingEnrichProvider, *stubMutableSync, string) {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "triggers.db")+"?_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, f := range []string{"015_mcp_servers.sql", "018_plugin_marketplaces.sql", "019_extension_catalog.sql", "020_extension_instances.sql"} {
		ddl, err := schema.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}

	extRepo := repo.NewSQLiteExtensionRepository(db)
	root := t.TempDir()
	installRoot := filepath.Join(root, "extensions", "installed")
	prov := &countingEnrichProvider{}
	loc := marketplace.NewDocLocator(extRepo, network.NewSafeHTTPClient(nil), root, "", installRoot)
	svc := marketplace.NewCustomEnrichmentService(extRepo, loc, prov)
	svc.Start(context.Background())
	t.Cleanup(svc.Stop)

	syncer := &stubMutableSync{repo: extRepo, rows: map[string][]types.ExtCatalogRow{}}
	h := &PluginHandler{
		DB:                   db,
		ExtRepo:              extRepo,
		InstallMgr:           &stubTriggerInstaller{repo: extRepo},
		Catalog:              &stubCatalogInstaller{repo: extRepo, installDir: installRoot},
		CatalogSync:          syncer,
		DocLocator:           loc,
		CustomEnrichment:     svc,
		ClearToolSchemaCache: func() {},
	}
	return h, prov, syncer, root
}

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal(msg)
}

func enableAutoDraftPolicy(t *testing.T, h *PluginHandler, user, sourceKey string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"source_key":             sourceKey,
		"auto_draft_enabled":     true,
		"allow_private_outbound": true,
	})
	w := httptest.NewRecorder()
	h.HandleUpdateEnrichmentPolicy(w, withTestUser(httptest.NewRequest(http.MethodPut, "/v1/plugins/enrichment/policy", bytes.NewReader(body)), user))
	if w.Code != http.StatusOK {
		t.Fatalf("enable auto draft %s/%s: %d %s", user, sourceKey, w.Code, w.Body.String())
	}
}

func TestAutoTriggers_ImportInstallAndMarketplaceDiff(t *testing.T) {
	h, prov, syncer, root := setupTriggerTestEnv(t)
	ctx := context.Background()

	// 准备自定义市场与初始条目
	if err := h.ExtRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID: "team-mp", Name: "Team MP", Type: "plugin", RepoURL: "https://github.com/acme/team-mp",
		IsBuiltin: 0, TrustTier: 2, Enabled: 1,
	}); err != nil {
		t.Fatal(err)
	}
	mkRow := func(id, name, ver, desc string) types.ExtCatalogRow {
		p, _ := json.Marshal(protocol.RegistryEntry{
			ID: id, MarketplaceID: "team-mp", Type: "plugin", Name: name, Description: desc, Version: ver, TrustTier: 2,
		})
		return types.ExtCatalogRow{
			ID: id, MarketplaceID: "team-mp", Type: "plugin", Name: name, Description: desc, Version: ver, TrustTier: 2, Payload: string(p),
		}
	}
	syncer.rows["team-mp"] = []types.ExtCatalogRow{
		mkRow("team-mp/stable", "stable", "1.0.0", "Stable tool"),
		mkRow("team-mp/changing", "changing", "1.0.0", "Initial description"),
	}
	if _, err := h.ExtRepo.ReplaceMarketplaceCatalog(ctx, "team-mp", syncer.rows["team-mp"]); err != nil {
		t.Fatal(err)
	}

	// 1. 默认关闭时：浏览列表、查文档、切换语言、同步均零调用
	for _, path := range []string{
		"/v1/plugins/catalog",
		"/v1/plugins/documentation?catalog_id=team-mp/stable&locale=zh-CN",
		"/v1/plugins/documentation?catalog_id=team-mp/stable&locale=en",
	} {
		w := httptest.NewRecorder()
		if path == "/v1/plugins/catalog" {
			h.HandleListPluginCatalog(w, withTestUser(httptest.NewRequest(http.MethodGet, path, nil), "alice"))
		} else {
			h.HandleGetPluginDocumentation(w, withTestUser(httptest.NewRequest(http.MethodGet, path, nil), "alice"))
		}
	}
	if prov.calls.Load() != 0 {
		t.Fatalf("read-only operations must make 0 calls, got %d", prov.calls.Load())
	}

	// 为 alice 开启 user 与 team-mp 的自动草稿 + 持久授权（bob 未开启）
	enableAutoDraftPolicy(t, h, "alice", "user")
	enableAutoDraftPolicy(t, h, "alice", "team-mp")

	// 2. 启动后台同步（无主体）与无变化手动同步：均零调用
	if _, err := h.SyncAllMarketplaces(ctx, false); err != nil {
		t.Fatal(err)
	}
	wNoChange := httptest.NewRecorder()
	h.HandleSyncMarketplaces(wNoChange, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/marketplaces/sync?marketplace_id=team-mp", nil), "alice"))
	if wNoChange.Code != http.StatusOK {
		t.Fatalf("sync want 200, got %d", wNoChange.Code)
	}
	// 无认证请求同步：严禁代替用户触发
	wUnauth := httptest.NewRecorder()
	h.HandleSyncMarketplaces(wUnauth, httptest.NewRequest(http.MethodPost, "/v1/plugins/marketplaces/sync?marketplace_id=team-mp", nil))
	time.Sleep(100 * time.Millisecond)
	if prov.calls.Load() != 0 {
		t.Fatalf("startup / no-change / unauthenticated sync must make 0 calls, got %d", prov.calls.Load())
	}

	// 3. 既有市场仅 team-mp/changing 发生实际内容变化 → 仅对变化条目异步产出草稿，不自动采用
	syncer.mu.Lock()
	syncer.rows["team-mp"] = []types.ExtCatalogRow{
		mkRow("team-mp/stable", "stable", "1.0.0", "Stable tool"),
		mkRow("team-mp/changing", "changing", "1.1.0", "Updated SQL analytics description"),
	}
	syncer.mu.Unlock()
	wChanged := httptest.NewRecorder()
	h.HandleSyncMarketplaces(wChanged, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/marketplaces/sync?marketplace_id=team-mp", nil), "alice"))
	if wChanged.Code != http.StatusOK {
		t.Fatalf("changed sync want 200, got %d", wChanged.Code)
	}
	waitForCondition(t, 3*time.Second, func() bool {
		ds, _ := h.CustomEnrichment.ListDraftsByCatalog(ctx, "alice", "team-mp/changing")
		return len(ds) == 1 && ds[0].Status == "ready"
	}, "changed entry must produce ready auto draft for alice")
	if prov.calls.Load() != 1 {
		t.Fatalf("only changed entry should be enriched, got %d calls", prov.calls.Load())
	}
	if ds, _ := h.CustomEnrichment.ListDraftsByCatalog(ctx, "alice", "team-mp/stable"); len(ds) != 0 {
		t.Fatalf("unchanged entry must have no draft: %+v", ds)
	}
	if ds, _ := h.CustomEnrichment.ListDraftsByCatalog(ctx, "bob", "team-mp/changing"); len(ds) != 0 {
		t.Fatalf("bob must not get alice auto draft: %+v", ds)
	}
	if cls, _ := h.ExtRepo.GetUserClassification(ctx, "alice", "team-mp/changing"); cls != nil {
		t.Fatalf("auto draft must never auto-adopt: %+v", cls)
	}

	// 4. 自建导入（技能）：为 alice 触发草稿，未授权 bob 零调用
	skillSrcDir := filepath.Join(root, "local-skill")
	if err := os.MkdirAll(skillSrcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrcDir, "SKILL.md"), []byte("# My Skill\n\nHelps git review."), 0o644); err != nil {
		t.Fatal(err)
	}
	createBody, _ := json.Marshal(map[string]string{"name": "my-skill", "source": skillSrcDir})
	wSkill := httptest.NewRecorder()
	h.HandleCreateSkill(wSkill, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/skills/create", bytes.NewReader(createBody)), "alice"))
	if wSkill.Code != http.StatusAccepted {
		t.Fatalf("create skill want 202, got %d: %s", wSkill.Code, wSkill.Body.String())
	}
	var skillResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(wSkill.Body.Bytes(), &skillResp)
	waitForCondition(t, 3*time.Second, func() bool {
		ds, _ := h.CustomEnrichment.ListDraftsByCatalog(ctx, "alice", skillResp.ID)
		return len(ds) == 1 && ds[0].Status == "ready"
	}, "custom skill import must trigger ready auto draft for alice")

	// 5. 安装成功（自定义市场条目）：为 alice 触发草稿，不自动采用
	installBody := `{"catalog_id":"team-mp/stable"}`
	wInst := httptest.NewRecorder()
	h.HandleInstallPlugin(wInst, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/install", bytes.NewBufferString(installBody)), "alice"))
	if wInst.Code != http.StatusCreated {
		t.Fatalf("install plugin want 201, got %d: %s", wInst.Code, wInst.Body.String())
	}
	waitForCondition(t, 3*time.Second, func() bool {
		ds, _ := h.CustomEnrichment.ListDraftsByCatalog(ctx, "alice", "team-mp/stable")
		return len(ds) == 1 && ds[0].Status == "ready"
	}, "install success must trigger ready auto draft for alice")
	if cls, _ := h.ExtRepo.GetUserClassification(ctx, "alice", "team-mp/stable"); cls != nil {
		t.Fatalf("install auto draft must never auto-adopt: %+v", cls)
	}
}
