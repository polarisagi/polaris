package marketplace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// EnrichmentPromptVersion 提示词版本号；模板变更时递增以失效旧草稿去重键。
const EnrichmentPromptVersion = "enrich-v1"

const (
	maxEnrichmentExcerptRunes   = 2400
	maxEnrichmentRationaleRunes = 200
	maxEnrichmentDocZhRunes     = 12000
)

// SanitizedEnrichmentInput 经严格脱敏、仅含必要公开元数据的模型输入。
// 严禁包含环境变量、本地路径、凭证、MCP 命令/参数/请求头、源码或整目录内容。
type SanitizedEnrichmentInput struct {
	CatalogID      string   `json:"catalog_id"`
	Name           string   `json:"name"`
	Type           string   `json:"type"`
	Description    string   `json:"description,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	Category       string   `json:"category,omitempty"`
	SourceKind     string   `json:"source_kind"` // readme | skill | reference
	SourceRevision string   `json:"source_revision,omitempty"`
	ReadmeExcerpt  string   `json:"readme_excerpt,omitempty"`
	ContentHash    string   `json:"content_hash"`
}

// LocalRuleSuggestion 零模型成本的本地确定性规则建议结果。
type LocalRuleSuggestion struct {
	Topics      []string `json:"topics"`
	Departments []string `json:"departments"`
	Industries  []string `json:"industries"`
	Life        []string `json:"life"`
	Purposes    []string `json:"purposes"`
	Rationale   string   `json:"rationale"`
	Confidence  string   `json:"confidence"` // high | medium | low | empty
}

// RawEnrichmentMetadata 服务端内部组装的待脱敏原始信息（绝不直接透传给 LLM 或日志）。
type RawEnrichmentMetadata struct {
	CatalogID      string
	Name           string
	Type           string
	Description    string
	Tags           []string
	Category       string
	SourceKind     string
	SourceRevision string
	ReadmeMarkdown string
}

// SanitizeEnrichmentInput 清洗并脱敏扩展公开元数据与选定 README 片段，计算稳定内容哈希。
func SanitizeEnrichmentInput(raw RawEnrichmentMetadata) SanitizedEnrichmentInput {
	kind := strings.TrimSpace(raw.SourceKind)
	if kind != "readme" && kind != "skill" && kind != "reference" {
		if strings.TrimSpace(raw.ReadmeMarkdown) != "" {
			kind = "readme"
		} else {
			kind = "reference"
		}
	}

	tags := make([]string, 0, min(len(raw.Tags), 16))
	seenTag := map[string]bool{}
	for _, t := range raw.Tags {
		cleaned := cleanText(redactSensitiveText(t), 48)
		lower := strings.ToLower(cleaned)
		if cleaned == "" || seenTag[lower] {
			continue
		}
		seenTag[lower] = true
		tags = append(tags, cleaned)
		if len(tags) >= 16 {
			break
		}
	}

	excerpt := ""
	if strings.TrimSpace(raw.ReadmeMarkdown) != "" {
		excerpt = sanitizeReadmeExcerpt(raw.ReadmeMarkdown, maxEnrichmentExcerptRunes)
	}

	in := SanitizedEnrichmentInput{
		CatalogID:      cleanText(raw.CatalogID, overlayMaxIDRunes),
		Name:           cleanText(redactSensitiveText(raw.Name), 100),
		Type:           cleanText(raw.Type, 32),
		Description:    cleanText(redactSensitiveText(raw.Description), 400),
		Tags:           tags,
		Category:       cleanText(redactSensitiveText(raw.Category), 64),
		SourceKind:     kind,
		SourceRevision: cleanText(raw.SourceRevision, 80),
		ReadmeExcerpt:  excerpt,
	}

	payload, _ := json.Marshal(struct {
		Name        string   `json:"name"`
		Type        string   `json:"type"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
		Category    string   `json:"category"`
		SourceKind  string   `json:"source_kind"`
		Excerpt     string   `json:"excerpt"`
	}{
		Name:        in.Name,
		Type:        in.Type,
		Description: in.Description,
		Tags:        in.Tags,
		Category:    in.Category,
		SourceKind:  in.SourceKind,
		Excerpt:     in.ReadmeExcerpt,
	})
	sum := sha256.Sum256(payload)
	in.ContentHash = hex.EncodeToString(sum[:])
	return in
}

// sanitizeReadmeExcerpt 提取安全可读的 README 片段：跳过围栏代码块、环境变量配置段、HTML 块，并脱敏凭证与本机路径。
func sanitizeReadmeExcerpt(markdown string, maxRunes int) string {
	blocks := parseMarkdownBlocks(markdown)
	var parts []string
	skipEnvSection := false
	totalRunes := 0
	for _, blk := range blocks {
		text, skipNext := extractSafeBlockText(blk, skipEnvSection)
		skipEnvSection = skipNext
		if text == "" {
			continue
		}
		parts = append(parts, text)
		totalRunes += utf8.RuneCountInString(text) + 1
		if totalRunes >= maxRunes {
			break
		}
	}
	joined := strings.Join(parts, "\n")
	if utf8.RuneCountInString(joined) <= maxRunes {
		return joined
	}
	return string([]rune(joined)[:maxRunes])
}

func isSensitiveHeading(heading string) bool {
	lower := strings.ToLower(strings.TrimSpace(heading))
	for _, kw := range []string{"environment", "env var", "环境变量", "credential", "secret", "api key", "token"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func extractSafeBlockText(blk mdBlock, skipEnvSection bool) (string, bool) {
	switch blk.kind {
	case mdBlockHeading:
		if isSensitiveHeading(strings.Join(blk.lines, " ")) {
			return "", true
		}
		line := collapseWhitespace(redactSensitiveText(strings.TrimLeft(strings.TrimSpace(blk.lines[0]), "# ")))
		if line == "" {
			return "", false
		}
		return "## " + line, false
	case mdBlockParagraph, mdBlockList:
		if skipEnvSection {
			return "", true
		}
		raw := strings.Join(blk.lines, "\n")
		if looksLikeEnvOrSecretBlock(raw) {
			return "", false
		}
		inlines := parseMarkdownInlines(raw)
		if blk.kind == mdBlockParagraph && isSkippableParagraphInlines(inlines) {
			return "", false
		}
		return collapseWhitespace(redactSensitiveText(renderInlinePlainText(inlines))), false
	default:
		return "", skipEnvSection
	}
}

func looksLikeEnvOrSecretBlock(s string) bool {
	upper := strings.ToUpper(s)
	envMarkers := []string{"_API_KEY", "_SECRET", "_TOKEN", "_PASSWORD", "AUTHORIZATION:", "BEARER ", "EXPORT "}
	hits := 0
	for _, m := range envMarkers {
		if strings.Contains(upper, m) {
			hits++
		}
	}
	return hits >= 2
}

// redactSensitiveText 脱敏凭证、令牌、带账号密码的 URL 与本机绝对路径，防隐私外泄。
func redactSensitiveText(s string) string {
	if s == "" {
		return ""
	}
	// 1. URL 中嵌带账号密码（https://user:pass@host）
	urlCredRe := regexp.MustCompile(`(?i)\b(https?|ftp|postgres|mysql|redis|mongodb)://[^\s/@]+:[^\s/@]+@`)
	s = urlCredRe.ReplaceAllString(s, "${1}://[REDACTED]@")

	// 2. 常见云与 API 密钥/令牌形态
	tokenRe := regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{16,}|AIza[0-9A-Za-z\-_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})\b`)
	s = tokenRe.ReplaceAllString(s, "[REDACTED_TOKEN]")

	// 3. Authorization: Bearer xxx / key=value 形式的敏感赋值
	kvSecretRe := regexp.MustCompile(`(?i)\b(?:bearer\s+[A-Za-z0-9._\-]{8,}|(?:api[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret|secret[_-]?key|password|passwd|private[_-]?key)\s*[:=]\s*["']?[^\s"',;}{]+["']?)`)
	s = kvSecretRe.ReplaceAllString(s, "[REDACTED_SECRET]")

	// 4. 全大写环境变量赋值（如 OPENAI_API_KEY=...）
	envVarRe := regexp.MustCompile(`\b[A-Z][A-Z0-9_]{2,}(?:_KEY|_TOKEN|_SECRET|_PASSWORD|_CREDENTIAL)\s*=\s*[^\s,;]+`)
	s = envVarRe.ReplaceAllString(s, "[REDACTED_ENV]")

	// 5. 本机绝对路径（macOS / Linux / Windows / ~/.polaris）
	unixPathRe := regexp.MustCompile(`(?:~/(?:\.polaris|\.config|\.ssh|\.aws)[^\s"'` + "`" + `]*|/(?:Users|home|var|etc|tmp|private|opt)/[^\s"'` + "`" + `]+)`)
	s = unixPathRe.ReplaceAllString(s, "[REDACTED_PATH]")
	winPathRe := regexp.MustCompile(`[A-Za-z]:\\[^\s"'` + "`" + `]+`)
	s = winPathRe.ReplaceAllString(s, "[REDACTED_PATH]")

	return s
}

// SuggestByLocalRules 零模型成本的本地确定性分类规则：
// 严格使用单源词表（upstream_map、受控 ID 精确匹配、结构化标签与确定性技术关键词），
// 绝不调用模型，证据不足时返回空并标明 confidence="empty"。
func SuggestByLocalRules(tax *Taxonomy, in SanitizedEnrichmentInput) LocalRuleSuggestion {
	if tax == nil {
		var err error
		tax, err = GetBuiltinTaxonomy()
		if err != nil {
			return LocalRuleSuggestion{Confidence: "empty"}
		}
	}

	acc := &localRuleAccumulator{}
	acc.applyUpstreamCategory(tax, in.Category)
	acc.applyStructuredTags(tax, in.Tags)
	acc.applyKeywordRules(in)

	topics := tax.FilterFacet("topic", acc.topics)
	depts := tax.FilterFacet("department", acc.depts)
	inds := tax.FilterFacet("industry", acc.inds)
	life := tax.FilterFacet("life", acc.life)
	purposes := tax.ComputePurposes(topics, life, in.Tags)

	confidence := computeLocalRuleConfidence(topics, life, purposes, len(acc.reasons))
	if confidence == "low" {
		acc.reasons = append(acc.reasons, "由结构化标签同义词推出用途")
	}

	rationale := ""
	if len(acc.reasons) > 0 {
		limit := min(len(acc.reasons), 3)
		rationale = truncateSummary("本地规则："+strings.Join(acc.reasons[:limit], "；"), maxEnrichmentRationaleRunes)
	}
	return LocalRuleSuggestion{
		Topics:      nonNilStrings(topics),
		Departments: nonNilStrings(depts),
		Industries:  nonNilStrings(inds),
		Life:        nonNilStrings(life),
		Purposes:    nonNilStrings(purposes),
		Rationale:   rationale,
		Confidence:  confidence,
	}
}

type localRuleAccumulator struct {
	topics  []string
	depts   []string
	inds    []string
	life    []string
	reasons []string
}

func (a *localRuleAccumulator) add(dst *[]string, id string) {
	if id != "" && !slices.Contains(*dst, id) {
		*dst = append(*dst, id)
	}
}

func (a *localRuleAccumulator) applyUpstreamCategory(tax *Taxonomy, category string) {
	mapped := tax.MapUpstreamCategory(category)
	if len(mapped) == 0 {
		return
	}
	a.add(&a.topics, mapped["topic"])
	a.add(&a.depts, mapped["department"])
	a.add(&a.inds, mapped["industry"])
	a.add(&a.life, mapped["life"])
	a.reasons = append(a.reasons, "匹配来源 category: "+category)
}

func (a *localRuleAccumulator) applyStructuredTags(tax *Taxonomy, tags []string) {
	for _, rawTag := range tags {
		norm := normalizeTagToken(rawTag)
		if norm == "" {
			continue
		}
		if _, ok := tax.Values["topic"][norm]; ok {
			a.add(&a.topics, norm)
			a.reasons = append(a.reasons, "匹配标签 topic:"+norm)
		}
		if _, ok := tax.Values["department"][norm]; ok {
			a.add(&a.depts, norm)
		}
		if _, ok := tax.Values["industry"][norm]; ok {
			a.add(&a.inds, norm)
		}
		if norm != "work-career" {
			if _, ok := tax.Values["life"][norm]; ok {
				a.add(&a.life, norm)
				a.reasons = append(a.reasons, "匹配标签 life:"+norm)
			}
		}
	}
}

func (a *localRuleAccumulator) applyKeywordRules(in SanitizedEnrichmentInput) {
	corpus := strings.ToLower(strings.Join([]string{in.Name, in.Description, strings.Join(in.Tags, " ")}, " "))
	tokenSet := map[string]bool{}
	for _, tok := range splitRuleTokens(corpus) {
		tokenSet[tok] = true
	}
	type kwRule struct {
		keywords []string
		topic    string
		dept     string
		life     string
		label    string
	}
	rules := []kwRule{
		{keywords: []string{"git", "github", "gitlab", "compiler", "linter", "debug", "debugger", "code", "coding", "programming", "ide", "refactor"}, topic: "code", dept: "engineering", label: "代码/开发"},
		{keywords: []string{"pull-request", "pull-requests", "pr-review", "code-review"}, topic: "pull-requests", dept: "engineering", label: "PR 审查"},
		{keywords: []string{"api", "apis", "rest", "graphql", "webhook", "openapi", "swagger", "http"}, topic: "apis", label: "接口/API"},
		{keywords: []string{"docker", "kubernetes", "k8s", "cloud", "aws", "gcp", "azure", "deploy", "deployment", "terraform", "server", "infra", "devops"}, topic: "servers-cloud", dept: "engineering", label: "服务器/云"},
		{keywords: []string{"log", "logs", "logging", "trace", "tracing", "monitoring", "sentry", "observability", "alert"}, topic: "logs-errors", dept: "engineering", label: "日志/监控"},
		{keywords: []string{"database", "databases", "sql", "postgres", "postgresql", "mysql", "sqlite", "mongodb", "redis", "clickhouse", "snowflake", "bigquery", "analytics"}, topic: "databases", dept: "data", label: "数据库"},
		{keywords: []string{"pdf", "docx", "xlsx", "document", "documents", "spreadsheet", "markdown", "file", "files", "drive"}, topic: "files-documents", label: "文件/文档"},
		{keywords: []string{"note", "notes", "notion", "obsidian", "memory", "wiki", "knowledge-base"}, topic: "notes-memory", label: "笔记/记忆"},
		{keywords: []string{"jira", "linear", "ticket", "tickets", "task", "tasks", "todo", "kanban", "issue", "issues"}, topic: "tickets-tasks", label: "工单/任务"},
		{keywords: []string{"email", "gmail", "outlook", "slack", "discord", "telegram", "wechat", "feishu", "lark", "messaging", "chat"}, topic: "email-messages", label: "邮件/消息"},
		{keywords: []string{"workflow", "workflows", "automation", "automate", "cron", "schedule", "zapier", "n8n", "browser"}, topic: "automation-workflows", label: "自动化流程"},
		{keywords: []string{"pipeline", "pipelines", "ci", "cd", "ci-cd", "actions", "jenkins"}, topic: "pipelines-jobs", label: "流水线"},
		{keywords: []string{"llm", "ai", "agent", "agents", "model", "models", "embedding", "rag", "prompt", "prompts"}, topic: "ai-models-agents", label: "AI/智能体"},
		{keywords: []string{"figma", "design", "image", "images", "video", "audio", "canvas", "svg", "slide", "slides", "presentation"}, topic: "designs-media", dept: "design", label: "设计/媒体"},
		{keywords: []string{"arxiv", "paper", "papers", "academic", "citation", "literature", "research"}, topic: "papers-articles", life: "research", label: "论文/研究"},
		{keywords: []string{"docs", "documentation", "reference", "manual", "handbook"}, topic: "reference-docs", label: "参考文档"},
		{keywords: []string{"crm", "salesforce", "hubspot", "lead", "leads", "contact", "contacts"}, topic: "contacts-leads", dept: "sales", label: "客户/CRM"},
		{keywords: []string{"stripe", "invoice", "billing", "payment", "payments", "accounting", "finance", "finances"}, topic: "finances", dept: "finance", label: "财务/支付"},
		{keywords: []string{"travel", "flight", "hotel", "itinerary", "trip", "trips"}, topic: "trips", life: "travel", label: "旅行/行程"},
		{keywords: []string{"recipe", "recipes", "meal", "meals", "cooking", "food"}, topic: "recipes-meals", life: "food", label: "食谱/美食"},
		{keywords: []string{"fitness", "workout", "health", "sleep", "steps"}, topic: "health-exercise-data", life: "health", label: "健康/运动"},
	}
	for _, r := range rules {
		hit := findMatchingKeyword(r.keywords, tokenSet, corpus)
		if hit == "" {
			continue
		}
		a.add(&a.topics, r.topic)
		a.add(&a.depts, r.dept)
		a.add(&a.life, r.life)
		a.reasons = append(a.reasons, "关键词「"+hit+"」→"+r.label)
	}
}

func findMatchingKeyword(keywords []string, tokenSet map[string]bool, corpus string) string {
	for _, kw := range keywords {
		if tokenSet[kw] || (strings.Contains(kw, "-") && strings.Contains(corpus, kw)) {
			return kw
		}
	}
	return ""
}

func computeLocalRuleConfidence(topics, life, purposes []string, reasonCount int) string {
	if len(topics) > 0 || len(life) > 0 {
		if reasonCount >= 2 {
			return "high"
		}
		return "medium"
	}
	if len(purposes) > 0 {
		return "low"
	}
	return "empty"
}

func splitRuleTokens(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}
