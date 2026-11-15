package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

type mockExpertLister struct {
	experts []lifecycle.ExpertDefinition
	diags   []pluginspec.Diagnostic
}

func (m *mockExpertLister) ListAgentDefinitions(ctx context.Context) ([]lifecycle.AgentDefinition, []pluginspec.Diagnostic, error) {
	return nil, nil, nil
}

func (m *mockExpertLister) ListExperts(ctx context.Context) ([]lifecycle.ExpertDefinition, []pluginspec.Diagnostic, error) {
	return m.experts, m.diags, nil
}

func TestHandleListExpertsCatalog_CleanAndAvailability(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	for _, f := range []string{"018_plugin_marketplaces.sql", "019_extension_catalog.sql", "020_extension_instances.sql", "021_plugins.sql"} {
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

	// 插入官方市场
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

	// 准备包 1: 研究专家包 (声明 1 个 agent 专家)
	pkg1 := protocol.RegistryEntry{
		ID:            "polarisagi/polaris-official/polaris-agency-research",
		MarketplaceID: "polarisagi/polaris-official",
		Type:          "plugin",
		Name:          "polaris-agency-research",
		DisplayName:   "Agency Agents · Research",
		BrowseKinds:   []string{"expert"},
		ExpertPreviews: []protocol.ExpertPreview{
			{
				ID:          "research-synthesist",
				Type:        "agent",
				EntryAgent:  "researcher",
				DisplayName: map[string]string{"zh": "研究综合专家", "en": "Research Synthesist"},
				Description: map[string]string{"zh": "文献综述与证据综合", "en": "Literature review"},
			},
		},
	}
	payload1, _ := json.Marshal(pkg1)

	// 准备包 2: 团队包 (声明 1 个 team 专家)
	pkg2 := protocol.RegistryEntry{
		ID:            "polarisagi/polaris-official/polaris-research-team",
		MarketplaceID: "polarisagi/polaris-official",
		Type:          "plugin",
		Name:          "polaris-research-team",
		DisplayName:   "Research Team",
		BrowseKinds:   []string{"team"},
		ExpertPreviews: []protocol.ExpertPreview{
			{
				ID:          "research-team",
				Type:        "team",
				EntryAgent:  "lead",
				DisplayName: map[string]string{"zh": "研究团队", "en": "Research Team"},
				Description: map[string]string{"zh": "协作研究团队", "en": "Collaborative research"},
				Members:     []string{"lead", "analyst"},
			},
		},
	}
	payload2, _ := json.Marshal(pkg2)

	// 插入目录条目
	if _, err := extRepo.ReplaceMarketplaceCatalog(ctx, "polarisagi/polaris-official", []types.ExtCatalogRow{
		{ID: pkg1.ID, MarketplaceID: pkg1.MarketplaceID, Type: pkg1.Type, Name: pkg1.Name, Payload: string(payload1)},
		{ID: pkg2.ID, MarketplaceID: pkg2.MarketplaceID, Type: pkg2.Type, Name: pkg2.Name, Payload: string(payload2)},
	}); err != nil {
		t.Fatal(err)
	}

	// 插入覆盖层元数据及四维分类
	if err := extRepo.ReplaceCatalogOverlay(ctx, []types.ExtCatalogOverlayRow{
		{
			CatalogID:   pkg1.ID,
			SrcHash:     "hash1",
			NameZh:      "研究专家包",
			Topics:      `["knowledge-research"]`,
			Departments: `["research-development"]`,
			Industries:  `["education"]`,
			Life:        `[]`,
		},
	}, map[string]string{
		"taxonomy": `{"version":1,"values":{"topic":{"knowledge-research":{"zh":"知识研究","en":"Research"}}}}`,
	}); err != nil {
		t.Fatal(err)
	}

	// ── 1. 干净库场景（无已安装插件）──
	lister := &mockExpertLister{}
	h := &PluginHandler{
		DB:        db,
		ExtRepo:   extRepo,
		AgentDefs: lister,
	}

	req := httptest.NewRequest("GET", "/v1/experts/catalog", nil)
	w := httptest.NewRecorder()
	h.HandleListExpertsCatalog(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp struct {
		Experts  []protocol.ExpertCatalogEntry `json:"experts"`
		Total    int                           `json:"total"`
		Taxonomy json.RawMessage               `json:"taxonomy"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	if resp.Total != 2 || len(resp.Experts) != 2 {
		t.Fatalf("expected 2 experts in clean catalog discovery, got %d", resp.Total)
	}

	// 验证干净库下可用性均为 available_to_install，且继承了分类
	var researchExpert *protocol.ExpertCatalogEntry
	for i := range resp.Experts {
		e := &resp.Experts[i]
		if e.ExpertID == "research-synthesist" {
			researchExpert = e
		}
		if e.Installed {
			t.Fatalf("expected clean catalog expert to be uninstalled, got %+v", e)
		}
		if e.Availability != "available_to_install" {
			t.Fatalf("expected available_to_install in clean catalog, got %s", e.Availability)
		}
	}

	if researchExpert == nil {
		t.Fatal("research-synthesist expert not found in response")
	}
	if len(researchExpert.Topics) == 0 || researchExpert.Topics[0] != "knowledge-research" {
		t.Fatalf("topics not inherited from package overlay: %+v", researchExpert.Topics)
	}
	if researchExpert.PackageTitleZh != "研究专家包" {
		t.Fatalf("package title zh not inherited: %s", researchExpert.PackageTitleZh)
	}

	// ── 2. 测试 type 过滤 ──
	reqAgentOnly := httptest.NewRequest("GET", "/v1/experts/catalog?type=agent", nil)
	wAgentOnly := httptest.NewRecorder()
	h.HandleListExpertsCatalog(wAgentOnly, reqAgentOnly)
	var respAgent struct {
		Experts []protocol.ExpertCatalogEntry `json:"experts"`
		Total   int                           `json:"total"`
	}
	json.Unmarshal(wAgentOnly.Body.Bytes(), &respAgent)
	if respAgent.Total != 1 || respAgent.Experts[0].Type != "agent" {
		t.Fatalf("expected 1 agent expert, got %+v", respAgent)
	}

	// ── 3. 测试安装但停用状态（installed_disabled）──
	if err := extRepo.UpsertPlugin(ctx, types.PluginRow{
		ID:        "pl_pkg1",
		Name:      pkg1.Name,
		CatalogID: pkg1.ID,
		Enabled:   false,
	}); err != nil {
		t.Fatal(err)
	}

	wDisabled := httptest.NewRecorder()
	h.HandleListExpertsCatalog(wDisabled, httptest.NewRequest("GET", "/v1/experts/catalog?type=agent", nil))
	var respDisabled struct {
		Experts []protocol.ExpertCatalogEntry `json:"experts"`
	}
	json.Unmarshal(wDisabled.Body.Bytes(), &respDisabled)
	if len(respDisabled.Experts) != 1 || respDisabled.Experts[0].Availability != "installed_disabled" || !respDisabled.Experts[0].Installed {
		t.Fatalf("expected installed_disabled, got %+v", respDisabled.Experts[0])
	}

	// ── 4. 测试安装启用且入口合法（ready）──
	if err := extRepo.UpdatePluginStatus(ctx, "pl_pkg1", 1, "", ""); err != nil {
		t.Fatal(err)
	}
	// 在 mock lister 中登记可运行角色
	lister.experts = []lifecycle.ExpertDefinition{
		{
			PluginID:   "pl_pkg1",
			PluginName: pkg1.Name,
			Expert:     pluginspec.Expert{ID: "research-synthesist", EntryAgent: "researcher"},
			Agent:      lifecycle.AgentDefinition{Name: pkg1.Name + ":researcher"},
		},
	}

	wReady := httptest.NewRecorder()
	h.HandleListExpertsCatalog(wReady, httptest.NewRequest("GET", "/v1/experts/catalog?type=agent", nil))
	var respReady struct {
		Experts []protocol.ExpertCatalogEntry `json:"experts"`
	}
	json.Unmarshal(wReady.Body.Bytes(), &respReady)
	if len(respReady.Experts) != 1 || respReady.Experts[0].Availability != "ready" || respReady.Experts[0].InstalledPluginID != "pl_pkg1" {
		t.Fatalf("expected ready with installed plugin id, got %+v", respReady.Experts[0])
	}

	// ── 5. 测试安装启用但入口不可用（invalid）──
	lister.experts = nil // 清空可运行列表，模拟入口损坏/找不到
	wInvalid := httptest.NewRecorder()
	h.HandleListExpertsCatalog(wInvalid, httptest.NewRequest("GET", "/v1/experts/catalog?type=agent", nil))
	var respInvalid struct {
		Experts []protocol.ExpertCatalogEntry `json:"experts"`
	}
	json.Unmarshal(wInvalid.Body.Bytes(), &respInvalid)
	if len(respInvalid.Experts) != 1 || respInvalid.Experts[0].Availability != "invalid" {
		t.Fatalf("expected invalid when entry agent not runnable, got %+v", respInvalid.Experts[0])
	}
}
