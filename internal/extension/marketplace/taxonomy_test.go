package marketplace

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuiltinTaxonomy_ValidAndSyncedWithWeb(t *testing.T) {
	raw, err := BuiltinTaxonomyRaw()
	if err != nil {
		t.Fatalf("BuiltinTaxonomyRaw: %v", err)
	}
	tax, err := GetBuiltinTaxonomy()
	if err != nil {
		t.Fatalf("GetBuiltinTaxonomy: %v", err)
	}
	if tax.Version != BuiltinTaxonomyVersion {
		t.Fatalf("want version %d, got %d", BuiltinTaxonomyVersion, tax.Version)
	}
	totalIDs := 0
	for _, f := range OverlayFacets() {
		totalIDs += len(tax.Values[f])
	}
	if totalIDs != 101 {
		t.Fatalf("want 101 controlled IDs, got %d", totalIDs)
	}
	if len(tax.Purposes) != 8 {
		t.Fatalf("want 8 purposes, got %d", len(tax.Purposes))
	}
	if BuiltinTaxonomySHA256() == "" {
		t.Fatal("BuiltinTaxonomySHA256 must not be empty")
	}

	// 验证 Web 生成资产与 configs/extensions/taxonomy.yaml 逐字节一致（防手写分叉）。
	wantJS, err := RenderWebTaxonomyJS(raw, tax)
	if err != nil {
		t.Fatalf("RenderWebTaxonomyJS: %v", err)
	}
	jsPath := filepath.Join("..", "..", "..", "web", "src", "js", "catalog_taxonomy.generated.mjs")
	gotJS, err := os.ReadFile(jsPath)
	if err != nil {
		t.Fatalf("read generated web taxonomy %s: %v", jsPath, err)
	}
	if string(gotJS) != wantJS {
		t.Fatalf("%s is out of sync with configs/extensions/taxonomy.yaml; run `go run tools/taxonomy_sync.go`", jsPath)
	}
}

func TestTaxonomy_ComputePurposes_ContractSamples(t *testing.T) {
	tax, err := GetBuiltinTaxonomy()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		topics []string
		life   []string
		tags   []string
		want   []string
	}{
		{
			name:   "topic files-documents + industry software-saas (industry excluded from purpose)",
			topics: []string{"files-documents"},
			want:   []string{"office_collab"},
		},
		{
			name:   "topic code + apis deduplicates dev_ops",
			topics: []string{"code", "apis"},
			want:   []string{"dev_ops"},
		},
		{
			name:   "topic code + automation-workflows returns two purposes in fixed order",
			topics: []string{"automation-workflows", "code"},
			want:   []string{"dev_ops", "automation_ai"},
		},
		{
			name: "life work-career alone is uncategorized",
			life: []string{"work-career"},
			want: nil,
		},
		{
			name: "no facets + structured tag git (case/whitespace insensitive)",
			tags: []string{"  Git  "},
			want: []string{"dev_ops"},
		},
		{
			name:   "unknown IDs do not crash and yield uncategorized",
			topics: []string{"nonexistent-topic"},
			life:   []string{"nonexistent-life"},
			tags:   []string{"engineering", "software-saas", "completely-unknown"},
			want:   nil,
		},
		{
			name: "specific life tag yields life purpose",
			life: []string{"travel", "work-career"},
			want: []string{"life"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tax.ComputePurposes(tc.topics, tc.life, tc.tags)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseTaxonomyYAML_RejectsInvalid(t *testing.T) {
	baseRaw, err := BuiltinTaxonomyRaw()
	if err != nil {
		t.Fatal(err)
	}
	base := string(baseRaw)

	t.Run("duplicate key", func(t *testing.T) {
		dup := strings.Replace(base, "    code:\n", "    code:\n      en: Dup\n      zh: 重复\n    code:\n", 1)
		if _, err := ParseTaxonomyYAML([]byte(dup)); err == nil {
			t.Fatal("expected duplicate key error")
		}
	})

	t.Run("missing bilingual label", func(t *testing.T) {
		bad := strings.Replace(base, "      zh: 代码\n", "      zh: \"\"\n", 1)
		if _, err := ParseTaxonomyYAML([]byte(bad)); err == nil {
			t.Fatal("expected missing bilingual label error")
		}
	})

	t.Run("unknown id in upstream_map", func(t *testing.T) {
		bad := strings.Replace(base, "    topic: code\n", "    topic: unknown-id\n", 1)
		if _, err := ParseTaxonomyYAML([]byte(bad)); err == nil {
			t.Fatal("expected unknown upstream_map id error")
		}
	})

	t.Run("work-career in life purpose rejected", func(t *testing.T) {
		bad := strings.Replace(base, "    - volunteering-giving\n", "    - volunteering-giving\n    - work-career\n", 1)
		if _, err := ParseTaxonomyYAML([]byte(bad)); err == nil {
			t.Fatal("expected work-career in life purpose error")
		}
	})

	t.Run("out of bounds facet max", func(t *testing.T) {
		bad := strings.Replace(base, "    max: 3\n", "    max: 9\n", 1)
		if _, err := ParseTaxonomyYAML([]byte(bad)); err == nil {
			t.Fatal("expected out of bounds facet max error")
		}
	})
}

func TestSanitizeOverlay_RemoteTaxonomyCannotOverrideLocal(t *testing.T) {
	idx := &OverlayIndex{
		Schema:      OverlaySchemaVersion,
		GeneratedAt: "2027-01-01T00:00:00Z",
		Taxonomy: OverlayTaxonomy{
			Version: 99,
			Values: map[string]map[string]OverlayLabel{
				"topic": {
					"code":         {En: "TAMPERED", Zh: "篡改标签"},
					"remote-extra": {En: "Remote Extra", Zh: "远端新增"},
				},
			},
		},
		Entries: map[string]OverlayEntry{
			"mp/item": {
				H:     OverlaySourceHash("item", "desc"),
				Zh:    OverlayZh{Name: "测试", Summary: "中文简介"},
				En:    &OverlayEn{Summary: "English summary"},
				Topic: []string{"code", "remote-extra", "unknown-id"},
			},
		},
	}

	rows, taxJSON, err := SanitizeOverlay(idx)
	if err != nil {
		t.Fatalf("SanitizeOverlay failed: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	if rows[0].Topics != `["code"]` {
		t.Fatalf("unknown remote facet IDs must be dropped, got %s", rows[0].Topics)
	}
	if rows[0].SummaryEn != "English summary" || rows[0].SummaryZh != "中文简介" {
		t.Fatalf("bilingual summaries wrong: zh=%q en=%q", rows[0].SummaryZh, rows[0].SummaryEn)
	}
	if strings.Contains(taxJSON, "TAMPERED") || strings.Contains(taxJSON, "remote-extra") {
		t.Fatalf("remote taxonomy must not overwrite local taxonomy: %s", taxJSON)
	}
	if !strings.Contains(taxJSON, `"zh":"代码"`) || !strings.Contains(taxJSON, `"version":2`) {
		t.Fatalf("expected canonical local v2 taxonomy, got: %s", taxJSON[:min(200, len(taxJSON))])
	}
}
