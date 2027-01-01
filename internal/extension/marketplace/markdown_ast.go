package marketplace

import (
	"strings"
	"unicode"
)

type mdBlockKind int

const (
	mdBlockParagraph mdBlockKind = iota
	mdBlockHeading
	mdBlockCode
	mdBlockQuote
	mdBlockTable
	mdBlockList
	mdBlockHTML
	mdBlockThematicBreak
	mdBlockLinkDef
)

type mdBlock struct {
	kind  mdBlockKind
	lines []string
}

type mdInlineKind int

const (
	mdInlineText mdInlineKind = iota
	mdInlineCode
	mdInlineLink
	mdInlineImage
)

type mdInline struct {
	kind     mdInlineKind
	text     string
	url      string
	children []mdInline
}

func parseMarkdownBlocks(src string) []mdBlock {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	src = strings.TrimPrefix(src, "\uFEFF")
	lines := strings.Split(src, "\n")

	i := skipFrontMatter(lines)
	var blocks []mdBlock
	for i < len(lines) {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		blk, next := consumeNextBlock(lines, i)
		blocks = append(blocks, blk)
		i = next
	}
	return blocks
}

func skipFrontMatter(lines []string) int {
	if len(lines) == 0 {
		return 0
	}
	delim := strings.TrimSpace(lines[0])
	if delim != "---" && delim != "+++" {
		return 0
	}
	for j := 1; j < len(lines); j++ {
		if strings.TrimSpace(lines[j]) == delim {
			return j + 1
		}
	}
	return 0
}

func consumeNextBlock(lines []string, i int) (mdBlock, int) {
	line := lines[i]
	trimmed := strings.TrimSpace(line)
	if fence := openingFence(trimmed); fence != "" {
		return consumeFencedCodeBlock(lines, i, fence)
	}
	if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
		return consumeIndentedCodeBlock(lines, i)
	}
	if isATXHeading(trimmed) {
		return mdBlock{kind: mdBlockHeading, lines: []string{line}}, i + 1
	}
	if isThematicBreak(trimmed) {
		return mdBlock{kind: mdBlockThematicBreak, lines: []string{line}}, i + 1
	}
	if strings.HasPrefix(trimmed, ">") {
		return consumeQuoteBlock(lines, i)
	}
	if isHTMLBlockStart(trimmed) {
		end := consumeHTMLBlock(lines, i)
		return mdBlock{kind: mdBlockHTML, lines: lines[i:end]}, end
	}
	if isLinkRefDef(trimmed) {
		return mdBlock{kind: mdBlockLinkDef, lines: []string{line}}, i + 1
	}
	if i+1 < len(lines) && strings.Contains(trimmed, "|") && isTableSeparatorLine(strings.TrimSpace(lines[i+1])) {
		return consumeTableBlock(lines, i)
	}
	if isListLine(trimmed) {
		return consumeListBlock(lines, i)
	}
	return consumeParagraphBlock(lines, i)
}

func consumeFencedCodeBlock(lines []string, start int, fence string) (mdBlock, int) {
	i := start + 1
	for i < len(lines) {
		if isClosingFence(strings.TrimSpace(lines[i]), fence) {
			i++
			break
		}
		i++
	}
	return mdBlock{kind: mdBlockCode, lines: lines[start:i]}, i
}

func consumeIndentedCodeBlock(lines []string, start int) (mdBlock, int) {
	i := start
	for i < len(lines) && (strings.TrimSpace(lines[i]) == "" || strings.HasPrefix(lines[i], "    ") || strings.HasPrefix(lines[i], "\t")) {
		i++
	}
	return mdBlock{kind: mdBlockCode, lines: lines[start:i]}, i
}

func consumeQuoteBlock(lines []string, start int) (mdBlock, int) {
	i := start
	for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
		i++
	}
	return mdBlock{kind: mdBlockQuote, lines: lines[start:i]}, i
}

func consumeTableBlock(lines []string, start int) (mdBlock, int) {
	i := start + 2
	for i < len(lines) && strings.TrimSpace(lines[i]) != "" && strings.Contains(lines[i], "|") {
		i++
	}
	return mdBlock{kind: mdBlockTable, lines: lines[start:i]}, i
}

func consumeListBlock(lines []string, start int) (mdBlock, int) {
	i := start + 1
	for i < len(lines) {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			break
		}
		if isListLine(t) || strings.HasPrefix(lines[i], "  ") || strings.HasPrefix(lines[i], "\t") {
			i++
			continue
		}
		break
	}
	return mdBlock{kind: mdBlockList, lines: lines[start:i]}, i
}

func consumeParagraphBlock(lines []string, start int) (mdBlock, int) {
	i := start
	for i < len(lines) {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			break
		}
		if i > start && isSetextUnderline(t) {
			return mdBlock{kind: mdBlockHeading, lines: lines[start : i+1]}, i + 1
		}
		if i > start && isBlockInterrupt(t) {
			break
		}
		i++
	}
	return mdBlock{kind: mdBlockParagraph, lines: lines[start:i]}, i
}

func isBlockInterrupt(t string) bool {
	return openingFence(t) != "" || isATXHeading(t) || strings.HasPrefix(t, ">") ||
		isListLine(t) || isHTMLBlockStart(t) || isThematicBreak(t)
}

func openingFence(trimmed string) string {
	for _, ch := range []byte{'`', '~'} {
		if len(trimmed) >= 3 && trimmed[0] == ch && trimmed[1] == ch && trimmed[2] == ch {
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			return trimmed[:n]
		}
	}
	return ""
}

func isClosingFence(trimmed, fence string) bool {
	if len(trimmed) < len(fence) {
		return false
	}
	ch := fence[0]
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func isATXHeading(trimmed string) bool {
	n := 0
	for n < len(trimmed) && n < 6 && trimmed[n] == '#' {
		n++
	}
	return n > 0 && (n == len(trimmed) || trimmed[n] == ' ' || trimmed[n] == '\t')
}

func isSetextUnderline(trimmed string) bool {
	if len(trimmed) < 2 {
		return false
	}
	ch := trimmed[0]
	if ch != '=' && ch != '-' {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func isThematicBreak(trimmed string) bool {
	clean := strings.ReplaceAll(trimmed, " ", "")
	if len(clean) < 3 {
		return false
	}
	ch := clean[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] != ch {
			return false
		}
	}
	return true
}

func isHTMLBlockStart(trimmed string) bool {
	if strings.HasPrefix(trimmed, "<!--") {
		return true
	}
	if !strings.HasPrefix(trimmed, "<") || len(trimmed) < 2 {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{
		"<div", "</div", "<p", "</p", "<table", "</table", "<details", "</details",
		"<summary", "</summary", "<img", "<picture", "<source", "<figure", "<h1", "<h2", "<h3", "<h4", "<h5", "<h6",
		"<ul", "<ol", "<li", "<hr", "<br", "<center", "</center", "<section", "<nav", "<header", "<footer", "<a ",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func consumeHTMLBlock(lines []string, start int) int {
	trimmed := strings.TrimSpace(lines[start])
	if strings.HasPrefix(trimmed, "<!--") {
		for i := start; i < len(lines); i++ {
			if strings.Contains(lines[i], "-->") {
				return i + 1
			}
		}
		return len(lines)
	}
	i := start + 1
	for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
		i++
	}
	return i
}

func isLinkRefDef(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "[") {
		return false
	}
	idx := strings.Index(trimmed, "]:")
	return idx > 1
}

func isTableSeparatorLine(trimmed string) bool {
	if !strings.Contains(trimmed, "-") {
		return false
	}
	for _, r := range trimmed {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

func isListLine(trimmed string) bool {
	if len(trimmed) >= 2 && (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && (trimmed[1] == ' ' || trimmed[1] == '\t') {
		return true
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && (trimmed[i+1] == ' ' || trimmed[i+1] == '\t')
}

// parseMarkdownInlines 解析段落内行内元素（图片、链接、徽章链接、行内代码、强调与纯文本）。
func parseMarkdownInlines(s string) []mdInline {
	var nodes []mdInline
	var buf strings.Builder
	flushText := func() {
		if buf.Len() > 0 {
			nodes = append(nodes, mdInline{kind: mdInlineText, text: buf.String()})
			buf.Reset()
		}
	}

	i := 0
	for i < len(s) {
		if s[i] == '\\' && i+1 < len(s) {
			buf.WriteByte(s[i+1])
			i += 2
			continue
		}
		if node, next, emit, ok := tryParseInlineToken(s, i); ok {
			flushText()
			if emit {
				nodes = append(nodes, node)
			}
			i = next
			continue
		}
		buf.WriteByte(s[i])
		i++
	}
	flushText()
	return nodes
}

func tryParseInlineToken(s string, i int) (mdInline, int, bool, bool) {
	switch s[i] {
	case '`':
		return parseInlineCodeToken(s, i)
	case '!':
		if i+1 < len(s) && s[i+1] == '[' {
			if node, next, ok := parseBracketedInline(s, i+1, true); ok {
				return node, next, true, true
			}
		}
	case '[':
		if node, next, ok := parseBracketedInline(s, i, false); ok {
			return node, next, true, true
		}
	case '<':
		return parseAngleInlineToken(s, i)
	}
	return mdInline{}, 0, false, false
}

func parseInlineCodeToken(s string, i int) (mdInline, int, bool, bool) {
	endTicks := i
	for endTicks < len(s) && s[endTicks] == '`' {
		endTicks++
	}
	delim := s[i:endTicks]
	closeIdx := strings.Index(s[endTicks:], delim)
	if closeIdx < 0 {
		return mdInline{}, 0, false, false
	}
	return mdInline{kind: mdInlineCode, text: strings.TrimSpace(s[endTicks : endTicks+closeIdx])}, endTicks + closeIdx + len(delim), true, true
}

func parseAngleInlineToken(s string, i int) (mdInline, int, bool, bool) {
	end := strings.IndexByte(s[i:], '>')
	if end <= 1 {
		return mdInline{}, 0, false, false
	}
	inner := s[i+1 : i+end]
	if strings.HasPrefix(inner, "http://") || strings.HasPrefix(inner, "https://") {
		return mdInline{kind: mdInlineLink, text: inner, url: inner}, i + end + 1, true, true
	}
	if looksLikeHTMLTag(inner) {
		return mdInline{}, i + end + 1, false, true
	}
	return mdInline{}, 0, false, false
}

func parseBracketedInline(s string, openBracket int, isImage bool) (mdInline, int, bool) {
	depth := 0
	closeBracket := -1
	for i := openBracket; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				closeBracket = i
				break
			}
		}
	}
	if closeBracket < 0 || closeBracket+1 >= len(s) {
		return mdInline{}, 0, false
	}
	inner := s[openBracket+1 : closeBracket]
	next := closeBracket + 1
	var targetURL string
	switch s[next] {
	case '(':
		closeParen := findMatchingParen(s, next)
		if closeParen < 0 {
			return mdInline{}, 0, false
		}
		targetURL = strings.TrimSpace(s[next+1 : closeParen])
		next = closeParen + 1
	case '[':
		closeRef := strings.IndexByte(s[next+1:], ']')
		if closeRef < 0 {
			return mdInline{}, 0, false
		}
		targetURL = strings.TrimSpace(s[next+1 : next+1+closeRef])
		next = next + 1 + closeRef + 1
	default:
		return mdInline{}, 0, false
	}
	if isImage {
		return mdInline{kind: mdInlineImage, text: inner, url: targetURL}, next, true
	}
	children := parseMarkdownInlines(inner)
	return mdInline{kind: mdInlineLink, text: inner, url: targetURL, children: children}, next, true
}

func findMatchingParen(s string, openParen int) int {
	depth := 0
	for i := openParen; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func looksLikeHTMLTag(inner string) bool {
	if inner == "" {
		return false
	}
	first := inner[0]
	return first == '/' || first == '!' || (first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z')
}

func isImageOnlyLink(node mdInline) bool {
	if node.kind != mdInlineLink {
		return false
	}
	hasImage := false
	for _, ch := range node.children {
		switch ch.kind {
		case mdInlineImage:
			hasImage = true
		case mdInlineText:
			if strings.TrimSpace(ch.text) != "" {
				return false
			}
		default:
			return false
		}
	}
	return hasImage
}

func isSkippableParagraphInlines(nodes []mdInline) bool {
	nonLinkWordRunes := 0
	linkCount := 0
	langLinkCount := 0
	for _, n := range nodes {
		switch n.kind {
		case mdInlineImage:
			continue
		case mdInlineLink:
			if isImageOnlyLink(n) {
				continue
			}
			linkCount++
			if isLanguageSwitchLink(n) {
				langLinkCount++
			}
		case mdInlineCode:
			nonLinkWordRunes += countWordRunes(n.text)
		case mdInlineText:
			cleaned := stripInlineEmphasis(n.text)
			nonLinkWordRunes += countWordRunes(cleaned)
		}
	}
	// 全是图片/徽章或空段落
	if nonLinkWordRunes == 0 && linkCount == 0 {
		return true
	}
	// 语言切换条（如 `[English](README.md) | [简体中文](README_zh.md)`）
	if langLinkCount > 0 && nonLinkWordRunes <= 6 {
		return true
	}
	// 纯链接 / 导航目录段（链接外无实质文字）
	if linkCount > 0 && nonLinkWordRunes == 0 {
		return true
	}
	return false
}

func isLanguageSwitchLink(n mdInline) bool {
	label := strings.ToLower(strings.TrimSpace(renderInlinePlainText(n.children)))
	u := strings.ToLower(strings.TrimSpace(n.url))
	if strings.Contains(u, "readme") {
		return true
	}
	switch label {
	case "english", "en", "中文", "简体中文", "繁體中文", "中文文档", "中文说明", "zh", "zh-cn", "日本語", "한국어", "français", "español":
		return true
	}
	return false
}

func renderInlinePlainText(nodes []mdInline) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.kind {
		case mdInlineImage:
			continue
		case mdInlineLink:
			if isImageOnlyLink(n) {
				continue
			}
			text := renderInlinePlainText(n.children)
			if text == "" && !strings.HasPrefix(n.url, "http://") && !strings.HasPrefix(n.url, "https://") {
				text = n.text
			}
			b.WriteString(text)
		case mdInlineCode:
			b.WriteString(n.text)
		case mdInlineText:
			b.WriteString(stripInlineEmphasis(n.text))
		}
	}
	return b.String()
}

func stripInlineEmphasis(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "~~", "")
	// 仅去掉成对的 *word* 强调星号，保留普通文本
	s = strings.ReplaceAll(s, "*", "")
	return s
}

func countWordRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}
