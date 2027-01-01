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
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/gateway/authcontext"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

type allowAllEnrichInstaller struct {
	ExtensionInstaller
}

func (a *allowAllEnrichInstaller) AuthorizeAction(_ context.Context, _, _ string, _ any) error {
	return nil
}

type fakeEnrichProvider struct{}

func (f *fakeEnrichProvider) ID() string      { return "fake" }
func (f *fakeEnrichProvider) ModelID() string { return "fake-model" }
func (f *fakeEnrichProvider) Capabilities() types.ProviderCapabilities {
	return types.ProviderCapabilities{}
}
func (f *fakeEnrichProvider) Tokenizer() protocol.TokenizerAdapter { return nil }
func (f *fakeEnrichProvider) StreamInfer(_ context.Context, _ []types.Message, _ ...types.InferOption) (<-chan types.StreamEvent, error) {
	ch := make(chan types.StreamEvent)
	close(ch)
	return ch, nil
}
func (f *fakeEnrichProvider) Infer(_ context.Context, _ []types.Message, _ ...types.InferOption) (*types.ProviderResponse, error) {
	return &types.ProviderResponse{
		Content: `{"name_zh":"自定义工具","summary_zh":"执行本地数据库只读查询。","topic":["databases"],"department":["data"],"industry":[],"life":[],"rationale":"SQL 查询","confidence":"high","doc_zh":"# 自定义工具\n\n支持只读 SQL 查询。"}`,
	}, nil
}

func setupEnrichmentTestHandler(t *testing.T) (*PluginHandler, *sql.DB, string) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })

	for _, f := range []string{"019_extension_catalog.sql", "020_extension_instances.sql"} {
		ddl, err := schema.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE plugin_marketplaces (
		id TEXT PRIMARY KEY, name TEXT, type TEXT, publisher TEXT, repo_url TEXT,
		description TEXT, is_builtin INTEGER, trust_tier INTEGER, enabled INTEGER, sort_order INTEGER, created_at TEXT
	)`); err != nil {
		t.Fatal(err)
	}

	extRepo := repo.NewSQLiteExtensionRepository(db)
	root := t.TempDir()
	instDir := filepath.Join(root, "extensions", "installed", "user", "my-db-mcp")
	if err := os.MkdirAll(instDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instDir, "README.md"), []byte("# My DB MCP\n\nRuns SQL queries on PostgreSQL."), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID: "polarisagi/polaris-official", Name: "Polaris Official", Type: "plugin", IsBuiltin: 1, Enabled: 1, TrustTier: 3,
	}); err != nil {
		t.Fatal(err)
	}
	if err := extRepo.CreateMarketplace(ctx, protocol.Marketplace{
		ID: "custom-team-mp", Name: "Team MP", Type: "plugin", RepoURL: "https://github.com/acme/team-mp", IsBuiltin: 0, Enabled: 1, TrustTier: 2,
	}); err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(protocol.RegistryEntry{ID: "custom-team-mp/pg-tool", Type: "plugin", Name: "pg-tool", Description: "SQL queries on PostgreSQL", Tags: []string{"sql"}})
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, "custom-team-mp", []types.ExtCatalogRow{
		{ID: "custom-team-mp/pg-tool", MarketplaceID: "custom-team-mp", Type: "plugin", Name: "pg-tool", Description: "SQL queries on PostgreSQL", Payload: string(payload)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := extRepo.UpsertInstance(ctx, types.ExtInstanceRow{
		ID: "ext_mydb", CatalogID: "user/my-db-mcp", ExtType: "mcp", Origin: "user",
		Name: "my-db-mcp", Status: "installed", Config: `{"description":"Local SQL helper"}`, InstallPath: instDir,
	}); err != nil {
		t.Fatal(err)
	}

	locator := marketplace.NewDocLocator(extRepo, network.NewSafeHTTPClient(nil), root, "", "")
	svc := marketplace.NewCustomEnrichmentService(extRepo, locator, &fakeEnrichProvider{})
	svc.Start(ctx)
	t.Cleanup(svc.Stop)

	h := &PluginHandler{
		DB:               db,
		ExtRepo:          extRepo,
		InstallMgr:       &allowAllEnrichInstaller{},
		DocLocator:       locator,
		CustomEnrichment: svc,
	}
	return h, db, root
}

func withTestUser(req *http.Request, userID string) *http.Request {
	return req.WithContext(authcontext.WithAuthContext(req.Context(), &authcontext.AuthContext{UserID: userID, Authenticated: true}))
}

func TestEnrichmentHandlers_ManualClassificationClearUndoAndFailClosed(t *testing.T) {
	h, _, _ := setupEnrichmentTestHandler(t)

	// 1. 零模型本地规则接口
	w := httptest.NewRecorder()
	h.HandleSuggestLocalClassificationRules(w, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/enrichment/rules?catalog_id=custom-team-mp/pg-tool", nil), "alice"))
	if w.Code != http.StatusOK {
		t.Fatalf("rules want 200, got %d: %s", w.Code, w.Body.String())
	}
	var sug marketplace.LocalRuleSuggestion
	if err := json.Unmarshal(w.Body.Bytes(), &sug); err != nil || len(sug.Topics) == 0 || sug.Topics[0] != "databases" {
		t.Fatalf("unexpected local rule suggestion: %+v err=%v", sug, err)
	}

	// 2. 手动分类写入并在目录列表生效；主动清空（cleared=true）同样优先覆盖
	saveBody := `{"catalog_id":"custom-team-mp/pg-tool","topics":["code"],"summary_zh":"我的自定义数据库工具"}`
	wSave := httptest.NewRecorder()
	h.HandleSaveManualClassification(wSave, withTestUser(httptest.NewRequest(http.MethodPut, "/v1/plugins/classification", bytes.NewBufferString(saveBody)), "alice"))
	if wSave.Code != http.StatusOK {
		t.Fatalf("save classification want 200, got %d: %s", wSave.Code, wSave.Body.String())
	}

	wList := httptest.NewRecorder()
	h.HandleListPluginCatalog(wList, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog", nil), "alice"))
	var listResp struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range listResp.Catalog {
		if e.ID == "custom-team-mp/pg-tool" {
			found = true
			if len(e.Topics) != 1 || e.Topics[0] != "code" || e.SummaryZh != "我的自定义数据库工具" {
				t.Fatalf("manual classification did not apply to catalog: %+v", e)
			}
		}
	}
	if !found {
		t.Fatal("custom-team-mp/pg-tool missing from catalog")
	}

	// 主动清空分类
	wClear := httptest.NewRecorder()
	h.HandleSaveManualClassification(wClear, withTestUser(httptest.NewRequest(http.MethodPut, "/v1/plugins/classification", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool","cleared":true}`)), "alice"))
	if wClear.Code != http.StatusOK {
		t.Fatalf("clear want 200, got %d", wClear.Code)
	}
	wList2 := httptest.NewRecorder()
	h.HandleListPluginCatalog(wList2, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog", nil), "alice"))
	var listResp2 struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	if err := json.Unmarshal(wList2.Body.Bytes(), &listResp2); err != nil {
		t.Fatal(err)
	}
	for _, e := range listResp2.Catalog {
		if e.ID == "custom-team-mp/pg-tool" && (len(e.Topics) != 0 || !e.PurposesCleared) {
			t.Fatalf("cleared classification must leave topics empty and carry purposes_cleared, got %v cleared=%v", e.Topics, e.PurposesCleared)
		}
		if e.ID == "custom-team-mp/pg-tool" && len(e.Tags) == 0 {
			t.Fatalf("tags must be kept for search after clearing: %+v", e)
		}
	}

	// 撤销恢复上一次手动分类
	wUndo := httptest.NewRecorder()
	h.HandleUndoClassification(wUndo, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/classification/undo", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool"}`)), "alice"))
	if wUndo.Code != http.StatusOK {
		t.Fatalf("undo want 200, got %d: %s", wUndo.Code, wUndo.Body.String())
	}

	// 3. 安全门 nil 时 fail-closed 返回 503（R1.14）
	hNoAuth := *h
	hNoAuth.InstallMgr = nil
	w503 := httptest.NewRecorder()
	hNoAuth.HandleCreateEnrichmentDraft(w503, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool"}`)), "alice"))
	if w503.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil InstallMgr must fail-closed 503, got %d", w503.Code)
	}
}

func TestEnrichmentHandlers_DraftInjectionBuiltinAndAdoptFlow(t *testing.T) {
	h, _, _ := setupEnrichmentTestHandler(t)

	// 1. 拒绝客户端注入 markdown / api_key / path
	wBad := httptest.NewRecorder()
	h.HandleCreateEnrichmentDraft(wBad, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool","markdown":"injected"}`)), "alice"))
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("injected markdown must return 400, got %d", wBad.Code)
	}

	// 2. 内置来源 403
	wBuiltin := httptest.NewRecorder()
	h.HandleCreateEnrichmentDraft(wBuiltin, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts", bytes.NewBufferString(`{"catalog_id":"polarisagi/polaris-official/browser-use","consent_outbound":true}`)), "alice"))
	if wBuiltin.Code != http.StatusForbidden {
		t.Fatalf("builtin enrichment must return 403, got %d: %s", wBuiltin.Code, wBuiltin.Body.String())
	}

	// 3. 私有来源未授权 403
	wPriv := httptest.NewRecorder()
	h.HandleCreateEnrichmentDraft(wPriv, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts", bytes.NewBufferString(`{"catalog_id":"user/my-db-mcp"}`)), "alice"))
	if wPriv.Code != http.StatusForbidden {
		t.Fatalf("unapproved private enrichment must return 403, got %d: %s", wPriv.Code, wPriv.Body.String())
	}

	// 4a. GitHub HTTPS 前缀不能证明公开：自定义市场同样需要授权，未授权零调用 403
	wGH := httptest.NewRecorder()
	h.HandleCreateEnrichmentDraft(wGH, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool"}`)), "alice"))
	if wGH.Code != http.StatusForbidden {
		t.Fatalf("github-hosted custom source without consent must be 403, got %d: %s", wGH.Code, wGH.Body.String())
	}

	// 4. 带单次同意发起草稿 → 轮询就绪 → 采用生效
	wCreate := httptest.NewRecorder()
	h.HandleCreateEnrichmentDraft(wCreate, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool","consent_outbound":true}`)), "alice"))
	if wCreate.Code != http.StatusAccepted {
		t.Fatalf("create draft want 202, got %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var created marketplace.EnrichmentDraftView
	if err := json.Unmarshal(wCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		wPoll := httptest.NewRecorder()
		h.HandleGetEnrichmentDraft(wPoll, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/enrichment/drafts?draft_id="+created.DraftID, nil), "alice"))
		var cur marketplace.EnrichmentDraftView
		_ = json.Unmarshal(wPoll.Body.Bytes(), &cur)
		if cur.Status == "ready" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 主体隔离：bob 不可查看 alice 草稿
	wBob := httptest.NewRecorder()
	h.HandleGetEnrichmentDraft(wBob, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/enrichment/drafts?draft_id="+created.DraftID, nil), "bob"))
	if wBob.Code != http.StatusNotFound {
		t.Fatalf("bob must get 404 for alice draft, got %d", wBob.Code)
	}

	// 采用前未确认草稿不得影响目录正式分类
	wPre := httptest.NewRecorder()
	h.HandleListPluginCatalog(wPre, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog", nil), "alice"))
	var listPre struct {
		Catalog []protocol.RegistryEntry `json:"catalog"`
	}
	_ = json.Unmarshal(wPre.Body.Bytes(), &listPre)
	for _, e := range listPre.Catalog {
		if e.ID == "custom-team-mp/pg-tool" && len(e.Topics) != 0 {
			t.Fatalf("unconfirmed draft must not alter catalog classification: %+v", e)
		}
	}

	// 采用草稿
	reqAdopt := withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/enrichment/drafts/"+created.DraftID+"/adopt", bytes.NewBufferString(`{"doc_zh":"# 我的SQL工具\n\n确认后的中文正文。"}`)), "alice")
	reqAdopt.SetPathValue("draftID", created.DraftID)
	wAdopt := httptest.NewRecorder()
	h.HandleAdoptEnrichmentDraft(wAdopt, reqAdopt)
	if wAdopt.Code != http.StatusOK {
		t.Fatalf("adopt want 200, got %d: %s", wAdopt.Code, wAdopt.Body.String())
	}

	// 采用后的私有中文正文在详情接口对 alice 生效，bob 不可见，撤销后回退。
	wDocAlice := httptest.NewRecorder()
	h.HandleGetPluginDocumentation(wDocAlice, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/documentation?catalog_id=custom-team-mp/pg-tool&locale=zh-CN", nil), "alice"))
	if wDocAlice.Code != http.StatusOK {
		t.Fatalf("alice doc want 200, got %d: %s", wDocAlice.Code, wDocAlice.Body.String())
	}
	var docAlice marketplace.DocumentationResponse
	if err := json.Unmarshal(wDocAlice.Body.Bytes(), &docAlice); err != nil || docAlice.Translation == nil || docAlice.Translation.Origin != "user_adopted" ||
		!strings.Contains(docAlice.Markdown, "参考说明") || !strings.Contains(docAlice.Markdown, "确认后的中文正文。") {
		t.Fatalf("alice must see adopted private reference doc, got %+v err=%v", docAlice, err)
	}

	wDocBob := httptest.NewRecorder()
	h.HandleGetPluginDocumentation(wDocBob, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/documentation?catalog_id=custom-team-mp/pg-tool&locale=zh-CN", nil), "bob"))
	var docBob marketplace.DocumentationResponse
	_ = json.Unmarshal(wDocBob.Body.Bytes(), &docBob)
	if docBob.Translation != nil && docBob.Translation.Origin == "user_adopted" {
		t.Fatalf("bob must not see alice private doc: %+v", docBob)
	}

	// 撤销后分类和正文一起回退。
	wUndo := httptest.NewRecorder()
	h.HandleUndoClassification(wUndo, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/classification/undo", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/pg-tool"}`)), "alice"))
	if wUndo.Code != http.StatusOK {
		t.Fatalf("undo after adopt want 200, got %d: %s", wUndo.Code, wUndo.Body.String())
	}
	wDocAfter := httptest.NewRecorder()
	h.HandleGetPluginDocumentation(wDocAfter, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/documentation?catalog_id=custom-team-mp/pg-tool&locale=zh-CN", nil), "alice"))
	var docAfter marketplace.DocumentationResponse
	_ = json.Unmarshal(wDocAfter.Body.Bytes(), &docAfter)
	if docAfter.Translation != nil && docAfter.Translation.Origin == "user_adopted" {
		t.Fatalf("adopted doc must fall back after undo: %+v", docAfter)
	}
}

// 问题 6 + 问题 4（换源不污染）：固定样本 tags=['git'] 清空、保留搜索标签、跨用户隔离、重启保持、撤销恢复及换源隔离。
func TestEnrichmentHandlers_ClearGitTagIsolationAndSourceChangeNoPollution(t *testing.T) {
	h, db, root := setupEnrichmentTestHandler(t)
	ctx := context.Background()

	payload, _ := json.Marshal(protocol.RegistryEntry{ID: "custom-team-mp/git-tool", Type: "plugin", Name: "git-tool", Description: "Git workflow helper", Tags: []string{"git"}})
	if _, err := h.ExtRepo.ReplaceMarketplaceCatalog(ctx, "custom-team-mp", []types.ExtCatalogRow{
		{ID: "custom-team-mp/git-tool", MarketplaceID: "custom-team-mp", Type: "plugin", Name: "git-tool", Description: "Git workflow helper", Payload: string(payload)},
	}); err != nil {
		t.Fatal(err)
	}

	// alice 主动清空分类
	wClear := httptest.NewRecorder()
	h.HandleSaveManualClassification(wClear, withTestUser(httptest.NewRequest(http.MethodPut, "/v1/plugins/classification", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/git-tool","cleared":true}`)), "alice"))
	if wClear.Code != http.StatusOK {
		t.Fatalf("clear want 200, got %d: %s", wClear.Code, wClear.Body.String())
	}

	findEntry := func(handler *PluginHandler, user string) protocol.RegistryEntry {
		t.Helper()
		w := httptest.NewRecorder()
		handler.HandleListPluginCatalog(w, withTestUser(httptest.NewRequest(http.MethodGet, "/v1/plugins/catalog", nil), user))
		var resp struct {
			Catalog []protocol.RegistryEntry `json:"catalog"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		for _, e := range resp.Catalog {
			if e.ID == "custom-team-mp/git-tool" {
				return e
			}
		}
		t.Fatal("git-tool missing")
		return protocol.RegistryEntry{}
	}

	// alice 看到 purposes_cleared=true 且 tags=['git'] 保留；bob 不受影响
	eAlice := findEntry(h, "alice")
	if !eAlice.PurposesCleared || len(eAlice.Topics) != 0 || len(eAlice.Tags) != 1 || eAlice.Tags[0] != "git" {
		t.Fatalf("alice cleared entry mismatch: %+v", eAlice)
	}
	eBob := findEntry(h, "bob")
	if eBob.PurposesCleared {
		t.Fatalf("bob must not be affected by alice clear: %+v", eBob)
	}

	// 重启（新建 handler 实例复用同一 DB）仍保持清空
	extRepo2 := repo.NewSQLiteExtensionRepository(db)
	hRestart := &PluginHandler{
		DB:               db,
		ExtRepo:          extRepo2,
		InstallMgr:       &allowAllEnrichInstaller{},
		DocLocator:       marketplace.NewDocLocator(extRepo2, network.NewSafeHTTPClient(nil), root, "", ""),
		CustomEnrichment: marketplace.NewCustomEnrichmentService(extRepo2, marketplace.NewDocLocator(extRepo2, network.NewSafeHTTPClient(nil), root, "", ""), &fakeEnrichProvider{}),
	}
	if eAfter := findEntry(hRestart, "alice"); !eAfter.PurposesCleared || len(eAfter.Topics) != 0 {
		t.Fatalf("clear state must survive restart: %+v", eAfter)
	}

	// 撤销后恢复为未设置（purposes_cleared=false）
	wUndo := httptest.NewRecorder()
	hRestart.HandleUndoClassification(wUndo, withTestUser(httptest.NewRequest(http.MethodPost, "/v1/plugins/classification/undo", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/git-tool"}`)), "alice"))
	if wUndo.Code != http.StatusOK {
		t.Fatalf("undo want 200, got %d: %s", wUndo.Code, wUndo.Body.String())
	}
	if eUndone := findEntry(hRestart, "alice"); eUndone.PurposesCleared {
		t.Fatalf("undo must clear purposes_cleared flag: %+v", eUndone)
	}

	// 同名换源：给 custom-team-mp/git-tool 写手动覆盖后，把 custom-team-mp 的 repo_url 换掉，旧覆盖不得污染新来源
	wManual := httptest.NewRecorder()
	hRestart.HandleSaveManualClassification(wManual, withTestUser(httptest.NewRequest(http.MethodPut, "/v1/plugins/classification", bytes.NewBufferString(`{"catalog_id":"custom-team-mp/git-tool","topics":["databases"],"name_zh":"旧来源名称"}`)), "alice"))
	if wManual.Code != http.StatusOK {
		t.Fatalf("manual save want 200, got %d", wManual.Code)
	}
	if eOld := findEntry(hRestart, "alice"); eOld.NameZh != "旧来源名称" || len(eOld.Topics) != 1 || eOld.Topics[0] != "databases" {
		t.Fatalf("manual override should apply to original source: %+v", eOld)
	}
	if _, err := db.Exec(`UPDATE plugin_marketplaces SET repo_url='https://github.com/other/team-mp' WHERE id='custom-team-mp'`); err != nil {
		t.Fatal(err)
	}
	if eNewSrc := findEntry(hRestart, "alice"); eNewSrc.NameZh != "" || len(eNewSrc.Topics) != 0 {
		t.Fatalf("old source classification must not pollute new source: %+v", eNewSrc)
	}
}
