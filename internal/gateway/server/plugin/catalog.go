package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// installedInstance 目录条目叠加用的已安装实例信息。
type installedInstance struct {
	Receipt struct {
		Entry    *protocol.RegistryEntry `json:"upstream_entry"`
		Previous json.RawMessage         `json:"previous"`
		Auto     bool                    `json:"auto_update"`
	}

	Status    string
	ErrorMsg  string
	ID        string // extension_instances.id，原地升级接口 POST /v1/plugins/{id}/upgrade 用它定位
	Version   string // installed_version；ADR-0124 之前的安装为空
	CatalogID string
	ExtType   string
	Origin    string
	Name      string
	Publisher string
	TrustTier int
	RuntimeID string
}

// GetInstalledCatalogIDs 返回所有已安装的 catalog_id 到实例信息的映射。
// SSoT：仅查 extension_instances.installed_version——此前读 config.version，而目录安装把 config
// 写成 "{}"，已装版本恒为空，插件页永远看不到「升级」。
func (h *PluginHandler) GetInstalledCatalogIDs(ctx context.Context) map[string]installedInstance {
	installed := map[string]installedInstance{}
	rows, err := h.DB.QueryContext(ctx,
		`SELECT catalog_id, id, installed_version, COALESCE(status,''), COALESCE(error_msg,''), config,
		        COALESCE(ext_type,''), COALESCE(origin,''), COALESCE(name,''),
		        COALESCE(publisher,''), trust_tier, COALESCE(runtime_id,'')
		 FROM extension_instances WHERE catalog_id != ''`)
	if err != nil {
		return installed
	}
	defer rows.Close()
	for rows.Next() {
		var inst installedInstance
		var config string
		if rows.Scan(&inst.CatalogID, &inst.ID, &inst.Version, &inst.Status, &inst.ErrorMsg, &config,
			&inst.ExtType, &inst.Origin, &inst.Name, &inst.Publisher, &inst.TrustTier, &inst.RuntimeID) == nil {
			if strings.Contains(config, `"upstream_entry"`) {
				if err := json.Unmarshal([]byte(config), &inst.Receipt); err != nil {
					inst.Receipt.Entry = nil
					slog.Warn("invalid upstream receipt", "id", inst.ID)
				}
			}
			installed[inst.CatalogID] = inst
		}
	}
	if err := rows.Err(); err != nil {
		// 迭代中途出错会静默少行，表现为已装插件显示成未安装；记录后返回已读部分。
		slog.WarnContext(ctx, "plugin catalog: list installed instances incomplete", "err", err)
	}
	return installed
}

// CatalogFilter 目录过滤条件（按浏览类别和来源范围隔离）。
type CatalogFilter struct {
	View  string
	Scope string // "curated", "registry", "all", ""
}

// matchScopeFilter 判断目录条目是否符合来源范围过滤。
// 内置官方 MCP Registry 未安装旧缓存从本地发现集合隔离；已安装实例跨来源保持可达。
func matchScopeFilter(entry protocol.RegistryEntry, scope, builtinRegID string) bool {
	if scope == "registry" {
		return builtinRegID != "" && entry.MarketplaceID == builtinRegID
	}
	if builtinRegID != "" && entry.MarketplaceID == builtinRegID && !entry.Installed {
		return false
	}
	return true
}

// matchViewFilter 判断目录条目是否符合视图类别过滤。
func matchViewFilter(entry protocol.RegistryEntry, view string) bool {
	switch view {
	case "workbench", "expert":
		return slices.Contains(entry.BrowseKinds, view)
	case "connector":
		return slices.Contains(entry.BrowseKinds, "connector") || entry.Type == "mcp"
	case "plugin":
		return slices.Contains(entry.BrowseKinds, "plugin") || (len(entry.BrowseKinds) == 0 && entry.Type == "plugin")
	case "skill":
		return slices.Contains(entry.BrowseKinds, "skill") || entry.Type == "skill"
	default:
		return true
	}
}

// matchCatalogFilter 判断目录条目是否匹配指定的视图与来源范围。
func matchCatalogFilter(entry protocol.RegistryEntry, filter CatalogFilter, builtinRegID string) bool {
	return matchScopeFilter(entry, filter.Scope, builtinRegID) && matchViewFilter(entry, filter.View)
}

func matchCustomView(extType, view string) bool {
	switch view {
	case "workbench", "expert":
		return false
	case "connector":
		return extType == "mcp"
	case "plugin":
		return extType == "plugin"
	case "skill":
		return extType == "skill"
	default:
		return true
	}
}

func parseCustomEntryConfig(configJSON string, e *protocol.RegistryEntry) {
	var cfg map[string]any
	if json.Unmarshal([]byte(configJSON), &cfg) != nil {
		return
	}
	if v, ok := cfg["url"].(string); ok {
		e.URL = v
	}
	if v, ok := cfg["command"].(string); ok {
		e.Command = v
	}
	if v, ok := cfg["description"].(string); ok && e.Description == "" {
		e.Description = strings.TrimSpace(v)
	}
	if v, ok := cfg["display_name"].(string); ok && e.DisplayName == "" {
		e.DisplayName = strings.TrimSpace(v)
	}
	appendConfigStringTags(&e.Tags, cfg["tags"])
	appendConfigStringTags(&e.Tags, cfg["keywords"])
	if v, ok := cfg["category"].(string); ok && strings.TrimSpace(v) != "" {
		appendUniqueTag(&e.Tags, strings.TrimSpace(v))
	}
}

func appendConfigStringTags(dst *[]string, raw any) {
	items, ok := raw.([]any)
	if !ok {
		return
	}
	for _, item := range items {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			appendUniqueTag(dst, strings.TrimSpace(s))
		}
	}
}

func appendUniqueTag(dst *[]string, tag string) {
	if tag == "" || slices.Contains(*dst, tag) {
		return
	}
	*dst = append(*dst, tag)
}

type customEntryRow struct {
	entry     protocol.RegistryEntry
	runtimeID string
}

// AppendCustomCatalogs 追加用户自建扩展（origin=user）到目录列表。
// 先读完 extension_instances 并关闭结果集，再按需补充 plugins/skills 显式元数据（R1.16）。
func (h *PluginHandler) AppendCustomCatalogs(ctx context.Context, result []protocol.RegistryEntry, _ map[string]installedInstance, filter CatalogFilter) []protocol.RegistryEntry {
	if filter.Scope == "registry" {
		return result
	}

	rows, err := h.DB.QueryContext(ctx,
		`SELECT id, ext_type, name, publisher, trust_tier, config,
		        COALESCE(runtime_id,''), COALESCE(installed_version,''), COALESCE(status,'')
		 FROM extension_instances
		 WHERE origin = 'user' AND status = 'installed'`)
	if err != nil {
		return result
	}

	var items []customEntryRow
	for rows.Next() {
		var item customEntryRow
		var configJSON string
		if err := rows.Scan(&item.entry.ID, &item.entry.Type, &item.entry.Name, &item.entry.Publisher,
			&item.entry.TrustTier, &configJSON, &item.runtimeID, &item.entry.InstalledVersion, &item.entry.InstallStatus); err != nil {
			continue
		}
		if !matchCustomView(item.entry.Type, filter.View) {
			continue
		}
		item.entry.Installed = true
		item.entry.InstanceID = item.entry.ID
		item.entry.MarketplaceID = "user"
		switch item.entry.Type {
		case "mcp":
			item.entry.BrowseKinds = []string{"connector"}
		case "skill":
			item.entry.BrowseKinds = []string{"skill"}
		default:
			item.entry.BrowseKinds = []string{"plugin"}
		}
		parseCustomEntryConfig(configJSON, &item.entry)
		item.entry.MarketplaceSortOrder = 1000 // 用户自定义的扩展放到同类状态的最后
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		slog.WarnContext(ctx, "plugin catalog: list custom extensions incomplete", "err", err)
	}
	rows.Close()

	for i := range items {
		h.enrichCustomEntryMetadata(ctx, &items[i].entry, items[i].runtimeID)
		result = append(result, items[i].entry)
	}
	return result
}

func (h *PluginHandler) enrichCustomEntryMetadata(ctx context.Context, e *protocol.RegistryEntry, runtimeID string) {
	if runtimeID == "" {
		return
	}
	switch e.Type {
	case "plugin":
		var displayName, desc, manifest string
		if err := h.DB.QueryRowContext(ctx,
			`SELECT COALESCE(display_name,''), COALESCE(description,''), COALESCE(manifest,'') FROM plugins WHERE id = ?`,
			runtimeID).Scan(&displayName, &desc, &manifest); err == nil {
			if e.DisplayName == "" {
				e.DisplayName = strings.TrimSpace(displayName)
			}
			if e.Description == "" {
				e.Description = strings.TrimSpace(desc)
			}
			extractPluginManifestTags(manifest, &e.Tags)
		}
	case "skill":
		var displayName, desc, specJSON string
		if err := h.DB.QueryRowContext(ctx,
			`SELECT COALESCE(display_name,''), COALESCE(description,''), COALESCE(spec,'') FROM skills WHERE name = ?`,
			runtimeID).Scan(&displayName, &desc, &specJSON); err == nil {
			if e.DisplayName == "" {
				e.DisplayName = strings.TrimSpace(displayName)
			}
			if e.Description == "" {
				e.Description = strings.TrimSpace(desc)
			}
			extractSkillSpecTags(specJSON, &e.Tags)
		}
	}
}

func extractPluginManifestTags(manifestJSON string, dst *[]string) {
	if manifestJSON == "" {
		return
	}
	var m struct {
		Category  string   `json:"category"`
		Keywords  []string `json:"keywords"`
		Tags      []string `json:"tags"`
		Interface struct {
			Category string `json:"category"`
		} `json:"interface"`
	}
	if json.Unmarshal([]byte(manifestJSON), &m) != nil {
		return
	}
	appendUniqueTag(dst, strings.TrimSpace(m.Category))
	appendUniqueTag(dst, strings.TrimSpace(m.Interface.Category))
	for _, kw := range m.Keywords {
		appendUniqueTag(dst, strings.TrimSpace(kw))
	}
	for _, tag := range m.Tags {
		appendUniqueTag(dst, strings.TrimSpace(tag))
	}
}

func extractSkillSpecTags(specJSON string, dst *[]string) {
	if specJSON == "" {
		return
	}
	var spec struct {
		Metadata map[string]string `json:"metadata"`
	}
	if json.Unmarshal([]byte(specJSON), &spec) != nil {
		return
	}
	for _, key := range []string{"category", "tags", "keywords", "topic"} {
		raw := strings.TrimSpace(spec.Metadata[key])
		if raw == "" {
			continue
		}
		for _, part := range strings.Split(raw, ",") {
			appendUniqueTag(dst, strings.TrimSpace(part))
		}
	}
}

// getDisabledMarketplaceIDs 查询所有显式停用的市场 ID。
func (h *PluginHandler) getDisabledMarketplaceIDs(ctx context.Context) map[string]bool {
	disabled := make(map[string]bool)
	rows, err := h.DB.QueryContext(ctx, `SELECT id FROM plugin_marketplaces WHERE enabled = 0`)
	if err != nil {
		return disabled
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			disabled[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		slog.WarnContext(ctx, "plugin catalog: list disabled marketplaces incomplete", "err", err)
	}
	return disabled
}

func inferBrowseKinds(entry protocol.RegistryEntry, mpID string) []string {
	if entry.Workbench != nil {
		if len(entry.Experts) > 0 {
			return []string{"workbench", "expert"}
		}
		return []string{"workbench"}
	}
	if len(entry.Experts) > 0 {
		kinds := []string{"expert"}
		for _, kind := range entry.BrowseKinds {
			if kind == "skill" || kind == "connector" || kind == "plugin" {
				kinds = append(kinds, kind)
			}
		}
		return kinds
	}
	return legacyBrowseKinds(entry, mpID)
}

func legacyBrowseKinds(entry protocol.RegistryEntry, mpID string) []string {
	// 旧版同步曾将官方绝对路径全部回退为普通插件，按原始来源排除专用目录。
	if mpID == "polarisagi/polaris-official" && len(entry.Entry) > 0 {
		var pkg pluginspec.MarketplaceEntry
		if json.Unmarshal(entry.Entry, &pkg) == nil {
			dir := filepath.Base(filepath.Dir(filepath.Clean(pkg.Source.Path)))
			if slices.Contains([]string{"agents", "experts", "teams", "workbenches"}, dir) {
				return nil
			}
		}
	}
	if len(entry.BrowseKinds) > 0 {
		// 旧快照可能混有已下线的浏览类别，保留仍可展示的部分。
		return slices.DeleteFunc(entry.BrowseKinds, func(kind string) bool {
			return kind != "plugin" && kind != "connector" && kind != "skill"
		})
	}
	if mpID == marketplace.BuiltinMCPRegistryID || entry.Type == "mcp" {
		return []string{"connector"}
	}
	if entry.Type == "skill" {
		return []string{"skill"}
	}
	if mpID == "polarisagi/polaris-official" && strings.Contains(entry.ID, "polaris-mcp-") {
		return []string{"connector"}
	}
	return []string{"plugin"}
}

func resolveInstalledMatches(entry protocol.RegistryEntry, installed map[string]installedInstance) []installedInstance {
	matches := make([]installedInstance, 0, 1+len(entry.LegacyCatalogIDs))
	if current, found := installed[entry.ID]; found {
		matches = append(matches, current)
	}
	for _, legacyID := range entry.LegacyCatalogIDs {
		if legacy, found := installed[legacyID]; found {
			matches = append(matches, legacy)
		}
	}
	return matches
}

func applyInstalledMetadata(entry *protocol.RegistryEntry, matches []installedInstance) {
	if len(matches) == 0 {
		entry.Installed = false
		return
	}
	inst := matches[0]
	for _, candidate := range matches {
		if slices.Contains(entry.LegacyCatalogIDs, candidate.CatalogID) {
			inst = candidate
			break
		}
	}
	entry.Installed = true
	entry.InstallStatus = inst.Status
	entry.InstallError = inst.ErrorMsg
	entry.InstanceID = inst.ID
	entry.InstalledVersion = inst.Version
	entry.UpdateAvailable = entry.Version != "" && inst.Version != entry.Version
	if old := inst.Receipt.Entry; old != nil {
		entry.InstalledPin = old.SourcePin
		entry.InstalledSource = old.Upstream
		entry.CanRollback = len(inst.Receipt.Previous) > 0
		entry.AutoUpdate = inst.Receipt.Auto
		entry.UpdateAvailable = !entry.Delisted && entry.SourcePin != old.SourcePin
	}
	if len(entry.Upstream) > 0 && (inst.Status == "failed" || inst.Status == "error") {
		entry.Installed = false
		entry.UpdateAvailable = false
		return
	}
	entry.SourceConflict = len(matches) > 1 || (len(entry.Upstream) > 0) != (inst.Receipt.Entry != nil)
	if entry.SourceConflict {
		for _, candidate := range matches {
			entry.ConflictInstanceIDs = append(entry.ConflictInstanceIDs, candidate.ID)
		}
	}
}

// AppendCachedCatalogs 追加市场同步缓存条目，叠加安装状态，并按视图与来源范围过滤。
// 对内置官方 MCP Registry 的未安装旧缓存，在反序列化之前用参数化 SQL 排除，避免无谓解析数千条旧记录。
func (h *PluginHandler) AppendCachedCatalogs(ctx context.Context, result []protocol.RegistryEntry, installed map[string]installedInstance, filter CatalogFilter) []protocol.RegistryEntry {
	unlisted := installedUpstreams(installed)
	seenInstalled := make(map[string]bool, len(installed))
	disabledMPs := h.getDisabledMarketplaceIDs(ctx)

	builtinRegID := ""
	if mp, ok := h.loadBuiltinRegistryMarketplace(ctx); ok {
		builtinRegID = mp.ID
	}

	rows, err := h.queryCachedCatalogRows(ctx, builtinRegID)
	if err != nil {
		return result
	}
	defer rows.Close()

	for rows.Next() {
		var mpID string
		var payload string
		var sortOrder int
		if err := rows.Scan(&mpID, &payload, &sortOrder); err != nil {
			continue
		}
		var entry protocol.RegistryEntry
		if err := json.Unmarshal([]byte(payload), &entry); err != nil {
			continue
		}
		entry.MarketplaceID = mpID

		matches := resolveInstalledMatches(entry, installed)
		for _, m := range matches {
			seenInstalled[m.CatalogID] = true
		}
		if len(matches) > 0 {
			delete(unlisted, entry.ID)
		}
		isInstalled := len(matches) > 0

		// 已禁用市场的未安装条目不得继续混入默认发现页；已安装扩展仍可管理。
		if !isInstalled && disabledMPs[mpID] {
			continue
		}

		entry.BrowseKinds = inferBrowseKinds(entry, mpID)
		if len(entry.BrowseKinds) == 0 {
			continue
		}

		applyInstalledMetadata(&entry, matches)
		if !matchCatalogFilter(entry, filter, builtinRegID) {
			continue
		}

		entry.MarketplaceSortOrder = sortOrder
		result = append(result, entry)
	}
	if err := rows.Err(); err != nil {
		slog.WarnContext(ctx, "plugin catalog: list cached catalog incomplete", "err", err)
	}
	return appendFallbackInstalledEntries(result, unlisted, installed, seenInstalled, filter, builtinRegID)
}

func appendFallbackInstalledEntries(
	result []protocol.RegistryEntry,
	unlisted map[string]installedInstance,
	installed map[string]installedInstance,
	seenInstalled map[string]bool,
	filter CatalogFilter,
	builtinRegID string,
) []protocol.RegistryEntry {
	for _, inst := range unlisted {
		seenInstalled[inst.CatalogID] = true
		e := *inst.Receipt.Entry
		e.Delisted = true
		applyInstalledMetadata(&e, []installedInstance{inst})
		if matchCatalogFilter(e, filter, builtinRegID) {
			result = append(result, e)
		}
	}
	// 兜底保留无 catalog 快照也无 upstream 回执的既有已安装市场实例（如外部按需 Registry 旧装实例），
	// 确保离线或缓存缺失时仍可管理/卸载，且对按需搜索源不误标为已下架。
	for catalogID, inst := range installed {
		if seenInstalled[catalogID] || inst.Origin == "user" {
			continue
		}
		e := synthesizeInstalledEntry(inst, builtinRegID)
		if matchCatalogFilter(e, filter, builtinRegID) {
			result = append(result, e)
		}
	}
	return result
}

func (h *PluginHandler) queryCachedCatalogRows(ctx context.Context, builtinRegID string) (*sql.Rows, error) {
	if builtinRegID != "" {
		rows, err := h.DB.QueryContext(ctx, `
			SELECT c.marketplace_id, c.payload, COALESCE(m.sort_order, 999)
			FROM extension_catalog c
			LEFT JOIN plugin_marketplaces m ON c.marketplace_id = m.id
			WHERE NOT (
				c.marketplace_id = ?
				AND NOT EXISTS (
					SELECT 1 FROM extension_instances i WHERE i.catalog_id = c.id
				)
			)`, builtinRegID)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "plugin catalog: query filtered cached rows", err)
		}
		return rows, nil
	}
	rows, err := h.DB.QueryContext(ctx, `
		SELECT c.marketplace_id, c.payload, COALESCE(m.sort_order, 999)
		FROM extension_catalog c
		LEFT JOIN plugin_marketplaces m ON c.marketplace_id = m.id`)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "plugin catalog: query cached rows", err)
	}
	return rows, nil
}

func synthesizeInstalledEntry(inst installedInstance, builtinRegID string) protocol.RegistryEntry {
	mpID := inferMarketplaceIDFromCatalogID(inst.CatalogID, builtinRegID)
	entry := protocol.RegistryEntry{
		ID:            inst.CatalogID,
		MarketplaceID: mpID,
		Type:          firstNonEmptyStr(inst.ExtType, "mcp"),
		Name:          firstNonEmptyStr(inst.Name, inst.CatalogID),
		Publisher:     inst.Publisher,
		TrustTier:     inst.TrustTier,
		Version:       inst.Version,
	}
	entry.BrowseKinds = inferBrowseKinds(entry, mpID)
	applyInstalledMetadata(&entry, []installedInstance{inst})
	entry.MarketplaceSortOrder = 900
	return entry
}

func inferMarketplaceIDFromCatalogID(catalogID, builtinRegID string) string {
	if builtinRegID != "" && strings.HasPrefix(catalogID, builtinRegID+"/") {
		return builtinRegID
	}
	if marketplace.IsBuiltinMCPRegistryCatalogID(catalogID) {
		return marketplace.BuiltinMCPRegistryID
	}
	parts := strings.Split(catalogID, "/")
	if len(parts) >= 3 {
		return parts[0] + "/" + parts[1]
	}
	if len(parts) == 2 {
		return parts[0]
	}
	return ""
}

func installedUpstreams(installed map[string]installedInstance) map[string]installedInstance {
	unlisted := map[string]installedInstance{}
	for id, inst := range installed {
		if inst.Receipt.Entry != nil && inst.Receipt.Entry.ID == id {
			unlisted[id] = inst
		}
	}
	return unlisted
}
