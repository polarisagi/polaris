package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

type stubRegistryClient struct {
	page marketplace.RegistrySearchPage
	item protocol.RegistryEntry
	err  error
}

func (s *stubRegistryClient) SearchPage(_ context.Context, _, _ string, _ int) (marketplace.RegistrySearchPage, error) {
	return s.page, s.err
}

func (s *stubRegistryClient) ResolveServerVersion(_ context.Context, _, _ string) (protocol.RegistryEntry, error) {
	return s.item, s.err
}

func TestHandleListPluginCatalog_ConnectorCuratedVsRegistry(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	for _, f := range []string{"018_plugin_marketplaces.sql", "019_extension_catalog.sql", "020_extension_instances.sql"} {
		ddl, err := schema.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}

	extRepo := repo.NewSQLiteExtensionRepository(db)
	ctx := context.Background()

	// 1. 官方市场（启用）
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID:        "polarisagi/polaris-official",
		Name:      "Polaris Official",
		Type:      "plugin",
		Publisher: "Polaris AI",
		RepoURL:   "https://github.com/polarisagi/polaris-official",
		Enabled:   1,
		SortOrder: 0,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 外部内置 MCP Registry 市场（真实内置身份）
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID:        marketplace.BuiltinMCPRegistryID,
		Name:      "MCP Registry",
		Type:      "mcp",
		Publisher: "modelcontextprotocol",
		RepoURL:   marketplace.BuiltinMCPRegistryURL,
		IsBuiltin: 1,
		TrustTier: 2,
		Enabled:   1,
		SortOrder: 15,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. 停用的社区市场（enabled = 0）
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID:        "disabled-mp",
		Name:      "Disabled MP",
		Type:      "plugin",
		Publisher: "Community",
		RepoURL:   "https://github.com/community/plugins",
		Enabled:   0,
		SortOrder: 90,
	}); err != nil {
		t.Fatal(err)
	}

	// 准备条目
	// 官方连接器包
	officialConn := protocol.RegistryEntry{
		ID:            "polarisagi/polaris-official/polaris-mcp-github",
		MarketplaceID: "polarisagi/polaris-official",
		Type:          "plugin",
		Name:          "polaris-mcp-github",
		BrowseKinds:   []string{"connector"},
	}
	payloadOfficial, _ := json.Marshal(officialConn)

	// 外部 Registry 连接器旧缓存条目（未安装）
	registryConn := protocol.RegistryEntry{
		ID:            marketplace.BuiltinMCPRegistryID + "/io.example/external-service",
		MarketplaceID: marketplace.BuiltinMCPRegistryID,
		Type:          "mcp",
		Name:          "io.example/external-service",
		BrowseKinds:   []string{"connector"},
	}
	payloadRegistry, _ := json.Marshal(registryConn)

	// 停用市场的未安装条目
	disabledUninstalled := protocol.RegistryEntry{
		ID:            "disabled-mp/some-plugin",
		MarketplaceID: "disabled-mp",
		Type:          "plugin",
		Name:          "some-plugin",
		BrowseKinds:   []string{"plugin"},
	}
	payloadDisabled, _ := json.Marshal(disabledUninstalled)

	// 停用市场的已安装条目
	disabledInstalled := protocol.RegistryEntry{
		ID:            "disabled-mp/installed-plugin",
		MarketplaceID: "disabled-mp",
		Type:          "plugin",
		Name:          "installed-plugin",
		BrowseKinds:   []string{"plugin"},
	}
	payloadDisabledInst, _ := json.Marshal(disabledInstalled)

	// 写入目录
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, "polarisagi/polaris-official", []types.ExtCatalogRow{
		{ID: officialConn.ID, MarketplaceID: officialConn.MarketplaceID, Type: officialConn.Type, Name: officialConn.Name, Payload: string(payloadOfficial)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, marketplace.BuiltinMCPRegistryID, []types.ExtCatalogRow{
		{ID: registryConn.ID, MarketplaceID: registryConn.MarketplaceID, Type: registryConn.Type, Name: registryConn.Name, Payload: string(payloadRegistry)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, "disabled-mp", []types.ExtCatalogRow{
		{ID: disabledUninstalled.ID, MarketplaceID: disabledUninstalled.MarketplaceID, Type: disabledUninstalled.Type, Name: disabledUninstalled.Name, Payload: string(payloadDisabled)},
		{ID: disabledInstalled.ID, MarketplaceID: disabledInstalled.MarketplaceID, Type: disabledInstalled.Type, Name: disabledInstalled.Name, Payload: string(payloadDisabledInst)},
	}); err != nil {
		t.Fatal(err)
	}

	// 标记 disabledInstalled 为已安装实例
	if err := extRepo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID:        "ext_dis",
		CatalogID: disabledInstalled.ID,
		ExtType:   "plugin",
		Origin:    "marketplace",
		Name:      disabledInstalled.Name,
		Status:    "installed",
		Config:    "{}",
	}); err != nil {
		t.Fatal(err)
	}

	h := &PluginHandler{
		DB:      db,
		ExtRepo: extRepo,
		RegistryClient: &stubRegistryClient{
			page: marketplace.RegistrySearchPage{Entries: []protocol.RegistryEntry{registryConn}},
		},
	}

	// ── 场景 1: view=connector 默认（scope=curated）──
	// 必须仅返回本地目录连接器，排除内置 MCP Registry 未安装旧缓存
	reqCurated := httptest.NewRequest("GET", "/v1/plugins/catalog?view=connector", nil)
	wCurated := httptest.NewRecorder()
	h.HandleListPluginCatalog(wCurated, reqCurated)

	var respCurated struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
		Total   int                      `json:"total"`
	}
	if err := json.Unmarshal(wCurated.Body.Bytes(), &respCurated); err != nil {
		t.Fatal(err)
	}
	if respCurated.Total != 1 || respCurated.Catalog[0].ID != officialConn.ID {
		t.Fatalf("expected only official curated connector in default connector view, got: %+v", respCurated.Catalog)
	}

	// ── 场景 2: view=connector&scope=registry&q=external ──
	// 显式按需搜索外部 MCP Registry 时，返回远端实时单页结果
	reqRegistry := httptest.NewRequest("GET", "/v1/plugins/catalog?view=connector&scope=registry&q=external", nil)
	wRegistry := httptest.NewRecorder()
	h.HandleListPluginCatalog(wRegistry, reqRegistry)

	var respRegistry struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
		Total   int                      `json:"total"`
	}
	if err := json.Unmarshal(wRegistry.Body.Bytes(), &respRegistry); err != nil {
		t.Fatal(err)
	}
	if respRegistry.Total != 1 || respRegistry.Catalog[0].ID != registryConn.ID {
		t.Fatalf("expected only registry connector when scope=registry, got: %+v", respRegistry.Catalog)
	}

	// ── 场景 3: 停用市场的过滤规则 ──
	// 未安装的 disabled-mp/some-plugin 必须被排除；已安装的 disabled-mp/installed-plugin 必须保留
	reqAll := httptest.NewRequest("GET", "/v1/plugins/catalog", nil)
	wAll := httptest.NewRecorder()
	h.HandleListPluginCatalog(wAll, reqAll)

	var respAll struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	if err := json.Unmarshal(wAll.Body.Bytes(), &respAll); err != nil {
		t.Fatal(err)
	}
	foundUninstalled := false
	foundInstalled := false
	for _, e := range respAll.Catalog {
		if e.ID == disabledUninstalled.ID {
			foundUninstalled = true
		}
		if e.ID == disabledInstalled.ID {
			foundInstalled = true
		}
	}
	if foundUninstalled {
		t.Fatal("uninstalled entry from disabled marketplace must be excluded")
	}
	if !foundInstalled {
		t.Fatal("installed entry from disabled marketplace must be preserved")
	}
}

type mockCatalogSyncer struct {
	synced []string
}

func (m *mockCatalogSyncer) Sync(ctx context.Context, mp protocol.Marketplace, localOnly bool) ([]types.ExtCatalogRow, error) {
	m.synced = append(m.synced, mp.ID)
	return []types.ExtCatalogRow{
		{ID: mp.ID + "/test-item", MarketplaceID: mp.ID, Type: mp.Type, Name: "test-item", Payload: "{}"},
	}, nil
}

func (m *mockCatalogSyncer) LegacyCatalogAliases() map[string]string {
	return nil
}

func TestSyncMarketplaces_ScopeDoesNotDeleteOtherMarketplaces(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	for _, f := range []string{"018_plugin_marketplaces.sql", "019_extension_catalog.sql", "020_extension_instances.sql"} {
		ddl, err := schema.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}

	extRepo := repo.NewSQLiteExtensionRepository(db)
	ctx := context.Background()

	// 1. 官方市场
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID:        "polarisagi/polaris-official",
		Name:      "Polaris Official",
		Type:      "plugin",
		Enabled:   1,
		SortOrder: 0,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 外部内置 MCP Registry 市场
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID:        marketplace.BuiltinMCPRegistryID,
		Name:      "MCP Registry",
		Type:      "mcp",
		Publisher: "modelcontextprotocol",
		RepoURL:   marketplace.BuiltinMCPRegistryURL,
		IsBuiltin: 1,
		TrustTier: 2,
		Enabled:   1,
		SortOrder: 15,
	}); err != nil {
		t.Fatal(err)
	}

	// 初始先给两个市场各填入一条缓存
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, "polarisagi/polaris-official", []types.ExtCatalogRow{
		{ID: "polarisagi/polaris-official/pkg1", MarketplaceID: "polarisagi/polaris-official", Type: "plugin", Name: "pkg1", Payload: "{}"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, marketplace.BuiltinMCPRegistryID, []types.ExtCatalogRow{
		{ID: marketplace.BuiltinMCPRegistryID + "/io.example/reg1", MarketplaceID: marketplace.BuiltinMCPRegistryID, Type: "mcp", Name: "io.example/reg1", Payload: "{}"},
	}); err != nil {
		t.Fatal(err)
	}

	mockSyncer := &mockCatalogSyncer{}
	h := &PluginHandler{
		DB:          db,
		ExtRepo:     extRepo,
		CatalogSync: mockSyncer,
	}

	// 同步本地目录（scope=curated 或 ""）：跳过内置 MCP Registry，但不得误删其既有缓存
	syncedCount, err := h.SyncMarketplaces(ctx, true, "curated")
	if err != nil {
		t.Fatalf("SyncMarketplaces failed: %v", err)
	}
	if syncedCount != 1 {
		t.Fatalf("expected 1 synced entry, got %d", syncedCount)
	}

	// 关键验证：内置 MCP Registry 的既有缓存行不能被 DeleteOrphanCatalogEntries 误删除！
	rows, err := db.QueryContext(ctx, "SELECT id FROM extension_catalog WHERE marketplace_id = ?", marketplace.BuiltinMCPRegistryID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	foundRegistry := false
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id == marketplace.BuiltinMCPRegistryID+"/io.example/reg1" {
			foundRegistry = true
		}
	}
	if !foundRegistry {
		t.Fatal("builtin MCP Registry catalog entries were incorrectly wiped by scoped sync!")
	}
}
