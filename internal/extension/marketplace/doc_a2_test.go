package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/pkg/types"
)

func TestDocLocator_ChineseAliasesAndFallbackLocale(t *testing.T) {
	aliases := []string{"README.zh-CN.md", "README_zh-CN.md", "README.zh.md", "README_zh.md"}
	for _, alias := range aliases {
		t.Run(alias, func(t *testing.T) {
			root := t.TempDir()
			instDir := filepath.Join(root, "extensions", "installed", "custom", "alias-pkg")
			if err := os.MkdirAll(instDir, 0o755); err != nil {
				t.Fatal(err)
			}
			enText := "# Alias Tool\n\nProvides reliable English documentation for testing."
			zhText := "# 别名测试插件\n\n这是来自 " + alias + " 的中文说明。"
			if err := os.WriteFile(filepath.Join(instDir, "README.md"), []byte(enText), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(instDir, alias), []byte(zhText), 0o644); err != nil {
				t.Fatal(err)
			}
			repo := newTestDocRepo()
			repo.instances = []types.ExtInstanceRow{{ID: "ext_alias", CatalogID: "custom/alias-pkg", Origin: "user", InstallPath: instDir}}
			locator := NewDocLocator(repo, network.NewSafeHTTPClient(nil), root, "", "")

			resp, err := locator.ResolveDocumentation(context.Background(), "custom/alias-pkg", "zh-CN", "u1")
			if err != nil {
				t.Fatal(err)
			}
			if resp.Status != "ready" || resp.ResolvedLocale == nil || *resp.ResolvedLocale != "zh-CN" || resp.Markdown != zhText {
				t.Fatalf("alias %s failed: %+v", alias, resp)
			}
		})
	}

	t.Run("unknown language README reports unknown fallback locale instead of en", func(t *testing.T) {
		root := t.TempDir()
		instDir := filepath.Join(root, "extensions", "installed", "custom", "ja-pkg")
		if err := os.MkdirAll(instDir, 0o755); err != nil {
			t.Fatal(err)
		}
		jaText := "# ツール\n\nこれはテスト用のツールです。"
		if err := os.WriteFile(filepath.Join(instDir, "README.md"), []byte(jaText), 0o644); err != nil {
			t.Fatal(err)
		}
		repo := newTestDocRepo()
		repo.instances = []types.ExtInstanceRow{{ID: "ext_ja", CatalogID: "custom/ja-pkg", Origin: "user", InstallPath: instDir}}
		locator := NewDocLocator(repo, network.NewSafeHTTPClient(nil), root, "", "")

		resp, err := locator.ResolveDocumentation(context.Background(), "custom/ja-pkg", "zh-CN", "u1")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Status != "ready" || resp.ResolvedLocale == nil || *resp.ResolvedLocale != "unknown" {
			t.Fatalf("non-English generic README must report actual unknown locale, got %+v", resp)
		}
	})
}

func TestDocLocator_CentralReferenceSourceAndHashBinding(t *testing.T) {
	root := t.TempDir()
	catID := "polarisagi/polaris-official/mcp-ref-demo"
	refMD := "# MCP 参考说明\n\n基于 server.json 元数据生成的中文参考说明。"
	refSum := sha256.Sum256([]byte(refMD))
	refSHA := hex.EncodeToString(refSum[:])
	srcSHA := strings.Repeat("a", 64)
	relPath := "zh-CN/polarisagi/polaris-official/ref-demo.md"

	cacheFile := filepath.Join(root, "extensions", "cache", "central_readmes", filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(cacheFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cacheFile, []byte(refMD), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := newTestDocRepo()
	repo.docIndex[catID] = types.ExtDocIndexRow{
		CatalogID:        catID,
		MarketplaceID:    "polarisagi/polaris-official",
		DocumentKey:      DocumentKey(catID),
		SourceRepoURL:    "https://github.com/polarisagi/polaris-official",
		SourceRevision:   "abc1234567890abcdef1234567890abcdef12345",
		SourcePath:       "servers/mcp-ref-demo/server.json",
		SourceKind:       "reference",
		SourceSHA256:     srcSHA,
		ZhPath:           relPath,
		ZhSHA256:         refSHA,
		ZhOrigin:         "machine",
		ZhReview:         "unreviewed",
		ZhSourceSHA256:   srcSHA,
		GeneratorVersion: "v1",
	}

	locator := NewDocLocator(repo, network.NewSafeHTTPClient(nil), root, "", "")
	resp, err := locator.ResolveDocumentation(context.Background(), catID, "zh-CN", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != "ready" || resp.Source == nil || resp.Source.Kind != "reference" {
		t.Fatalf("expected reference source ready, got %+v", resp)
	}
	if resp.Translation == nil || resp.Translation.Origin != "machine" || resp.Translation.Review != "unreviewed" {
		t.Fatalf("expected visible origin/review on reference doc, got %+v", resp.Translation)
	}
	if resp.Source.Revision != "abc1234567890abcdef1234567890abcdef12345" {
		t.Fatalf("expected visible source revision, got %+v", resp.Source)
	}

	// 源哈希不匹配时绝不能把旧译文自动绑定到新版本
	badRow := repo.docIndex[catID]
	badRow.ZhSourceSHA256 = strings.Repeat("b", 64)
	repo.docIndex[catID] = badRow
	respStale, err := locator.ResolveDocumentation(context.Background(), catID, "zh-CN", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if respStale.Status != "missing" {
		t.Fatalf("mismatched source hash must not serve stale reference doc, got %+v", respStale)
	}
}

func TestSanitizeDocIndex_RejectsInvalidSourceKind(t *testing.T) {
	catID := "polarisagi/polaris-official/bad-kind"
	idx := &DocIndex{
		Schema: 1,
		Entries: map[string]DocIndexEntry{
			catID: {
				MarketplaceID: "polarisagi/polaris-official",
				DocumentKey:   DocumentKey(catID),
				Source: DocSource{
					RepoURL:  "https://github.com/polarisagi/polaris-official",
					Revision: "deadbeef",
					Path:     "README.md",
					Kind:     "executable_script",
					SHA256:   strings.Repeat("a", 64),
				},
			},
		},
	}
	if _, err := SanitizeDocIndex(idx); err == nil {
		t.Fatal("expected invalid source.kind to be rejected")
	}
}
