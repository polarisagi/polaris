package repo

import (
	"context"
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/pkg/types"
)

func TestCatalogOverlayRepo(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	// :memory: 每条连接都是独立空库，必须单连接。
	db.SetMaxOpenConns(1)
	defer db.Close()
	ddl, err := schema.FS.ReadFile("019_extension_catalog.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	r := NewSQLiteExtensionRepository(db)
	ctx := context.Background()

	if v, err := r.GetCatalogOverlayMeta(ctx, "etag"); err != nil || v != "" {
		t.Fatalf("missing meta must be empty: %q %v", v, err)
	}
	first := []types.ExtCatalogOverlayRow{
		{CatalogID: "mp/a", SrcHash: "h1", NameZh: "甲", Topics: `["code"]`, Departments: `[]`, Industries: `[]`, Life: `[]`},
		{CatalogID: "mp/b", SrcHash: "h2", Topics: `[]`, Departments: `[]`, Industries: `[]`, Life: `[]`, Featured: 5},
	}
	if err := r.ReplaceCatalogOverlay(ctx, first, map[string]string{"etag": `"v1"`}); err != nil {
		t.Fatal(err)
	}
	second := []types.ExtCatalogOverlayRow{
		{CatalogID: "mp/c", SrcHash: "h3", SummaryZh: "中文摘要", SummaryEn: "English summary", Topics: `["databases"]`, Departments: `[]`, Industries: `[]`, Life: `[]`},
	}
	if err := r.ReplaceCatalogOverlay(ctx, second, map[string]string{"etag": `"v2"`, "taxonomy": "{}"}); err != nil {
		t.Fatal(err)
	}
	got, err := r.ListCatalogOverlay(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["mp/c"].Topics != `["databases"]` || got["mp/c"].SummaryEn != "English summary" || got["mp/c"].SummaryZh != "中文摘要" {
		t.Fatalf("replace must drop old rows and persist bilingual summaries, got %+v", got)
	}
	if v, _ := r.GetCatalogOverlayMeta(ctx, "etag"); v != `"v2"` {
		t.Fatalf("meta must be upserted, got %q", v)
	}

	// 验证用户手动分类、策略与草稿仓储
	if err := r.UpsertUserClassification(ctx, types.ExtUserClassificationRow{
		PrincipalID: "alice", SourceKey: "user", CatalogID: "user/tool",
		Topics: `["code"]`, Departments: `[]`, Industries: `[]`, Life: `[]`, Origin: "manual",
	}); err != nil {
		t.Fatal(err)
	}
	clsList, err := r.ListUserClassifications(ctx, "alice")
	if err != nil || len(clsList) != 1 || clsList["user/tool"].Topics != `["code"]` {
		t.Fatalf("ListUserClassifications failed: %+v err=%v", clsList, err)
	}
	if err := r.UpsertEnrichmentPolicy(ctx, types.ExtEnrichmentPolicyRow{
		PrincipalID: "alice", SourceKey: "user", Enabled: 1, AutoDraftEnabled: 1, AllowPrivateOutbound: 1,
	}); err != nil {
		t.Fatal(err)
	}
	pol, err := r.GetEnrichmentPolicy(ctx, "alice", "user")
	if err != nil || pol == nil || pol.AutoDraftEnabled != 1 {
		t.Fatalf("GetEnrichmentPolicy failed: %+v err=%v", pol, err)
	}
	draft := types.ExtEnrichmentDraftRow{
		DraftID: "draft_1", PrincipalID: "alice", SourceKey: "user", CatalogID: "user/tool",
		ContentHash: "hash1", TaxonomyVersion: 2, PromptVersion: "enrich-v1",
		Status: "ready", SourceKind: "readme",
		SuggestedTopics: `["code"]`, SuggestedDepartments: `[]`, SuggestedIndustries: `[]`, SuggestedLife: `[]`,
	}
	if _, created, err := r.ClaimEnrichmentDraft(ctx, draft, false); err != nil || !created {
		t.Fatalf("claim draft: created=%v err=%v", created, err)
	}
	ids, err := r.ExpireStaleEnrichmentDrafts(ctx, "alice", "user/tool", "hash2")
	if err != nil || len(ids) != 1 || ids[0] != "draft_1" {
		t.Fatalf("ExpireStaleEnrichmentDrafts failed: ids=%v err=%v", ids, err)
	}
	exp, err := r.GetEnrichmentDraft(ctx, "draft_1")
	if err != nil || exp == nil || exp.Status != "expired" {
		t.Fatalf("ExpireStaleEnrichmentDrafts failed: %+v err=%v", exp, err)
	}
}
