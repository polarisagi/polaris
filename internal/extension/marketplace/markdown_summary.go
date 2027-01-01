package marketplace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SummaryExtractorVersion 通用 Markdown 摘要提取器版本号；算法变更须递增以触发维护端重算。
const SummaryExtractorVersion = "md-ast-v1"

// SummaryInput 摘要提取器的统一输入（本地包、其他市场、mode=upstream 共享同一契约）。
type SummaryInput struct {
	CatalogID           string `json:"catalog_id"`
	SourceVersion       string `json:"source_version,omitempty"`
	EnMarkdown          string `json:"en_markdown,omitempty"`
	EnExplicit          bool   `json:"en_explicit,omitempty"` // 来自显式英文文件（如 README.en.md）
	ZhMarkdown          string `json:"zh_markdown,omitempty"`
	ZhExplicit          bool   `json:"zh_explicit,omitempty"` // 来自显式中文文件（如 README.zh-CN.md / README_zh.md）
	RawMarkdown         string `json:"raw_markdown,omitempty"`
	FallbackReviewedZh  string `json:"fallback_reviewed_zh,omitempty"`
	FallbackReviewedEn  string `json:"fallback_reviewed_en,omitempty"`
	ManifestDescription string `json:"manifest_description,omitempty"`
	ManualLock          bool   `json:"manual_lock,omitempty"`
	LockReason          string `json:"lock_reason,omitempty"`
	LockedZh            string `json:"locked_zh,omitempty"`
	LockedEn            string `json:"locked_en,omitempty"`
	MaxRunes            int    `json:"max_runes,omitempty"`
}

// SummaryResult 摘要提取器的统一双语输出及输入指纹。
type SummaryResult struct {
	CatalogID        string `json:"catalog_id"`
	SummaryZh        string `json:"summary_zh,omitempty"`
	SummaryEn        string `json:"summary_en,omitempty"`
	ZhSource         string `json:"zh_source,omitempty"` // locked | markdown | reviewed_fallback | manifest | none
	EnSource         string `json:"en_source,omitempty"` // locked | markdown | reviewed_fallback | manifest | none
	DetectedLocale   string `json:"detected_locale,omitempty"`
	InputFingerprint string `json:"input_fingerprint"`
	ExtractorVersion string `json:"extractor_version"`
	ManualLocked     bool   `json:"manual_locked,omitempty"`
	LockReason       string `json:"lock_reason,omitempty"`
}

// SummaryInputFingerprint 计算维护端摘要输入指纹（CONTRACT §4）：
// 至少覆盖中英文两份正文 SHA-256、来源版本、提取器版本与人工锁定状态；仅正文变化也会触发重算。
func SummaryInputFingerprint(enDocSHA, zhDocSHA, sourceVersion, extractorVersion string, manualLock bool, lockReason string) string {
	payload, _ := json.Marshal(struct {
		EnSHA      string `json:"en_sha"`
		ZhSHA      string `json:"zh_sha"`
		Version    string `json:"version"`
		Extractor  string `json:"extractor"`
		ManualLock bool   `json:"manual_lock"`
		LockReason string `json:"lock_reason,omitempty"`
	}{
		EnSHA:      strings.ToLower(strings.TrimSpace(enDocSHA)),
		ZhSHA:      strings.ToLower(strings.TrimSpace(zhDocSHA)),
		Version:    strings.TrimSpace(sourceVersion),
		Extractor:  strings.TrimSpace(extractorVersion),
		ManualLock: manualLock,
		LockReason: strings.TrimSpace(lockReason),
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// ClassificationCacheFingerprint 分类缓存指纹：在内容指纹外叠加词表版本与词表哈希。
func ClassificationCacheFingerprint(contentHash string, taxonomyVersion int, taxonomySHA string) string {
	payload, _ := json.Marshal(struct {
		ContentHash     string `json:"content_hash"`
		TaxonomyVersion int    `json:"taxonomy_version"`
		TaxonomySHA     string `json:"taxonomy_sha"`
	}{
		ContentHash:     strings.TrimSpace(contentHash),
		TaxonomyVersion: taxonomyVersion,
		TaxonomySHA:     strings.TrimSpace(taxonomySHA),
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// ExtractBilingualSummaries 统一从同版本中英文 Markdown 提取卡片短摘要，支持人工锁定与回退链。
// 原文语言不明时不标作英文；缺中文不静默在线翻译（CONTRACT §4）。
func ExtractBilingualSummaries(in SummaryInput) SummaryResult {
	maxRunes := in.MaxRunes
	if maxRunes <= 0 || maxRunes > overlayMaxSummaryRunes {
		maxRunes = overlayMaxSummaryRunes
	}
	enMD, zhMD, detectedLocale := resolveBilingualMarkdownInputs(in, maxRunes)
	enSHA := sha256Text(enMD)
	if enSHA == "" && in.RawMarkdown != "" {
		enSHA = sha256Text(in.RawMarkdown)
	}
	zhSHA := sha256Text(zhMD)

	zhSummary, zhSource := resolveLocaleSummary(in.ManualLock, in.LockedZh, zhMD, in.ZhExplicit, in.FallbackReviewedZh, in.ManifestDescription, "zh-CN", maxRunes)
	enSummary, enSource := resolveLocaleSummary(in.ManualLock, in.LockedEn, enMD, in.EnExplicit, in.FallbackReviewedEn, in.ManifestDescription, "en", maxRunes)

	return SummaryResult{
		CatalogID:        in.CatalogID,
		SummaryZh:        zhSummary,
		SummaryEn:        enSummary,
		ZhSource:         zhSource,
		EnSource:         enSource,
		DetectedLocale:   detectedLocale,
		InputFingerprint: SummaryInputFingerprint(enSHA, zhSHA, in.SourceVersion, SummaryExtractorVersion, in.ManualLock, in.LockReason),
		ExtractorVersion: SummaryExtractorVersion,
		ManualLocked:     in.ManualLock,
		LockReason:       strings.TrimSpace(in.LockReason),
	}
}

func resolveBilingualMarkdownInputs(in SummaryInput, maxRunes int) (enMD, zhMD, detectedLocale string) {
	enMD, zhMD = in.EnMarkdown, in.ZhMarkdown
	if in.RawMarkdown != "" {
		detectedLocale = detectMarkdownLocale(in.RawMarkdown, maxRunes)
		if enMD == "" && detectedLocale == "en" {
			enMD = in.RawMarkdown
		}
		if zhMD == "" && detectedLocale == "zh-CN" {
			zhMD = in.RawMarkdown
		}
		return enMD, zhMD, detectedLocale
	}
	if enMD != "" {
		if in.EnExplicit {
			return enMD, zhMD, "en"
		}
		return enMD, zhMD, detectMarkdownLocale(enMD, maxRunes)
	}
	if zhMD != "" {
		return enMD, zhMD, "zh-CN"
	}
	return enMD, zhMD, "unknown"
}

func detectMarkdownLocale(md string, maxRunes int) string {
	if loc := DetectTextLocale(ExtractMarkdownSummary(md, maxRunes)); loc != "unknown" {
		return loc
	}
	return DetectTextLocale(md)
}

func resolveLocaleSummary(manualLock bool, lockedText, md string, explicit bool, reviewedFallback, manifestDesc, targetLocale string, maxRunes int) (string, string) {
	if manualLock && strings.TrimSpace(lockedText) != "" {
		return truncateSummary(cleanSummaryText(lockedText), maxRunes), "locked"
	}
	if md != "" {
		if cand := ExtractMarkdownSummary(md, maxRunes); cand != "" && (explicit || DetectTextLocale(cand) == targetLocale) {
			return cand, "markdown"
		}
	}
	if strings.TrimSpace(reviewedFallback) != "" {
		return truncateSummary(cleanSummaryText(reviewedFallback), maxRunes), "reviewed_fallback"
	}
	if strings.TrimSpace(manifestDesc) != "" {
		cand := truncateSummary(cleanSummaryText(manifestDesc), maxRunes)
		if DetectTextLocale(cand) == targetLocale {
			return cand, "manifest"
		}
	}
	return "", "none"
}

// ── Markdown 块级 + 行内 AST 解析器 ───────────────────────────────────────

// ExtractMarkdownSummary 解析 Markdown 块级与行内语法树，提取第一个有效介绍段。
// 跳过 front matter、标题、徽章、语言切换、目录、纯链接、图片、表格、警告、引用、代码、HTML、包 ID 和版本前缀；
// 保留链接文本、合并空白、优先完整首句，并按 Unicode 字符安全截断。
func ExtractMarkdownSummary(markdown string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = overlayMaxSummaryRunes
	}
	blocks := parseMarkdownBlocks(markdown)
	for _, blk := range blocks {
		if blk.kind != mdBlockParagraph {
			continue
		}
		raw := strings.Join(blk.lines, " ")
		inlines := parseMarkdownInlines(raw)
		if isSkippableParagraphInlines(inlines) {
			continue
		}
		plain := renderInlinePlainText(inlines)
		plain = stripLeadingPackageAndVersion(plain)
		plain = collapseWhitespace(plain)
		if !isMeaningfulIntroText(plain) {
			continue
		}
		first := preferFirstSentence(plain, maxRunes)
		return truncateSummary(first, maxRunes)
	}
	return ""
}

func stripLeadingPackageAndVersion(s string) string {
	s = strings.TrimSpace(s)
	// 先剥离前置版本号，如 "(v2.1.0) "、"v2.1.0 - "、"Version 1.2.3: "
	versionPrefixRe := regexp.MustCompile(`^(?i)(?:\(?v?\d+\.\d+(?:\.\d+)?(?:-[0-9a-z.-]+)?\)?|version\s+\d+\.\d+(?:\.\d+)?)\s*[:：\-—·|]?\s*`)
	s = versionPrefixRe.ReplaceAllString(s, "")

	// 剥离前置包 ID 句，如 "Package ID: polaris-browser-use (MCP server polaris-browser-use). " 或 "包 ID：polaris-browser-use（...）。"
	pkgPrefixRe := regexp.MustCompile(`^(?i)(?:package\s*id|plugin\s*id|skill\s*id|包\s*id|插件\s*id)\s*[:：]\s*[^.。!\n！?\n？]+[.。!！?？]\s*`)
	s = pkgPrefixRe.ReplaceAllString(s, "")

	// 若未以句号收尾而直接以分隔符衔接（如 "Package ID: foo — Does X"）
	pkgDashRe := regexp.MustCompile(`^(?i)(?:package\s*id|plugin\s*id|skill\s*id|包\s*id|插件\s*id)\s*[:：]\s*\S+(?:\s*[（(][^）)]*[）)])?\s*[-—–:|·]\s*`)
	s = pkgDashRe.ReplaceAllString(s, "")

	return strings.TrimSpace(s)
}

func isMeaningfulIntroText(s string) bool {
	if s == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(s))
	// 跳过目录标题 / 纯 URL / 语言切换残片 / 仅有包 ID 没有介绍
	switch lower {
	case "table of contents", "contents", "目录", "toc", "overview", "introduction", "简介", "概述":
		return false
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if !strings.Contains(lower, " ") {
			return false
		}
	}
	if strings.HasPrefix(lower, "package id:") || strings.HasPrefix(lower, "包 id：") || strings.HasPrefix(lower, "包id：") {
		return false
	}
	// 跳过纯由语言名和竖线组成的段落
	if strings.Contains(s, "|") && (strings.Contains(lower, "english") || strings.Contains(s, "中文")) && utf8.RuneCountInString(s) < 40 {
		return false
	}
	return countWordRunes(s) >= 4
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func cleanSummaryText(s string) string {
	return collapseWhitespace(cleanText(s, overlayMaxSummaryRunes*4))
}

func preferFirstSentence(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		if idx := findSentenceBoundary(runes); idx > 0 && idx < len(runes) {
			return strings.TrimSpace(string(runes[:idx]))
		}
		return s
	}
	if idx := findSentenceBoundary(runes); idx > 0 && idx <= maxRunes {
		return strings.TrimSpace(string(runes[:idx]))
	}
	return s
}

func findSentenceBoundary(runes []rune) int {
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch r {
		case '。', '！', '？':
			if i >= 6 {
				return i + 1
			}
		case '.', '!', '?':
			if i < 8 {
				continue
			}
			// 避免在版本号（v2.1.0）、小数、域名或常见缩写处错误截断
			if i+1 < len(runes) && !unicode.IsSpace(runes[i+1]) {
				continue
			}
			if r == '.' && isCommonAbbreviation(runes[:i+1]) {
				continue
			}
			return i + 1
		}
	}
	return -1
}

func isCommonAbbreviation(prefix []rune) bool {
	s := strings.ToLower(string(prefix))
	for _, abbr := range []string{"e.g.", "i.e.", "etc.", "vs.", "mr.", "dr.", "inc.", "ltd.", "v."} {
		if strings.HasSuffix(s, abbr) {
			return true
		}
	}
	return false
}

func truncateSummary(s string, maxRunes int) string {
	s = collapseWhitespace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	cut := maxRunes - 1
	// 对英文/空格分词文本尽量退回到单词边界，避免把单词拦腰截断
	if DetectTextLocale(s) == "en" {
		for j := cut; j > maxRunes*2/3; j-- {
			if unicode.IsSpace(runes[j]) {
				cut = j
				break
			}
		}
	}
	return strings.TrimRightFunc(string(runes[:cut]), func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';' || r == ':' || r == '，' || r == '；' || r == '：' || r == '-'
	}) + "…"
}

// DetectTextLocale 检测文本主体语言：明确中文返回 "zh-CN"，明确英文返回 "en"，语言不明返回 "unknown"。
// 按 CONTRACT §4：原文语言不明时不标作英文。
func DetectTextLocale(s string) string {
	hanCount, latinCount, otherScriptCount := countLocaleScripts(s)
	// 含明显日/韩/俄/阿等非中英文字时不误判为英文或简中
	if otherScriptCount >= 4 && otherScriptCount > hanCount {
		return "unknown"
	}
	if (hanCount >= 4 && hanCount*3 >= latinCount) || (hanCount >= 2 && latinCount == 0) {
		return "zh-CN"
	}
	if latinCount >= 12 && hanCount == 0 && otherScriptCount == 0 && looksLikeEnglish(s) {
		return "en"
	}
	return "unknown"
}

func countLocaleScripts(s string) (hanCount, latinCount, otherScriptCount int) {
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			hanCount++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			latinCount++
		case isNonEnZhScript(r):
			otherScriptCount++
		}
	}
	return hanCount, latinCount, otherScriptCount
}

func isNonEnZhScript(r rune) bool {
	return unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Cyrillic, r) ||
		unicode.Is(unicode.Arabic, r) || unicode.Is(unicode.Devanagari, r)
}

func looksLikeEnglish(s string) bool {
	// 含典型非英语拉丁变音字符（法/德/西/葡等）时不按英文标注
	for _, r := range s {
		switch r {
		case 'é', 'è', 'ê', 'ë', 'à', 'â', 'ç', 'ù', 'û', 'ü', 'ö', 'ä', 'ß', 'ñ', 'á', 'í', 'ó', 'ú', '¿', '¡':
			return false
		}
	}
	lower := strings.ToLower(s)
	words := strings.FieldsFunc(lower, func(r rune) bool {
		return !unicode.IsLetter(r) && r != '\''
	})
	if len(words) < 3 {
		return false
	}
	nonEnglishMarkers := map[string]bool{
		"le": true, "la": true, "les": true, "des": true, "pour": true, "avec": true, "une": true, "dans": true,
		"der": true, "die": true, "das": true, "und": true, "mit": true, "ein": true, "eine": true,
		"el": true, "los": true, "las": true, "para": true, "con": true, "una": true, "por": true,
	}
	englishMarkers := map[string]bool{
		"the": true, "a": true, "an": true, "and": true, "or": true, "for": true, "with": true, "to": true,
		"of": true, "in": true, "on": true, "is": true, "are": true, "by": true, "from": true, "into": true,
		"your": true, "this": true, "that": true, "plugin": true, "skill": true, "server": true, "mcp": true,
		"tool": true, "tools": true, "browser": true, "automation": true, "agent": true, "code": true,
		"api": true, "data": true, "file": true, "files": true, "search": true, "read": true, "write": true,
		"open": true, "manage": true, "manages": true, "build": true, "run": true, "runs": true, "test": true,
		"sync": true, "query": true, "connect": true, "connects": true, "provides": true, "enables": true,
		"helps": true, "allows": true, "using": true, "supports": true, "official": true, "general": true,
		"git": true, "github": true, "commands": true, "issues": true, "locally": true, "remotely": true,
		"workflow": true, "workflows": true, "creates": true, "generates": true, "extracts": true, "tracks": true,
		"monitors": true, "deploys": true, "integrates": true, "automates": true, "fetches": true, "sends": true,
	}
	enHits, nonEnHits := 0, 0
	for _, w := range words {
		if nonEnglishMarkers[w] {
			nonEnHits++
		}
		if englishMarkers[w] {
			enHits++
		}
	}
	if nonEnHits >= 2 && nonEnHits > enHits {
		return false
	}
	return enHits >= 1
}

func sha256Text(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
