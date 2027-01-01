package marketplace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestExtractMarkdownSummary_BrowserUseBilingualSample(t *testing.T) {
	enSample := `# Polaris Browser Use (v2.1.0)

[English](README.md) | [简体中文](README_zh.md)

Package ID: ` + "`polaris-browser-use`" + ` (MCP server ` + "`polaris-browser-use`" + `). The official Polaris general-purpose browser automation plugin for opening pages, reading body text, taking semantic DOM snapshots, and interacting with web pages while reusing your everyday signed-in Chrome session.

> For search, trending lists, feed reading, and posting on known social platforms, use polaris-social.
`
	zhSample := `# Polaris Browser Use (v2.1.0)

[English](README.md) | [简体中文](README_zh.md)

包 ID：` + "`polaris-browser-use`" + `（MCP 服务器名 ` + "`polaris-browser-use`" + `）。Polaris 官方通用浏览器自动化插件，用于打开网页、读取正文、生成语义化 DOM 快照并执行页面交互，同时复用你日常已登录的 Chrome 会话。

> 已知社交平台请使用 polaris-social。
`
	res := ExtractBilingualSummaries(SummaryInput{
		CatalogID:     "polarisagi/polaris-official/polaris-browser-use",
		SourceVersion: "2.1.0",
		EnMarkdown:    enSample,
		EnExplicit:    true,
		ZhMarkdown:    zhSample,
		ZhExplicit:    true,
	})
	if res.EnSource != "markdown" || res.ZhSource != "markdown" {
		t.Fatalf("expected markdown sources, got en=%s zh=%s", res.EnSource, res.ZhSource)
	}
	if strings.Contains(res.SummaryEn, "Package ID") || strings.Contains(res.SummaryEn, "English") {
		t.Fatalf("en summary must strip package ID and language switch: %q", res.SummaryEn)
	}
	if !strings.HasPrefix(res.SummaryEn, "The official Polaris general-purpose browser automation plugin") {
		t.Fatalf("unexpected en summary: %q", res.SummaryEn)
	}
	if strings.Contains(res.SummaryZh, "包 ID") || strings.Contains(res.SummaryZh, "简体中文") {
		t.Fatalf("zh summary must strip package ID and language switch: %q", res.SummaryZh)
	}
	if !strings.HasPrefix(res.SummaryZh, "Polaris 官方通用浏览器自动化插件") {
		t.Fatalf("unexpected zh summary: %q", res.SummaryZh)
	}
	if utf8.RuneCountInString(res.SummaryEn) > overlayMaxSummaryRunes || utf8.RuneCountInString(res.SummaryZh) > overlayMaxSummaryRunes {
		t.Fatalf("summary exceeded max runes: en=%d zh=%d", utf8.RuneCountInString(res.SummaryEn), utf8.RuneCountInString(res.SummaryZh))
	}

	// 若本机存在相邻官方仓 browser_use 真实双语 README，顺带回归校验。
	officialEn := filepath.Join("..", "..", "..", "..", "polaris-plugins-official", "plugins", "browser_use", "README.md")
	officialZh := filepath.Join("..", "..", "..", "..", "polaris-plugins-official", "plugins", "browser_use", "README_zh.md")
	if enBytes, err1 := os.ReadFile(officialEn); err1 == nil {
		if zhBytes, err2 := os.ReadFile(officialZh); err2 == nil {
			realRes := ExtractBilingualSummaries(SummaryInput{
				CatalogID:  "polarisagi/polaris-official/polaris-browser-use",
				EnMarkdown: string(enBytes),
				EnExplicit: true,
				ZhMarkdown: string(zhBytes),
				ZhExplicit: true,
			})
			if !strings.HasPrefix(realRes.SummaryEn, "The official Polaris general-purpose browser automation plugin") ||
				!strings.HasPrefix(realRes.SummaryZh, "Polaris 官方通用浏览器自动化插件") {
				t.Fatalf("real browser_use sample mismatch: en=%q zh=%q", realRes.SummaryEn, realRes.SummaryZh)
			}
		}
	}
}

func TestExtractBilingualSummaries_RequiredMatrix(t *testing.T) {
	// 1. 只换 README（name/description 不变）→ 指纹必变化，触发摘要重算
	r1 := ExtractBilingualSummaries(SummaryInput{
		CatalogID:     "mp/tool",
		SourceVersion: "1.0.0",
		EnMarkdown:    "# Tool\n\nHelps teams inspect logs quickly.",
		ZhMarkdown:    "# 工具\n\n帮助团队快速排查日志。",
		ZhExplicit:    true,
	})
	r2 := ExtractBilingualSummaries(SummaryInput{
		CatalogID:     "mp/tool",
		SourceVersion: "1.0.0",
		EnMarkdown:    "# Tool\n\nHelps teams inspect traces and metrics quickly.",
		ZhMarkdown:    "# 工具\n\n帮助团队快速排查日志。",
		ZhExplicit:    true,
	})
	if r1.InputFingerprint == r2.InputFingerprint {
		t.Fatal("changing README alone must change InputFingerprint")
	}

	// 2. 只换语言（非英文原文，如法语/日文）→ 不标作英文
	rUnknown := ExtractBilingualSummaries(SummaryInput{
		CatalogID:   "mp/fr-tool",
		RawMarkdown: "# Outil\n\nUn outil pour gérer les fichiers avec une interface simple.",
	})
	if rUnknown.SummaryEn != "" {
		t.Fatalf("unknown/non-English README must not be labeled as English: %q", rUnknown.SummaryEn)
	}
	rJapanese := ExtractBilingualSummaries(SummaryInput{
		CatalogID:   "mp/ja-tool",
		RawMarkdown: "# ツール\n\nこれはテスト用のツールです。",
	})
	if rJapanese.SummaryEn != "" || rJapanese.SummaryZh != "" {
		t.Fatalf("Japanese README must not be mislabeled as en/zh: en=%q zh=%q", rJapanese.SummaryEn, rJapanese.SummaryZh)
	}

	// 3. 只有 SKILL.md（含 YAML front matter）
	rSkill := ExtractBilingualSummaries(SummaryInput{
		CatalogID: "mp/skill-only",
		RawMarkdown: `---
name: pdf-helper
description: Parse PDF tables
---

# PDF Helper

Extracts structured tables from PDF reports with high accuracy. Second sentence ignored.
`,
	})
	if rSkill.SummaryEn != "Extracts structured tables from PDF reports with high accuracy." {
		t.Fatalf("SKILL.md extraction mismatch: %q", rSkill.SummaryEn)
	}

	// 4. 只有登记信息（无 README，回退到 manifest description；缺中文不编造）
	rManifestOnly := ExtractBilingualSummaries(SummaryInput{
		CatalogID:           "mp/manifest-only",
		ManifestDescription: "Connects to PostgreSQL databases for read-only SQL queries.",
	})
	if rManifestOnly.EnSource != "manifest" || rManifestOnly.SummaryEn != "Connects to PostgreSQL databases for read-only SQL queries." {
		t.Fatalf("manifest fallback mismatch: %+v", rManifestOnly)
	}
	if rManifestOnly.SummaryZh != "" {
		t.Fatalf("missing zh must stay empty, got %q", rManifestOnly.SummaryZh)
	}

	// 5. 同名跨市场隔离（不同 CatalogID 独立结果）
	a := ExtractBilingualSummaries(SummaryInput{CatalogID: "mp-a/git", EnMarkdown: "# Git\n\nRuns git commands locally."})
	b := ExtractBilingualSummaries(SummaryInput{CatalogID: "mp-b/git", EnMarkdown: "# Git\n\nManages GitHub issues remotely."})
	if a.CatalogID == b.CatalogID || a.SummaryEn == b.SummaryEn {
		t.Fatalf("same-name cross-marketplace entries must stay isolated: %+v vs %+v", a, b)
	}

	// 6. 无有效介绍段（仅标题、徽章、表格、警告、代码块、纯链接）→ 回退到已审核短介绍，无则回退清单描述
	noisyMD := `# Demo Tool

[![Build](https://img.shields.io/badge/build-passing-green)](https://ci.example.com) ![License](https://img.shields.io/badge/license-MIT-blue)

[English](README.md) | [简体中文](README_zh.md)

[Homepage](https://example.com) | [Docs](https://docs.example.com)

> [!NOTE]
> Important warning note here.

| Col1 | Col2 |
| --- | --- |
| A | B |

` + "```bash\nnpm install demo\n```" + `

<div>Raw HTML block</div>

- Bullet one
- Bullet two
`
	if got := ExtractMarkdownSummary(noisyMD, 120); got != "" {
		t.Fatalf("noisy README with no intro paragraph must return empty, got %q", got)
	}
	rFallback := ExtractBilingualSummaries(SummaryInput{
		CatalogID:          "mp/noisy",
		EnMarkdown:         noisyMD,
		FallbackReviewedEn: "Reviewed fallback summary for noisy package.",
		FallbackReviewedZh: "已审核的中文短介绍。",
	})
	if rFallback.EnSource != "reviewed_fallback" || rFallback.ZhSource != "reviewed_fallback" {
		t.Fatalf("expected reviewed fallback, got %+v", rFallback)
	}

	// 7. 人工锁定优先保留，且锁定状态计入指纹
	rLocked := ExtractBilingualSummaries(SummaryInput{
		CatalogID:  "mp/locked",
		EnMarkdown: "# Tool\n\nAuto extracted summary.",
		ManualLock: true,
		LockReason: "editorial review 2027-01-01",
		LockedEn:   "Curated official English summary.",
		LockedZh:   "人工审核锁定的中文摘要。",
	})
	if rLocked.EnSource != "locked" || rLocked.SummaryEn != "Curated official English summary." ||
		rLocked.ZhSource != "locked" || rLocked.SummaryZh != "人工审核锁定的中文摘要。" {
		t.Fatalf("manual lock failed: %+v", rLocked)
	}
}
