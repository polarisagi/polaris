package marketplace

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/polarisagi/polaris/internal/observability/metrics"
)

// detectDocLocale 根据文件名显式语言标记及正文语言确定实际文档语言。
// 明确语言文件（README.en.md / README.zh-CN.md 等）优先；未标语言的通用 README.md 仅在正文
// 明确为中文或英文时才标作对应语言，语言不明时报告 "unknown"，不武断推断为英语（CONTRACT §3 / ADR-0123）。
func detectDocLocale(path, content string) string {
	name := strings.ToLower(filepath.Base(path))
	if name == "readme.en.md" || name == "readme_en.md" {
		return "en"
	}
	if strings.Contains(name, ".zh-") || strings.Contains(name, "_zh-") ||
		strings.Contains(name, ".zh.") || strings.Contains(name, "_zh.") {
		return "zh-CN"
	}
	detected := DetectTextLocale(content)
	if detected == "zh-CN" || detected == "en" {
		return detected
	}
	return "unknown"
}

// resolveCentralReference 当本地无 README/SKILL 原文（如仅 server.json 或清单的 MCP 连接器 / upstream）时，
// 检查集中文档索引中是否存在 source.kind="reference" 的可核验参考说明（CONTRACT §3）。
// 参考说明必须保持 source.kind="reference" 与可见来源，绝不冒充上游原文或人工译文。
func (l *DocLocator) resolveCentralReference(ctx context.Context, catalogID, requestedLocale string) *DocumentationResponse {
	if l.repo == nil || requestedLocale != "zh-CN" {
		return nil
	}
	docEntry, err := l.repo.GetDocIndexEntry(ctx, catalogID)
	if (err != nil || docEntry == nil || docEntry.SourceKind != "reference") && l.catalogAliases[catalogID] != "" {
		docEntry, err = l.repo.GetDocIndexEntry(ctx, l.catalogAliases[catalogID])
	}
	if err != nil || docEntry == nil || docEntry.SourceKind != "reference" || docEntry.ZhPath == "" {
		return nil
	}
	if docEntry.SourceSHA256 == "" || !strings.EqualFold(docEntry.ZhSourceSHA256, docEntry.SourceSHA256) {
		return nil
	}
	zhMarkdown, fetchErr := l.fetchCentralDocContent(ctx, docEntry.ZhPath, docEntry.ZhSHA256)
	if fetchErr != nil || zhMarkdown == "" {
		return nil
	}
	resLocale := "zh-CN"
	metrics.RecordExtensionDocRequest(ctx, "index_reference_"+docEntry.ZhOrigin, "ready", "zh-CN")
	return &DocumentationResponse{
		CatalogID:       catalogID,
		RequestedLocale: requestedLocale,
		ResolvedLocale:  &resLocale,
		Status:          "ready",
		Markdown:        zhMarkdown,
		Source: &DocSourceInfo{
			URL:      docEntry.SourceRepoURL,
			Revision: docEntry.SourceRevision,
			Path:     docEntry.SourcePath,
			Kind:     "reference",
			SHA256:   docEntry.SourceSHA256,
			BaseURL:  docEntry.SourceBaseURL,
		},
		Translation: &DocTranslationInfo{
			Origin:           docEntry.ZhOrigin,
			Review:           docEntry.ZhReview,
			SourceSHA256:     docEntry.ZhSourceSHA256,
			GeneratorVersion: docEntry.GeneratorVersion,
		},
		Stale:          false,
		FallbackReason: nil,
		TaskID:         nil,
	}
}
