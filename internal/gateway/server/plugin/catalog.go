package plugin

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
)

// installedInstance 目录条目叠加用的已安装实例信息。
type installedInstance struct {
	ID        string // extension_instances.id，原地升级接口 POST /v1/plugins/{id}/upgrade 用它定位
	Version   string // installed_version；ADR-0124 之前的安装为空
	CatalogID string
}

// GetInstalledCatalogIDs 返回所有已安装的 catalog_id 到实例信息的映射。
// SSoT：仅查 extension_instances.installed_version——此前读 config.version，而目录安装把 config
// 写成 "{}"，已装版本恒为空，插件页永远看不到「升级」。
func (h *PluginHandler) GetInstalledCatalogIDs(ctx context.Context) map[string]installedInstance {
	installed := map[string]installedInstance{}
	rows, err := h.DB.QueryContext(ctx,
		`SELECT catalog_id, id, installed_version FROM extension_instances WHERE catalog_id != ''`)
	if err != nil {
		return installed
	}
	defer rows.Close()
	for rows.Next() {
		var inst installedInstance
		if rows.Scan(&inst.CatalogID, &inst.ID, &inst.Version) == nil {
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
	View  string // "connector", "plugin", "skill", ""
	Scope string // "curated", "registry", "all", ""
}

// matchScopeFilter 判断目录条目是否符合来源范围过滤。
func matchScopeFilter(entry protocol.RegistryEntry, scope string) bool {
	if scope == "registry" && entry.MarketplaceID != "mcp-registry" {
		return false
	}
	if scope == "curated" && entry.MarketplaceID == "mcp-registry" {
		return false
	}
	return true
}

// matchViewFilter 判断目录条目是否符合视图类别过滤。
func matchViewFilter(entry protocol.RegistryEntry, view string) bool {
	switch view {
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
func matchCatalogFilter(entry protocol.RegistryEntry, filter CatalogFilter) bool {
	return matchScopeFilter(entry, filter.Scope) && matchViewFilter(entry, filter.View)
}

func matchCustomView(extType, view string) bool {
	switch view {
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
	if json.Unmarshal([]byte(configJSON), &cfg) == nil {
		if v, ok := cfg["url"].(string); ok {
			e.URL = v
		}
		if v, ok := cfg["command"].(string); ok {
			e.Command = v
		}
	}
}

// AppendCustomCatalogs 追加用户自建扩展（origin=user）到目录列表。
// 全走 extension_instances，不再散查 skills/plugins/apps 三表。
func (h *PluginHandler) AppendCustomCatalogs(ctx context.Context, result []protocol.RegistryEntry, _ map[string]installedInstance, filter CatalogFilter) []protocol.RegistryEntry {
	if filter.Scope == "registry" {
		return result
	}

	rows, err := h.DB.QueryContext(ctx,
		`SELECT id, ext_type, name, publisher, trust_tier, config
		 FROM extension_instances
		 WHERE origin = 'user' AND status = 'installed'`)
	if err != nil {
		return result
	}
	defer rows.Close()

	for rows.Next() {
		var e protocol.RegistryEntry
		var configJSON string
		if err := rows.Scan(&e.ID, &e.Type, &e.Name, &e.Publisher, &e.TrustTier, &configJSON); err != nil {
			continue
		}
		if !matchCustomView(e.Type, filter.View) {
			continue
		}

		e.Installed = true
		e.MarketplaceID = "user"
		switch e.Type {
		case "mcp":
			e.BrowseKinds = []string{"connector"}
		case "skill":
			e.BrowseKinds = []string{"skill"}
		default:
			e.BrowseKinds = []string{"plugin"}
		}

		parseCustomEntryConfig(configJSON, &e)
		e.MarketplaceSortOrder = 1000 // 用户自定义的扩展放到同类状态的最后
		result = append(result, e)
	}
	if err := rows.Err(); err != nil {
		slog.WarnContext(ctx, "plugin catalog: list custom extensions incomplete", "err", err)
	}
	return result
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
	// 旧版同步曾将官方绝对路径全部回退为普通插件，按原始来源排除专用目录。
	if mpID == "polarisagi/polaris-official" && len(entry.Entry) > 0 {
		var pkg pluginspec.MarketplaceEntry
		if json.Unmarshal(entry.Entry, &pkg) == nil {
			dir := filepath.Base(filepath.Dir(filepath.Clean(pkg.Source.Path)))
			if dir == "experts" || dir == "teams" {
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
	if mpID == "mcp-registry" || entry.Type == "mcp" {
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
	entry.InstanceID = inst.ID
	entry.InstalledVersion = inst.Version
	entry.UpdateAvailable = entry.Version != "" && inst.Version != entry.Version
	entry.SourceConflict = len(matches) > 1
	if entry.SourceConflict {
		for _, candidate := range matches {
			entry.ConflictInstanceIDs = append(entry.ConflictInstanceIDs, candidate.ID)
		}
	}
}

// AppendCachedCatalogs 追加市场同步缓存条目，叠加安装状态，并按视图与来源范围过滤。
func (h *PluginHandler) AppendCachedCatalogs(ctx context.Context, result []protocol.RegistryEntry, installed map[string]installedInstance, filter CatalogFilter) []protocol.RegistryEntry {
	disabledMPs := h.getDisabledMarketplaceIDs(ctx)

	rows, err := h.DB.QueryContext(ctx, `
		SELECT c.marketplace_id, c.payload, COALESCE(m.sort_order, 999)
		FROM extension_catalog c 
		LEFT JOIN plugin_marketplaces m ON c.marketplace_id = m.id`)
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
		isInstalled := len(matches) > 0

		// 已禁用市场的未安装条目不得继续混入默认发现页；已安装扩展仍可管理
		if !isInstalled && disabledMPs[mpID] {
			continue
		}

		entry.BrowseKinds = inferBrowseKinds(entry, mpID)
		if len(entry.BrowseKinds) == 0 {
			continue
		}

		// 按视图与来源范围过滤
		if !matchCatalogFilter(entry, filter) {
			continue
		}

		applyInstalledMetadata(&entry, matches)
		entry.MarketplaceSortOrder = sortOrder
		result = append(result, entry)
	}
	if err := rows.Err(); err != nil {
		slog.WarnContext(ctx, "plugin catalog: list cached catalog incomplete", "err", err)
	}
	return result
}
