package marketplace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/polarisagi/polaris/configs"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// BuiltinTaxonomyVersion 正式单源词表版本号（configs/extensions/taxonomy.yaml）。
const BuiltinTaxonomyVersion = 2

// TaxonomyFacetDef 单个分类维度的约束定义。
type TaxonomyFacetDef struct {
	En       string `yaml:"en" json:"en"`
	Zh       string `yaml:"zh" json:"zh"`
	Required bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Max      int    `yaml:"max" json:"max"`
}

// TaxonomyPurposeFacets 用途关联的受控维度取值。
// 注意：按 CONTRACT §2，仅 topic 与具体 life（排除 work-career）参与普通用途计算；
// department 与 industry 保留供高级筛选与维护者建议，不参与普通用途计算。
type TaxonomyPurposeFacets struct {
	Topic      []string `yaml:"topic" json:"topic"`
	Department []string `yaml:"department" json:"department"`
	Industry   []string `yaml:"industry" json:"industry"`
	Life       []string `yaml:"life" json:"life"`
}

// TaxonomyPurpose 面向用户任务的用途入口定义。
type TaxonomyPurpose struct {
	ID          string                `yaml:"id" json:"id"`
	Zh          string                `yaml:"zh" json:"zh"`
	En          string                `yaml:"en" json:"en"`
	Facets      TaxonomyPurposeFacets `yaml:"facets" json:"facets"`
	TagSynonyms []string              `yaml:"tag_synonyms" json:"tag_synonyms"`
}

// Taxonomy 正式单源词表（SSoT：configs/extensions/taxonomy.yaml）。
type Taxonomy struct {
	Version     int                                `yaml:"version" json:"version"`
	Facets      map[string]TaxonomyFacetDef        `yaml:"facets" json:"facets"`
	Values      map[string]map[string]OverlayLabel `yaml:"values" json:"values"`
	UpstreamMap map[string]map[string]string       `yaml:"upstream_map" json:"upstream_map"`
	Purposes    []TaxonomyPurpose                  `yaml:"purposes" json:"purposes"`
}

// BuiltinTaxonomyRaw 返回编译期嵌入的 configs/extensions/taxonomy.yaml 原始字节。
func BuiltinTaxonomyRaw() ([]byte, error) {
	raw, err := configs.FS.ReadFile("extensions/taxonomy.yaml")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "marketplace: read embedded taxonomy.yaml", err)
	}
	return raw, nil
}

// BuiltinTaxonomySHA256 返回嵌入正式词表的 SHA-256 十六进制摘要。
func BuiltinTaxonomySHA256() string {
	raw, err := BuiltinTaxonomyRaw()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// GetBuiltinTaxonomy 读取并严格校验编译期嵌入的正式单源词表。
func GetBuiltinTaxonomy() (*Taxonomy, error) {
	raw, err := BuiltinTaxonomyRaw()
	if err != nil {
		return nil, err
	}
	return ParseTaxonomyYAML(raw)
}

// ParseTaxonomyYAML 解析并严格校验 taxonomy.yaml：拒绝重复键、未知 ID、越界上限、无效映射和缺失双语标签。
func ParseTaxonomyYAML(raw []byte) (*Taxonomy, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, "marketplace: decode taxonomy yaml", err)
	}
	if err := checkUniqueYAMLKeys(&doc, "$"); err != nil {
		return nil, err
	}
	var tax Taxonomy
	if err := yaml.Unmarshal(raw, &tax); err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, "marketplace: unmarshal taxonomy", err)
	}
	if err := ValidateTaxonomy(&tax); err != nil {
		return nil, err
	}
	return &tax, nil
}

// checkUniqueYAMLKeys 递归检查 YAML 映射键唯一性，避免后键静默覆盖前键。
func checkUniqueYAMLKeys(node *yaml.Node, path string) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i].Value
			if seen[k] {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: duplicate yaml key %q at %s", k, path))
			}
			seen[k] = true
			if err := checkUniqueYAMLKeys(node.Content[i+1], path+"."+k); err != nil {
				return err
			}
		}
		return nil
	}
	for i, child := range node.Content {
		childPath := path
		if node.Kind == yaml.SequenceNode {
			childPath = fmt.Sprintf("%s[%d]", path, i)
		}
		if err := checkUniqueYAMLKeys(child, childPath); err != nil {
			return err
		}
	}
	return nil
}

// ValidateTaxonomy 校验单源词表完整性与一致性（CONTRACT §1 / §2）。
func ValidateTaxonomy(tax *Taxonomy) error {
	if tax == nil {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: taxonomy is nil")
	}
	if tax.Version < 1 {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: taxonomy version must be >= 1")
	}
	if err := validateTaxonomyFacetsAndValues(tax); err != nil {
		return err
	}
	if err := validateTaxonomyUpstreamMap(tax); err != nil {
		return err
	}
	if err := validateTaxonomyPurposes(tax); err != nil {
		return err
	}
	return nil
}

func validateTaxonomyFacetsAndValues(tax *Taxonomy) error {
	facets := OverlayFacets()
	for name := range tax.Facets {
		if !slices.Contains(facets, name) {
			return apperr.New(apperr.CodeInvalidInput, "marketplace: unknown taxonomy facet "+name)
		}
	}
	for name := range tax.Values {
		if !slices.Contains(facets, name) {
			return apperr.New(apperr.CodeInvalidInput, "marketplace: unknown taxonomy values facet "+name)
		}
	}
	for _, f := range facets {
		if err := validateSingleFacet(tax, f); err != nil {
			return err
		}
	}
	return nil
}

func validateSingleFacet(tax *Taxonomy, f string) error {
	def, ok := tax.Facets[f]
	if !ok {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: missing facet definition "+f)
	}
	if strings.TrimSpace(def.Zh) == "" || strings.TrimSpace(def.En) == "" {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: facet missing bilingual label "+f)
	}
	if f == "topic" && (!def.Required || def.Max != 3) {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: topic facet must have required=true and max=3")
	}
	if f != "topic" && def.Max != 2 {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: facet "+f+" must have max=2")
	}
	vals := tax.Values[f]
	if len(vals) == 0 {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: facet has no values "+f)
	}
	for id, l := range vals {
		if strings.TrimSpace(id) == "" || strings.TrimSpace(id) != id {
			return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: invalid taxonomy value id %q in %s", id, f))
		}
		if strings.TrimSpace(l.En) == "" || strings.TrimSpace(l.Zh) == "" {
			return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: missing bilingual label for %s:%s", f, id))
		}
	}
	return nil
}

func validateTaxonomyUpstreamMap(tax *Taxonomy) error {
	for rawCat, mapping := range tax.UpstreamMap {
		if strings.TrimSpace(rawCat) == "" || len(mapping) == 0 {
			return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: invalid upstream_map entry %q", rawCat))
		}
		for facet, id := range mapping {
			vals, ok := tax.Values[facet]
			if !ok {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: upstream_map %q references unknown facet %q", rawCat, facet))
			}
			if _, ok := vals[id]; !ok {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: upstream_map %q references unknown id %s:%s", rawCat, facet, id))
			}
		}
	}
	return nil
}

func validateTaxonomyPurposes(tax *Taxonomy) error {
	if tax.Version >= 2 && len(tax.Purposes) == 0 {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: v2 taxonomy must define purposes")
	}
	seenPurpose := make(map[string]bool, len(tax.Purposes))
	for _, p := range tax.Purposes {
		if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Zh) == "" || strings.TrimSpace(p.En) == "" {
			return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: purpose missing id or bilingual label: %+v", p))
		}
		if seenPurpose[p.ID] {
			return apperr.New(apperr.CodeInvalidInput, "marketplace: duplicate purpose id "+p.ID)
		}
		seenPurpose[p.ID] = true
		if err := validatePurposeFacetRefs(tax, p); err != nil {
			return err
		}
		seenSyn := map[string]bool{}
		for _, syn := range p.TagSynonyms {
			norm := normalizeTagToken(syn)
			if norm == "" || norm != strings.TrimSpace(strings.ToLower(syn)) {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: invalid tag_synonym %q in purpose %s", syn, p.ID))
			}
			if seenSyn[norm] {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: duplicate tag_synonym %q in purpose %s", syn, p.ID))
			}
			seenSyn[norm] = true
		}
	}
	return nil
}

func validatePurposeFacetRefs(tax *Taxonomy, p TaxonomyPurpose) error {
	pairs := []struct {
		facet string
		ids   []string
	}{
		{"topic", p.Facets.Topic},
		{"department", p.Facets.Department},
		{"industry", p.Facets.Industry},
		{"life", p.Facets.Life},
	}
	for _, pair := range pairs {
		seen := map[string]bool{}
		for _, id := range pair.ids {
			if pair.facet == "life" && id == "work-career" {
				return apperr.New(apperr.CodeInvalidInput, "marketplace: life:work-career must not be mapped to purpose "+p.ID)
			}
			if _, ok := tax.Values[pair.facet][id]; !ok {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: purpose %s references unknown %s:%s", p.ID, pair.facet, id))
			}
			if seen[id] {
				return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("marketplace: purpose %s has duplicate %s:%s", p.ID, pair.facet, id))
			}
			seen[id] = true
		}
	}
	return nil
}

// ToOverlayTaxonomy 导出兼容旧严格解析器的 {version, values} 结构（不含 purposes）。
func (t *Taxonomy) ToOverlayTaxonomy() OverlayTaxonomy {
	out := OverlayTaxonomy{
		Version: t.Version,
		Values:  make(map[string]map[string]OverlayLabel, len(t.Values)),
	}
	for _, f := range OverlayFacets() {
		out.Values[f] = make(map[string]OverlayLabel, len(t.Values[f]))
		for id, l := range t.Values[f] {
			out.Values[f][id] = l
		}
	}
	return out
}

// BuiltinOverlayTaxonomyJSON 返回本地正式词表的兼容 JSON（供目录 API 与离线降级使用）。
func BuiltinOverlayTaxonomyJSON() json.RawMessage {
	tax, err := GetBuiltinTaxonomy()
	if err != nil {
		return nil
	}
	b, err := json.Marshal(tax.ToOverlayTaxonomy())
	if err != nil {
		return nil
	}
	return json.RawMessage(b)
}

// FacetMax 返回指定维度的条目上限。
func (t *Taxonomy) FacetMax(facet string) int {
	if t != nil {
		if def, ok := t.Facets[facet]; ok && def.Max > 0 {
			return def.Max
		}
	}
	return overlayFacetMax(facet)
}

// FilterFacet 按本地正式词表清洗单个维度的取值：去重、忽略未知 ID、按上限截断。
func (t *Taxonomy) FilterFacet(facet string, vals []string) []string {
	if t == nil || len(vals) == 0 {
		return nil
	}
	known := t.Values[facet]
	maxN := t.FacetMax(facet)
	out := make([]string, 0, min(len(vals), maxN))
	seen := make(map[string]bool, maxN)
	for _, raw := range vals {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		if _, ok := known[id]; !ok {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) >= maxN {
			break
		}
	}
	return out
}

// MapUpstreamCategory 按 upstream_map 解析来源显式声明的 category（不猜自由文本）。
func (t *Taxonomy) MapUpstreamCategory(category string) map[string]string {
	if t == nil {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(category))
	if key == "" {
		return nil
	}
	m, ok := t.UpstreamMap[key]
	if !ok {
		return nil
	}
	cp := make(map[string]string, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

// ComputePurposes 按 CONTRACT §2 计算主用途（固定顺序、去重）：
// 1. 仅按有效 topic 与具体 life（排除 work-career）匹配；department/industry 禁止参与普通用途计算。
// 2. 若仍无命中，才用结构化 tags 精确匹配 tag_synonyms（及有效 topic/具体 life ID），忽略大小写与首尾空白。
func (t *Taxonomy) ComputePurposes(topics, life, tags []string) []string {
	if t == nil {
		return nil
	}
	topicLookup, lifeLookup, tagLookup := t.buildPurposeLookups()
	matched := map[string]bool{}
	markMatchedPurposes(matched, topics, topicLookup, "")
	markMatchedPurposes(matched, life, lifeLookup, "work-career")
	if len(matched) == 0 {
		for _, raw := range tags {
			norm := normalizeTagToken(raw)
			if norm == "" || norm == "work-career" {
				continue
			}
			for _, pid := range tagLookup[norm] {
				matched[pid] = true
			}
		}
	}
	var out []string
	for _, p := range t.Purposes {
		if matched[p.ID] {
			out = append(out, p.ID)
		}
	}
	return out
}

func (t *Taxonomy) buildPurposeLookups() (map[string][]string, map[string][]string, map[string][]string) {
	topicLookup := map[string][]string{}
	lifeLookup := map[string][]string{}
	tagLookup := map[string][]string{}
	addLookup := func(m map[string][]string, k, pid string) {
		if !slices.Contains(m[k], pid) {
			m[k] = append(m[k], pid)
		}
	}
	for _, p := range t.Purposes {
		for _, id := range p.Facets.Topic {
			addLookup(topicLookup, id, p.ID)
			addLookup(tagLookup, id, p.ID)
		}
		for _, id := range p.Facets.Life {
			if id == "work-career" {
				continue
			}
			addLookup(lifeLookup, id, p.ID)
			addLookup(tagLookup, id, p.ID)
		}
		for _, syn := range p.TagSynonyms {
			addLookup(tagLookup, normalizeTagToken(syn), p.ID)
		}
	}
	return topicLookup, lifeLookup, tagLookup
}

func markMatchedPurposes(dst map[string]bool, vals []string, lookup map[string][]string, exclude string) {
	for _, raw := range vals {
		id := strings.TrimSpace(raw)
		if id == "" || (exclude != "" && id == exclude) {
			continue
		}
		for _, pid := range lookup[id] {
			dst[pid] = true
		}
	}
}

func normalizeTagToken(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '_' {
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
			continue
		}
		prevDash = r == '-'
		b.WriteRune(r)
	}
	return b.String()
}

// RenderWebTaxonomyJS 由正式单源 configs/extensions/taxonomy.yaml 确定性生成 Web ES 模块。
func RenderWebTaxonomyJS(rawYAML []byte, tax *Taxonomy) (string, error) {
	if err := ValidateTaxonomy(tax); err != nil {
		return "", err
	}
	sum := sha256.Sum256(rawYAML)
	shaHex := hex.EncodeToString(sum[:])

	type jsPurpose struct {
		ID          string                `json:"id"`
		I18nKey     string                `json:"i18nKey"`
		Zh          string                `json:"zh"`
		En          string                `json:"en"`
		Facets      TaxonomyPurposeFacets `json:"facets"`
		TagSynonyms []string              `json:"tagSynonyms"`
	}
	purposes := make([]jsPurpose, 0, len(tax.Purposes))
	for _, p := range tax.Purposes {
		facets := TaxonomyPurposeFacets{
			Topic:      nonNilStrings(p.Facets.Topic),
			Department: nonNilStrings(p.Facets.Department),
			Industry:   nonNilStrings(p.Facets.Industry),
			Life:       nonNilStrings(p.Facets.Life),
		}
		purposes = append(purposes, jsPurpose{
			ID:          p.ID,
			I18nKey:     "plugins_purpose_" + p.ID,
			Zh:          p.Zh,
			En:          p.En,
			Facets:      facets,
			TagSynonyms: nonNilStrings(p.TagSynonyms),
		})
	}

	// 稳定排序输出，确保重复生成逐字节一致。
	orderedFacets := map[string]TaxonomyFacetDef{}
	for _, f := range OverlayFacets() {
		orderedFacets[f] = tax.Facets[f]
	}
	orderedValues := map[string]map[string]OverlayLabel{}
	for _, f := range OverlayFacets() {
		orderedValues[f] = map[string]OverlayLabel{}
		keys := make([]string, 0, len(tax.Values[f]))
		for id := range tax.Values[f] {
			keys = append(keys, id)
		}
		sort.Strings(keys)
		for _, id := range keys {
			orderedValues[f][id] = tax.Values[f][id]
		}
	}

	facetsJSON, err := json.MarshalIndent(orderedFacets, "", "  ")
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "marketplace: marshal js facets", err)
	}
	valuesJSON, err := json.MarshalIndent(orderedValues, "", "  ")
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "marketplace: marshal js values", err)
	}
	upstreamJSON, err := json.MarshalIndent(tax.UpstreamMap, "", "  ")
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "marketplace: marshal js upstream_map", err)
	}
	purposesJSON, err := json.MarshalIndent(purposes, "", "  ")
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "marketplace: marshal js purposes", err)
	}

	var b strings.Builder
	b.WriteString("// Code generated by tools/taxonomy_sync.go from configs/extensions/taxonomy.yaml; DO NOT EDIT.\n")
	b.WriteString("// 唯一可编辑单源：configs/extensions/taxonomy.yaml（ADR-0123 2027-01-01 复核）。\n\n")
	fmt.Fprintf(&b, "export const TAXONOMY_VERSION = %d\n", tax.Version)
	fmt.Fprintf(&b, "export const TAXONOMY_SHA256 = %q\n\n", shaHex)
	b.WriteString("export const TAXONOMY_FACETS = ")
	b.Write(facetsJSON)
	b.WriteString("\n\nexport const TAXONOMY_VALUES = ")
	b.Write(valuesJSON)
	b.WriteString("\n\nexport const LOCAL_TAXONOMY = {\n  version: TAXONOMY_VERSION,\n  values: TAXONOMY_VALUES,\n}\n\n")
	b.WriteString("export const UPSTREAM_CATEGORY_MAP = ")
	b.Write(upstreamJSON)
	b.WriteString("\n\nexport const PURPOSE_DEFS = ")
	b.Write(purposesJSON)
	b.WriteString("\n")
	return b.String(), nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
