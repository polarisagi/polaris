package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

// legacy019SQL 与 git show ecd42ae^:internal/protocol/schema/019_extension_catalog.sql 完全一致
// （缺少 extension_catalog_overlay.summary_en 及三张新增表、用户正文表）。
const legacy019SQL = `
CREATE TABLE IF NOT EXISTS extension_catalog (
    id             TEXT PRIMARY KEY,
    marketplace_id TEXT NOT NULL,
    type           TEXT NOT NULL,
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    publisher      TEXT NOT NULL DEFAULT '',
    trust_tier     INTEGER NOT NULL DEFAULT 1,
    url            TEXT NOT NULL DEFAULT '',
    version        TEXT NOT NULL DEFAULT '',
    payload        TEXT NOT NULL,
    updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_extension_catalog_mp   ON extension_catalog(marketplace_id);
CREATE INDEX IF NOT EXISTS idx_extension_catalog_type ON extension_catalog(type);
CREATE TABLE IF NOT EXISTS extension_catalog_overlay (
    catalog_id     TEXT PRIMARY KEY,
    src_hash       TEXT NOT NULL,
    name_zh        TEXT NOT NULL DEFAULT '',
    summary_zh     TEXT NOT NULL DEFAULT '',
    description_zh TEXT NOT NULL DEFAULT '',
    description_en TEXT NOT NULL DEFAULT '',
    topics         TEXT NOT NULL DEFAULT '[]',
    departments    TEXT NOT NULL DEFAULT '[]',
    industries     TEXT NOT NULL DEFAULT '[]',
    life           TEXT NOT NULL DEFAULT '[]',
    featured       INTEGER NOT NULL DEFAULT 0,
    updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE TABLE IF NOT EXISTS extension_catalog_overlay_meta (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE TABLE IF NOT EXISTS extension_doc_index (
    catalog_id          TEXT PRIMARY KEY,
    marketplace_id      TEXT NOT NULL,
    document_key        TEXT NOT NULL,
    source_repo_url     TEXT NOT NULL DEFAULT '',
    source_revision     TEXT NOT NULL DEFAULT '',
    source_path         TEXT NOT NULL DEFAULT '',
    source_kind         TEXT NOT NULL DEFAULT 'readme',
    source_sha256       TEXT NOT NULL DEFAULT '',
    source_base_url     TEXT NOT NULL DEFAULT '',
    catalog_revision    TEXT NOT NULL DEFAULT '',
    zh_path             TEXT NOT NULL DEFAULT '',
    zh_sha256           TEXT NOT NULL DEFAULT '',
    zh_origin           TEXT NOT NULL DEFAULT '',
    zh_review           TEXT NOT NULL DEFAULT '',
    zh_source_sha256    TEXT NOT NULL DEFAULT '',
    generator_version   TEXT NOT NULL DEFAULT '',
    provenance_path     TEXT NOT NULL DEFAULT '',
    rights_id           TEXT NOT NULL DEFAULT '',
    updated_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE TABLE IF NOT EXISTS extension_doc_index_meta (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE TABLE IF NOT EXISTS extension_doc_translation_tasks (
    task_id             TEXT PRIMARY KEY,
    principal_id        TEXT NOT NULL,
    catalog_id          TEXT NOT NULL,
    source_sha256       TEXT NOT NULL,
    locale              TEXT NOT NULL,
    generator_version   TEXT NOT NULL DEFAULT 'v1',
    status              TEXT NOT NULL DEFAULT 'queued',
    error_code          TEXT,
    retry_after         INTEGER NOT NULL DEFAULT 0,
    attempts            INTEGER NOT NULL DEFAULT 0,
    result_cache_path   TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ext_doc_trans_idempotent
ON extension_doc_translation_tasks(principal_id, catalog_id, source_sha256, locale, generator_version);
CREATE INDEX IF NOT EXISTS idx_ext_doc_trans_status
ON extension_doc_translation_tasks(status);
`

// buildLegacyFS 用 ecd42ae^ 的 019 替换内嵌 019，构造与真实旧库完全一致的隔离旧库。
func buildLegacyFS(t *testing.T) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	entries, err := fs.ReadDir(schema.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		if e.Name() == "019_extension_catalog.sql" {
			m[e.Name()] = &fstest.MapFile{Data: []byte(legacy019SQL)}
			continue
		}
		data, err := fs.ReadFile(schema.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		m[e.Name()] = &fstest.MapFile{Data: data}
	}
	return m
}

// makeLegacyExtensionDB 按真实旧版启动路径建库（已登记 schema_versions=19），
// 并写入旧卡片、旧覆盖层、安装实例身份与用户 KV 数据样本。
func makeLegacyExtensionDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &SQLiteStore{db: raw, readDB: raw, path: path, schemaFS: buildLegacyFS(t)}
	if err := s.runMigrations(); err != nil {
		t.Fatalf("seed legacy migrations: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO extension_catalog(id, marketplace_id, type, name, description, payload)
			VALUES('acme/c1','acme','plugin','c1','desc','{"id":"acme/c1","name":"c1"}')`,
		`INSERT INTO extension_catalog_overlay(catalog_id, src_hash, name_zh, summary_zh, topics, featured)
			VALUES('acme/c1','h1','旧名','旧摘要','["dev_ops"]',3)`,
		`INSERT INTO extension_instances(id, ext_type, origin, catalog_id, name, installed_version, status, created_at)
			VALUES('ext_c1_abcdef123456','plugin','marketplace','acme/c1','c1','1.0.0','installed','2026-12-01T00:00:00Z')`,
		`INSERT INTO kv_store(key, value, updated_at)
			VALUES(X'757365725f70726566', X'7b227468656d65223a226461726b227d', '2026-12-01T00:00:00Z')`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpgradeExtensionCatalog_LegacyDBKeepsDataAndIsIdempotent(t *testing.T) {
	path := makeLegacyExtensionDB(t)
	ctx := context.Background()

	for round := 0; round < 3; round++ { // 首次升级 + 两次重启，使用与新库完全一致的 OpenSQLite 入口
		s, err := OpenSQLite(path, schema.FS)
		if err != nil {
			t.Fatalf("round %d OpenSQLite: %v", round, err)
		}
		// 1. schema_versions 仍保留 19，未被重置
		var ver19 int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM schema_versions WHERE version=19").Scan(&ver19); err != nil || ver19 != 1 {
			t.Fatalf("round %d schema_versions=19 expected 1, got %d err=%v", round, ver19, err)
		}
		// 2. 旧卡片、旧覆盖层、安装实例身份与用户数据完整保留且无重复
		var name, sumZh, sumEn string
		var feat, n int
		if err := s.db.QueryRow(`SELECT name_zh, summary_zh, summary_en, featured FROM extension_catalog_overlay WHERE catalog_id='acme/c1'`).Scan(&name, &sumZh, &sumEn, &feat); err != nil {
			t.Fatalf("round %d read overlay: %v", round, err)
		}
		wantEn := ""
		if round > 0 {
			wantEn = "English summary"
		}
		if name != "旧名" || sumZh != "旧摘要" || sumEn != wantEn || feat != 3 {
			t.Fatalf("round %d overlay mismatch: name=%q sumZh=%q sumEn=%q feat=%d", round, name, sumZh, sumEn, feat)
		}
		if err := s.db.QueryRow("SELECT COUNT(*) FROM extension_catalog_overlay").Scan(&n); err != nil || n != 1 {
			t.Fatalf("round %d overlay count=%d err=%v", round, n, err)
		}
		var instID, instCreated string
		if err := s.db.QueryRow("SELECT id, created_at FROM extension_instances WHERE catalog_id='acme/c1'").Scan(&instID, &instCreated); err != nil || instID != "ext_c1_abcdef123456" || instCreated != "2026-12-01T00:00:00Z" {
			t.Fatalf("round %d instance identity lost: id=%q created=%q err=%v", round, instID, instCreated, err)
		}
		var kvCount int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM kv_store WHERE key=X'757365725f70726566'").Scan(&kvCount); err != nil || kvCount != 1 {
			t.Fatalf("round %d user kv data lost: %d err=%v", round, kvCount, err)
		}

		// 3. 通过正式仓储做双语读写及三表 + 用户正文表 + 唯一部分索引验证
		r := repo.NewSQLiteExtensionRepository(s.db)
		if round == 0 {
			if _, err := s.db.Exec(`UPDATE extension_catalog_overlay SET summary_en='English summary' WHERE catalog_id='acme/c1'`); err != nil {
				t.Fatal(err)
			}
		}
		overlays, err := r.ListCatalogOverlay(ctx)
		if err != nil || len(overlays) != 1 || overlays["acme/c1"].SummaryZh != "旧摘要" || overlays["acme/c1"].SummaryEn != "English summary" {
			t.Fatalf("round %d repo ListCatalogOverlay: %+v err=%v", round, overlays, err)
		}
		if err := r.UpsertUserClassification(ctx, types.ExtUserClassificationRow{
			PrincipalID: "alice", SourceKey: "acme", SourceFP: "fp1", CatalogID: "acme/c1",
			Topics: `["code"]`, Departments: `[]`, Industries: `[]`, Life: `[]`, Origin: "manual",
		}); err != nil {
			t.Fatalf("round %d UpsertUserClassification: %v", round, err)
		}
		if err := r.UpsertEnrichmentPolicy(ctx, types.ExtEnrichmentPolicyRow{
			PrincipalID: "alice", SourceKey: "acme", Enabled: 1,
		}); err != nil {
			t.Fatalf("round %d UpsertEnrichmentPolicy: %v", round, err)
		}
		for _, o := range append([]string{"extension_catalog_overlay"}, extensionCatalogObjects()...) {
			if !objectExists(t, s.db, o) {
				t.Fatalf("round %d missing object %s", round, o)
			}
		}
		var uniq, partial int
		if err := s.db.QueryRow(`SELECT "unique", "partial" FROM pragma_index_list('extension_enrichment_drafts') WHERE name='idx_ext_enrich_dedup'`).Scan(&uniq, &partial); err != nil || uniq != 1 || partial != 1 {
			t.Fatalf("round %d dedup partial unique index mismatch uniq=%d partial=%d err=%v", round, uniq, partial, err)
		}
		s.Close()
	}
}

func TestUpgradeExtensionCatalog_MatchesFreshSchema(t *testing.T) {
	fresh, err := OpenSQLite(filepath.Join(t.TempDir(), "f.db"), schema.FS)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	old, err := OpenSQLite(makeLegacyExtensionDB(t), schema.FS)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	for _, tb := range []string{
		"extension_catalog_overlay",
		"extension_user_classifications",
		"extension_user_docs",
		"extension_enrichment_policies",
		"extension_enrichment_drafts",
	} {
		a, b := strings.Join(tableColumns(t, fresh.db, tb), ","), strings.Join(tableColumns(t, old.db, tb), ",")
		if a != b {
			t.Errorf("%s 列不一致\n fresh: %s\n old  : %s", tb, a, b)
		}
	}
}

// 途中失败：新建表语句被破坏时整体回滚，旧 overlay 与旧数据原样保留，不留下半升级结构。
func TestUpgradeExtensionCatalog_FailureRollsBack(t *testing.T) {
	path := makeLegacyExtensionDB(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	data, err := fs.ReadFile(schema.FS, "019_extension_catalog.sql")
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(data), "CREATE TABLE IF NOT EXISTS extension_enrichment_drafts (", "CREATE TABLE IF NOT EXISTS extension_enrichment_drafts (%%% BROKEN,", 1)
	s := &SQLiteStore{db: raw, schemaFS: fstest.MapFS{"019_extension_catalog.sql": {Data: []byte(broken)}}}
	if err := s.upgradeExtensionCatalogSchema(); err == nil {
		t.Fatal("期望失败")
	}
	var n int
	if err := raw.QueryRow("SELECT COUNT(*) FROM extension_catalog_overlay WHERE name_zh='旧名'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("旧数据丢失 n=%d err=%v", n, err)
	}
	if has, _, _ := columnExists(raw, "extension_catalog_overlay", "summary_en"); has {
		t.Fatal("失败后不应留下半升级结构")
	}
	if objectExists(t, raw, "extension_user_classifications") {
		t.Fatal("失败后不应留下新表")
	}
}
