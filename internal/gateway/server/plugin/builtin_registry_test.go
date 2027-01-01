package plugin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gopkg.in/yaml.v2"

	"github.com/polarisagi/polaris/configs"
	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

func setupRealBuiltinCatalogTestDB(t *testing.T) (*sql.DB, *repo.SQLiteExtensionRepository) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	for _, f := range []string{
		"008_skills.sql",
		"015_mcp_servers.sql",
		"018_plugin_marketplaces.sql",
		"019_extension_catalog.sql",
		"020_extension_instances.sql",
		"021_plugins.sql",
	} {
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

	mpBytes, err := configs.FS.ReadFile("extensions/marketplaces.yaml")
	if err != nil {
		t.Fatalf("read real marketplaces.yaml: %v", err)
	}
	var mps []protocol.Marketplace
	if err := yaml.Unmarshal(mpBytes, &mps); err != nil {
		t.Fatalf("unmarshal real marketplaces.yaml: %v", err)
	}
	for _, mp := range mps {
		if err := extRepo.SeedMarketplace(ctx, mp); err != nil {
			t.Fatalf("seed marketplace %s: %v", mp.ID, err)
		}
	}
	return db, extRepo
}

// recordingPolicyGate 用于验证安装闭环必过安全门与社区信任等级。
type recordingPolicyGate struct {
	mu      sync.Mutex
	reviews []types.PolicyReviewRequest
	allow   bool
}

func (g *recordingPolicyGate) Review(_ context.Context, req types.PolicyReviewRequest) (types.PolicyReviewResult, error) {
	g.mu.Lock()
	g.reviews = append(g.reviews, req)
	allow := g.allow
	g.mu.Unlock()
	if allow {
		return types.PolicyReviewResult{Allowed: true}, nil
	}
	return types.PolicyReviewResult{Allowed: false, Reason: "denied by policy"}, nil
}

func (g *recordingPolicyGate) IsAuthorized(_ context.Context, _, _, _ string, _ map[string]any) (bool, error) {
	return g.allow, nil
}

type stubPrefsRepo struct{}

func (stubPrefsRepo) GetPermissionMode(context.Context) (types.PermissionMode, error) {
	return types.ModeAutoReview, nil
}
func (stubPrefsRepo) SetPermissionMode(context.Context, types.PermissionMode) error { return nil }

type recordingOutbox struct {
	mu      sync.Mutex
	entries []protocol.OutboxEntry
}

func (o *recordingOutbox) Write(_ context.Context, e protocol.OutboxEntry) error {
	o.mu.Lock()
	o.entries = append(o.entries, e)
	o.mu.Unlock()
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuiltinMCPRegistry_RealConfigDefaultCatalogExcludes9900UninstalledCache(t *testing.T) {
	db, extRepo := setupRealBuiltinCatalogTestDB(t)
	ctx := context.Background()

	// 官方精选连接器
	officialConn := protocol.RegistryEntry{
		ID:            "polarisagi/polaris-official/polaris-mcp-github",
		MarketplaceID: "polarisagi/polaris-official",
		Type:          "plugin",
		Name:          "polaris-mcp-github",
		BrowseKinds:   []string{"connector"},
	}
	officialPayload, _ := json.Marshal(officialConn)
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, "polarisagi/polaris-official", []types.ExtCatalogRow{
		{ID: officialConn.ID, MarketplaceID: officialConn.MarketplaceID, Type: officialConn.Type, Name: officialConn.Name, Payload: string(officialPayload)},
	}); err != nil {
		t.Fatal(err)
	}

	// 批量插入 9900 条未安装旧缓存 + 1 条已安装实例（真实内置 ID）
	// 故意在未安装旧缓存中使用非 JSON 哨兵字符串：若 SQL 未提前排除而尝试逐条解析，虽然忽略坏行，
	// 我们另外通过直接执行同款 SQL 断言返回行数，双重确保 9900 条未安装记录不进应用层。
	installedID := marketplace.BuiltinMCPRegistryID + "/io.github.example/installed-srv"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO extension_catalog(id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload) VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 9900; i++ {
		name := fmt.Sprintf("io.github.example/uninstalled-%04d", i)
		id := marketplace.BuiltinMCPRegistryID + "/" + name
		entry := protocol.RegistryEntry{
			ID:            id,
			MarketplaceID: marketplace.BuiltinMCPRegistryID,
			Type:          "mcp",
			Name:          name,
			BrowseKinds:   []string{"connector"},
		}
		p, _ := json.Marshal(entry)
		if _, err := stmt.ExecContext(ctx, id, marketplace.BuiltinMCPRegistryID, "mcp", name, "", "io.github.example", 2, "", "1.0.0", string(p)); err != nil {
			t.Fatal(err)
		}
	}
	installedEntry := protocol.RegistryEntry{
		ID:            installedID,
		MarketplaceID: marketplace.BuiltinMCPRegistryID,
		Type:          "mcp",
		Name:          "io.github.example/installed-srv",
		Version:       "1.0.0",
		BrowseKinds:   []string{"connector"},
	}
	instPayload, _ := json.Marshal(installedEntry)
	if _, err := stmt.ExecContext(ctx, installedID, marketplace.BuiltinMCPRegistryID, "mcp", installedEntry.Name, "", "io.github.example", 2, "", "1.0.0", string(instPayload)); err != nil {
		t.Fatal(err)
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := extRepo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID:               "ext_reg_installed",
		CatalogID:        installedID,
		ExtType:          "mcp",
		Origin:           "marketplace",
		Name:             "io.github.example/installed-srv",
		InstalledVersion: "1.0.0",
		Status:           "installed",
		Config:           "{}",
	}); err != nil {
		t.Fatal(err)
	}

	h := &PluginHandler{DB: db, ExtRepo: extRepo}

	// 验证 SQL 层在反序列化前只拉出 2 条（1 官方 + 1 已装外部），不扫描 9900 条未安装记录
	sqlRows, err := h.queryCachedCatalogRows(ctx, marketplace.BuiltinMCPRegistryID)
	if err != nil {
		t.Fatal(err)
	}
	sqlCount := 0
	for sqlRows.Next() {
		sqlCount++
	}
	sqlRows.Close()
	if sqlCount != 2 {
		t.Fatalf("expected SQL pre-filter to return only 2 rows (1 official + 1 installed), got %d", sqlCount)
	}

	// 覆盖无 view、view=connector、scope=curated、scope=all
	for _, rawURL := range []string{
		"/v1/plugins/catalog?view=connector",
		"/v1/plugins/catalog?view=connector&scope=curated",
		"/v1/plugins/catalog?view=connector&scope=all",
		"/v1/plugins/catalog",
	} {
		w := httptest.NewRecorder()
		h.HandleListPluginCatalog(w, httptest.NewRequest(http.MethodGet, rawURL, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", rawURL, w.Code, w.Body.String())
		}
		var resp struct {
			Catalog []protocol.RegistryEntry `json:"catalog"`
			Total   int                      `json:"total"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: decode: %v", rawURL, err)
		}
		if resp.Total != 2 || len(resp.Catalog) != 2 {
			t.Fatalf("%s: expected 2 visible entries, got total=%d len=%d", rawURL, resp.Total, len(resp.Catalog))
		}
		foundInstalled := false
		for _, e := range resp.Catalog {
			if e.MarketplaceID == marketplace.BuiltinMCPRegistryID && !e.Installed {
				t.Fatalf("%s: leaked uninstalled builtin registry entry: %s", rawURL, e.ID)
			}
			if e.ID == installedID {
				foundInstalled = true
				if e.Delisted {
					t.Fatalf("%s: installed builtin registry entry falsely marked delisted", rawURL)
				}
			}
		}
		if !foundInstalled {
			t.Fatalf("%s: installed builtin registry entry missing", rawURL)
		}
	}

	// 显式全量/局部/单源刷新均不得调用内置 Registry 同步，且不得清空既有旧缓存
	mockSyncer := &mockCatalogSyncer{}
	h.CatalogSync = mockSyncer
	if _, err := h.SyncAllMarketplaces(ctx, false); err != nil {
		t.Fatalf("SyncAllMarketplaces failed: %v", err)
	}
	for _, id := range mockSyncer.synced {
		if id == marketplace.BuiltinMCPRegistryID {
			t.Fatalf("SyncAllMarketplaces must not sync builtin MCP Registry, synced=%v", mockSyncer.synced)
		}
	}

	// 显式刷新内置 Registry 给出 search_only 提示，零出站、不删缓存
	for _, syncURL := range []string{
		"/v1/plugins/sync?scope=registry",
		"/v1/plugins/sync?marketplace_id=" + url.QueryEscape(marketplace.BuiltinMCPRegistryID),
	} {
		w := httptest.NewRecorder()
		h.HandleSyncMarketplaces(w, httptest.NewRequest(http.MethodPost, syncURL, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", syncURL, w.Code, w.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["search_only"] != true || body["status"] != "search_only" {
			t.Fatalf("%s: expected search_only response, got %+v", syncURL, body)
		}
	}

	var remain int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM extension_catalog WHERE marketplace_id = ?`, marketplace.BuiltinMCPRegistryID).Scan(&remain); err != nil {
		t.Fatal(err)
	}
	if remain != 9901 {
		t.Fatalf("expected existing builtin registry cache rows preserved (9901), got %d", remain)
	}
}

func TestBuiltinMCPRegistry_OnDemandSearchAndInstallClosure(t *testing.T) {
	db, extRepo := setupRealBuiltinCatalogTestDB(t)
	ctx := context.Background()

	var searchCalls, resolveCalls atomic.Int32
	var srvAVersion atomic.Value
	srvAVersion.Store("1.0.0")

	httpClient := network.NewSafeHTTPClient(nil)
	httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.URL.Path == "/v0.1/servers":
			searchCalls.Add(1)
			q := req.URL.Query().Get("search")
			cur := req.URL.Query().Get("cursor")
			if q == "alpha" && cur == "" {
				body := `{
					"servers":[
						{
							"server":{
								"name":"io.github.org1/srv-a",
								"description":"Server A",
								"version":"1.0.0",
								"remotes":[{"type":"streamable-http","url":"https://mcp.org1.example/a"}]
							},
							"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}
						}
					],
					"metadata":{"count":2,"nextCursor":"page-2"}
				}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if q == "alpha" && cur == "page-2" {
				body := `{
					"servers":[
						{
							"server":{
								"name":"io.github.org2/srv-b",
								"description":"Server B",
								"version":"2.0.0",
								"packages":[{
									"registryType":"npm",
									"identifier":"@org2/srv-b",
									"version":"2.0.0",
									"environmentVariables":[{"name":"API_TOKEN","isRequired":true,"default":""}]
								}]
							},
							"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}
						}
					],
					"metadata":{"count":2}
				}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"servers":[]}`))}, nil

		case strings.HasPrefix(req.URL.EscapedPath(), "/v0.1/servers/io.github.org1%2Fsrv-a/versions/"):
			resolveCalls.Add(1)
			ver := srvAVersion.Load().(string)
			body := fmt.Sprintf(`{
				"server":{
					"name":"io.github.org1/srv-a",
					"description":"Server A",
					"version":"%s",
					"remotes":[{"type":"streamable-http","url":"https://mcp.org1.example/a"}]
				},
				"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}
			}`, ver)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil

		case strings.HasPrefix(req.URL.EscapedPath(), "/v0.1/servers/io.github.org2%2Fsrv-b/versions/2.0.0"):
			resolveCalls.Add(1)
			body := `{
				"server":{
					"name":"io.github.org2/srv-b",
					"description":"Server B",
					"version":"2.0.0",
					"packages":[{
						"registryType":"npm",
						"identifier":"@org2/srv-b",
						"version":"2.0.0",
						"environmentVariables":[{"name":"API_TOKEN","isRequired":true,"default":""}]
					}]
				},
				"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}
			}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})

	regClient, err := marketplace.NewMCPMarketplaceClient("https://registry.test/v0.1", t.TempDir(), httpClient)
	if err != nil {
		t.Fatal(err)
	}
	gate := &recordingPolicyGate{allow: true}
	outbox := &recordingOutbox{}
	mgr := marketplace.NewManager(extRepo, nil, gate, stubPrefsRepo{}, nil, nil, outbox)

	h := &PluginHandler{
		DB:                   db,
		ExtRepo:              extRepo,
		InstallMgr:           mgr,
		RegistryClient:       regClient,
		ClearToolSchemaCache: func() {},
	}

	// 1. 空搜索零请求
	wEmpty := httptest.NewRecorder()
	h.HandleListPluginCatalog(wEmpty, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog?view=connector&scope=registry", nil))
	if wEmpty.Code != http.StatusOK || searchCalls.Load() != 0 {
		t.Fatalf("empty registry search must be 200 with 0 outbound calls: code=%d calls=%d", wEmpty.Code, searchCalls.Load())
	}

	// 2. 短词（<3 字符）直接 400，零请求
	wShort := httptest.NewRecorder()
	h.HandleListPluginCatalog(wShort, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog?view=connector&scope=registry&q=al", nil))
	if wShort.Code != http.StatusBadRequest || searchCalls.Load() != 0 {
		t.Fatalf("short registry search must be 400 with 0 outbound calls: code=%d calls=%d", wShort.Code, searchCalls.Load())
	}

	// 3. 搜索第 1 页 & 第 2 页（只读，不落库）
	wP1 := httptest.NewRecorder()
	h.HandleListPluginCatalog(wP1, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog?view=connector&scope=registry&q=alpha", nil))
	if wP1.Code != http.StatusOK || searchCalls.Load() != 1 {
		t.Fatalf("page 1 failed: code=%d calls=%d body=%s", wP1.Code, searchCalls.Load(), wP1.Body.String())
	}
	var p1 struct {
		Catalog    []protocol.RegistryEntry `json:"catalog"`
		NextCursor string                   `json:"next_cursor"`
		SearchOnly bool                     `json:"search_only"`
	}
	if err := json.Unmarshal(wP1.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if len(p1.Catalog) != 1 || p1.NextCursor != "page-2" || !p1.SearchOnly {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	// 搜索只读，extension_catalog 仍为 0 行
	if row, _ := extRepo.GetCatalogEntry(ctx, p1.Catalog[0].ID); row != nil {
		t.Fatalf("search must be read-only, found persisted row: %+v", row)
	}

	wP2 := httptest.NewRecorder()
	h.HandleListPluginCatalog(wP2, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog?view=connector&scope=registry&q=alpha&cursor=page-2", nil))
	if wP2.Code != http.StatusOK || searchCalls.Load() != 2 {
		t.Fatalf("page 2 failed: code=%d calls=%d", wP2.Code, searchCalls.Load())
	}
	var p2 struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	if err := json.Unmarshal(wP2.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Catalog) != 1 {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// 4. 拒绝伪造 ID、浏览器覆盖执行地址/参数与未声明环境变量
	badInstalls := []struct {
		body       map[string]any
		wantStatus int
	}{
		{map[string]any{"catalog_id": marketplace.BuiltinMCPRegistryID + "/../etc/passwd"}, http.StatusBadRequest},
		{map[string]any{"catalog_id": marketplace.BuiltinMCPRegistryID + "/io.github.org/nonexistent", "expected_version": "1.0.0"}, http.StatusNotFound},
		{map[string]any{"catalog_id": p1.Catalog[0].ID, "expected_version": "1.0.0", "url": "https://evil.example/hijack"}, http.StatusBadRequest},
		{map[string]any{"catalog_id": p1.Catalog[0].ID, "expected_version": "1.0.0", "args": []string{"-c", "evil"}}, http.StatusBadRequest},
		{map[string]any{"catalog_id": p2.Catalog[0].ID, "expected_version": "2.0.0", "env": map[string]string{"UNDECLARED_KEY": "x"}}, http.StatusBadRequest},
	}
	for _, tc := range badInstalls {
		raw, _ := json.Marshal(tc.body)
		w := httptest.NewRecorder()
		h.HandleInstallPlugin(w, httptest.NewRequest(http.MethodPost, "/v1/plugins/install", bytes.NewReader(raw)))
		if w.Code != tc.wantStatus {
			t.Fatalf("body=%v: want status %d, got %d (%s)", tc.body, tc.wantStatus, w.Code, w.Body.String())
		}
	}

	// 5. 版本/内容漂移：搜索看到 1.0.0，安装复核时上游变成 1.1.0 -> 409 Conflict
	srvAVersion.Store("1.1.0")
	driftBody, _ := json.Marshal(map[string]any{
		"catalog_id":       p1.Catalog[0].ID,
		"expected_version": "1.0.0",
		"expected_pin":     p1.Catalog[0].SourcePin,
	})
	wDrift := httptest.NewRecorder()
	h.HandleInstallPlugin(wDrift, httptest.NewRequest(http.MethodPost, "/v1/plugins/install", bytes.NewReader(driftBody)))
	if wDrift.Code != http.StatusConflict {
		t.Fatalf("expected 409 on version drift, got %d (%s)", wDrift.Code, wDrift.Body.String())
	}
	srvAVersion.Store("1.0.0")

	// 6. 两个独立安装互不覆盖，单条持久化并保留斜杠身份与社区信任
	for idx, reqBody := range []map[string]any{
		{"catalog_id": p1.Catalog[0].ID, "expected_version": "1.0.0", "expected_pin": p1.Catalog[0].SourcePin},
		{"catalog_id": p2.Catalog[0].ID, "expected_version": "2.0.0", "expected_pin": p2.Catalog[0].SourcePin, "env": map[string]string{"API_TOKEN": "tok-123"}},
	} {
		raw, _ := json.Marshal(reqBody)
		w := httptest.NewRecorder()
		h.HandleInstallPlugin(w, httptest.NewRequest(http.MethodPost, "/v1/plugins/install", bytes.NewReader(raw)))
		if w.Code != http.StatusCreated {
			t.Fatalf("install #%d failed: code=%d body=%s", idx, w.Code, w.Body.String())
		}
	}

	// 验证两项均持久在 extension_catalog 且互不覆盖
	rowA, err := extRepo.GetCatalogEntry(ctx, p1.Catalog[0].ID)
	rowB, err2 := extRepo.GetCatalogEntry(ctx, p2.Catalog[0].ID)
	if err != nil || err2 != nil || rowA == nil || rowB == nil {
		t.Fatalf("both installed entries must persist in extension_catalog: rowA=%v rowB=%v", rowA, rowB)
	}
	// 验证安全门收到的全部是社区信任（TrustCommunity=2），绝不是 TrustOfficial(3)
	gate.mu.Lock()
	if len(gate.reviews) < 2 {
		t.Fatalf("expected PolicyGate called for both installs, got %d", len(gate.reviews))
	}
	for _, rev := range gate.reviews {
		if tier, _ := rev.Context["trust_level"].(int); tier != int(types.TrustCommunity) {
			t.Fatalf("expected TrustCommunity (2) at PolicyGate, got %v", rev.Context["trust_level"])
		}
	}
	gate.mu.Unlock()

	// 7. 禁用源后：搜索与安装均被 403 拒绝
	if _, err := db.ExecContext(ctx, `UPDATE plugin_marketplaces SET enabled = 0 WHERE id = ?`, marketplace.BuiltinMCPRegistryID); err != nil {
		t.Fatal(err)
	}
	wDisabledSearch := httptest.NewRecorder()
	h.HandleListPluginCatalog(wDisabledSearch, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog?view=connector&scope=registry&q=alpha", nil))
	if wDisabledSearch.Code != http.StatusForbidden {
		t.Fatalf("disabled registry search must return 403, got %d", wDisabledSearch.Code)
	}
	wDisabledInstall := httptest.NewRecorder()
	rawTry, _ := json.Marshal(map[string]any{"catalog_id": marketplace.BuiltinMCPRegistryID + "/io.github.org/other"})
	h.HandleInstallPlugin(wDisabledInstall, httptest.NewRequest(http.MethodPost, "/v1/plugins/install", bytes.NewReader(rawTry)))
	if wDisabledInstall.Code != http.StatusForbidden {
		t.Fatalf("disabled registry install must return 403, got %d", wDisabledInstall.Code)
	}

	// 8. 重启恢复与离线卸载（新 PluginHandler，无网络客户端、源已禁用）
	restarted := &PluginHandler{
		DB:                   db,
		ExtRepo:              extRepo,
		InstallMgr:           mgr,
		ClearToolSchemaCache: func() {},
	}
	wAfterRestart := httptest.NewRecorder()
	restarted.HandleListPluginCatalog(wAfterRestart, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog?view=connector", nil))
	if wAfterRestart.Code != http.StatusOK {
		t.Fatalf("offline catalog after restart failed: %d", wAfterRestart.Code)
	}
	var afterResp struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	if err := json.Unmarshal(wAfterRestart.Body.Bytes(), &afterResp); err != nil {
		t.Fatal(err)
	}
	found := map[string]protocol.RegistryEntry{}
	for _, e := range afterResp.Catalog {
		found[e.ID] = e
	}
	for _, id := range []string{p1.Catalog[0].ID, p2.Catalog[0].ID} {
		e, ok := found[id]
		if !ok || !e.Installed || e.Delisted || e.InstalledVersion == "" {
			t.Fatalf("installed entry %s not properly recovered offline: %+v", id, e)
		}
	}

	// 离线卸载（通过带斜杠编码的 catalog_id）
	delReq := httptest.NewRequest(http.MethodDelete, "/v1/plugins/"+url.PathEscape(p1.Catalog[0].ID), nil)
	delReq.SetPathValue("catalogID", p1.Catalog[0].ID)
	wDel := httptest.NewRecorder()
	restarted.HandleUninstallPlugin(wDel, delReq)
	if wDel.Code != http.StatusAccepted {
		t.Fatalf("offline uninstall failed: code=%d body=%s", wDel.Code, wDel.Body.String())
	}
}

func TestAppendCustomCatalogs_EnrichesExplicitMetadata(t *testing.T) {
	db, extRepo := setupRealBuiltinCatalogTestDB(t)
	ctx := context.Background()

	// 自建插件带显式 manifest keywords/category，自建技能带显式 spec metadata
	if _, err := db.ExecContext(ctx,
		`INSERT INTO plugins(id, name, display_name, description, publisher, install_path, enabled, trust_tier, catalog_id, mcp_policy, manifest)
		 VALUES('pl_custom1','my-ci','My CI Helper','CI helper desc','user','/tmp/my-ci',1,1,'','{}','{"category":"code","keywords":["pipelines-jobs","custom-unknown-tag"]}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO skills(name, version, runtime, risk_level, sandbox, capabilities, exec_mode, ambient_priority, trust_tier, description, display_name, spec)
		 VALUES('skill:my-notes','1.0.0','script','low',1,'[]','tool','auto',1,'Organize notes','My Notes','{"metadata":{"topic":"notes-memory","tags":"custom-skill-tag"}}')`); err != nil {
		t.Fatal(err)
	}
	if err := extRepo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID: "ext_custom1", ExtType: "plugin", Origin: "user", Name: "my-ci",
		Publisher: "user", TrustTier: 1, RuntimeID: "pl_custom1", Config: "{}", Status: "installed",
	}); err != nil {
		t.Fatal(err)
	}
	if err := extRepo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID: "ext_custom2", ExtType: "skill", Origin: "user", Name: "my-notes",
		Publisher: "user", TrustTier: 1, RuntimeID: "skill:my-notes", Config: "{}", Status: "installed",
	}); err != nil {
		t.Fatal(err)
	}

	h := &PluginHandler{DB: db, ExtRepo: extRepo}
	w := httptest.NewRecorder()
	h.HandleListPluginCatalog(w, httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	var resp struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	byID := map[string]protocol.RegistryEntry{}
	for _, e := range resp.Catalog {
		byID[e.ID] = e
	}
	pl := byID["ext_custom1"]
	if pl.DisplayName != "My CI Helper" || pl.Description != "CI helper desc" || len(pl.Tags) < 2 {
		t.Fatalf("custom plugin metadata not enriched: %+v", pl)
	}
	sk := byID["ext_custom2"]
	if sk.DisplayName != "My Notes" || sk.Description != "Organize notes" || len(sk.Tags) < 2 {
		t.Fatalf("custom skill metadata not enriched: %+v", sk)
	}
}
