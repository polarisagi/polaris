package plugin

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/gateway/httputil"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/concurrent"
	"github.com/polarisagi/polaris/pkg/types"
)

// CatalogSyncer 市场目录同步（marketplace.CatalogSync 实现；只经两家与 MCP Registry 的标准目录格式）。
type CatalogSyncer interface {
	Sync(ctx context.Context, mp protocol.Marketplace, localOnly bool) ([]types.ExtCatalogRow, error)
	LegacyCatalogAliases() map[string]string
}

// indexCatalogRows 异步触发 FTS + 向量预计算（不阻塞同步主流程）。
func (h *PluginHandler) indexCatalogRows(rows []types.ExtCatalogRow) {
	if h.EmbeddingIndexer == nil || len(rows) == 0 {
		return
	}
	entries := make([]CatalogEntry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, CatalogEntry{ID: r.ID, Name: r.Name, Description: r.Description})
	}
	// 使用后台 context（同步 ctx 可能已取消）
	concurrent.SafeGo(context.Background(), "gateway.plugin.index_catalog_entries", func(ctx context.Context) {
		h.EmbeddingIndexer.IndexEntries(ctx, entries)
	})
}

// SyncAllMarketplaces 后台静默同步所有可用市场并更新缓存
func (h *PluginHandler) SyncAllMarketplaces(ctx context.Context, localOnly bool) (int, error) {
	n, err := h.SyncMarketplaces(ctx, localOnly, "")
	if updater, ok := h.Catalog.(interface{ UpdateSubscriptions(context.Context) error }); ok && !localOnly && err == nil {
		if updateErr := updater.UpdateSubscriptions(ctx); updateErr != nil {
			slog.WarnContext(ctx, "marketplace: subscription update failed", "err", updateErr)
		}
	}
	return n, err
}

func loadActiveMarketplaces(ctx context.Context, db protocol.SQLQuerier) ([]protocol.Marketplace, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, name, type, publisher, repo_url, description, is_builtin, trust_tier, enabled, created_at FROM plugin_marketplaces WHERE enabled=1")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "loadActiveMarketplaces", err)
	}
	defer rows.Close()

	var mps []protocol.Marketplace
	for rows.Next() {
		var m protocol.Marketplace
		if err := rows.Scan(&m.ID, &m.Name, &m.Type, &m.Publisher, &m.RepoURL, &m.Description, &m.IsBuiltin, &m.TrustTier, &m.Enabled, &m.CreatedAt); err == nil {
			mps = append(mps, m)
		}
	}
	if iterErr := rows.Err(); iterErr != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "loadActiveMarketplaces: rows", iterErr)
	}
	return mps, nil
}

func filterMarketplacesByScope(mps []protocol.Marketplace, scope, marketplaceID string) ([]protocol.Marketplace, bool) {
	targetMps := make([]protocol.Marketplace, 0, len(mps))
	for _, mp := range mps {
		if marketplaceID != "" && mp.ID != marketplaceID {
			continue
		}
		if marketplace.IsBuiltinMCPRegistry(mp) {
			if scope == "registry" || marketplaceID == mp.ID {
				return nil, true
			}
			// 内置官方 MCP Registry 仅按需搜索，常规同步跳过但保留在活跃市场名单中。
			continue
		}
		if scope == "registry" {
			continue
		}
		targetMps = append(targetMps, mp)
	}
	if scope == "registry" {
		return nil, true
	}
	return targetMps, false
}

// SyncMarketplaces 同步指定范围或全部活跃市场并更新缓存。
// scope 支持 "curated"（本地目录）、"registry"（内置 MCP Registry，仅提示按需搜索）或 ""（全量本地目录）。
// 关键约束：DeleteOrphanCatalogEntries 必须始终接收全量启用市场，不能用本次同步的 scope 误删其他活跃市场缓存。
func (h *PluginHandler) SyncMarketplaces(ctx context.Context, localOnly bool, scope string) (int, error) {
	count, _, err := h.syncMarketplacesWithTarget(ctx, localOnly, scope, "", "")
	return count, err
}

func (h *PluginHandler) syncMarketplacesWithTarget(ctx context.Context, localOnly bool, scope, marketplaceID, principalID string) (int, bool, error) {
	mps, err := loadActiveMarketplaces(ctx, h.DB)
	if err != nil {
		return 0, false, err
	}

	// 始终使用全量活跃市场列表清理孤儿市场缓存，防止按 scope/单源同步或跳过内置 Registry 时误删既有缓存。
	allActiveIDs := make([]any, 0, len(mps))
	for _, mp := range mps {
		allActiveIDs = append(allActiveIDs, mp.ID)
	}
	if err := h.ExtRepo.DeleteOrphanCatalogEntries(ctx, allActiveIDs); err != nil {
		slog.Warn("plugin_sync: delete orphan catalog entries failed", "err", err)
	}

	targetMps, searchOnly := filterMarketplacesByScope(mps, scope, marketplaceID)
	if searchOnly {
		return 0, true, nil
	}

	if h.CatalogSync == nil {
		return 0, false, apperr.New(apperr.CodeInternal, "Server.SyncMarketplaces: catalog sync not configured")
	}

	syncedCount := 0
	for _, mp := range targetMps {
		var beforeFP map[string]string
		// 仅由已认证用户发起、非离线启动、且非内置来源的同步才追踪内容变化并按需触发自动草稿。
		trackChange := principalID != "" && !localOnly && mp.IsBuiltin == 0 && h.CustomEnrichment != nil
		if trackChange {
			beforeFP = h.snapshotMarketplaceCatalog(ctx, mp.ID)
		}
		rows, err := h.CatalogSync.Sync(ctx, mp, localOnly)
		if err != nil {
			// 单个市场失败不影响其余市场；原因留痕（HE-1）。
			slog.Warn("plugin_sync: marketplace sync failed", "marketplace", mp.ID, "err", err)
			continue
		}
		syncedCount += len(rows)
		h.indexCatalogRows(rows)
		if trackChange {
			if changed := h.diffChangedCatalogRows(ctx, beforeFP, rows); len(changed) > 0 {
				h.triggerAutoDraftsForSource(principalID, mp.ID, changed)
			}
		}
	}
	// 覆盖层与说明文档索引只在联网同步时拉取（localOnly 是启动时的离线快速重建）。
	if !localOnly {
		h.syncCatalogOverlay(ctx)
		h.syncDocIndex(ctx)
	}
	return syncedCount, false, nil
}

func (h *PluginHandler) catalogRowFingerprint(ctx context.Context, r types.ExtCatalogRow) string {
	docSHA := ""
	if h.DocLocator != nil {
		if src, err := h.DocLocator.LocateSource(ctx, r.ID); err == nil && src != nil {
			docSHA = src.SHA256
		}
	}
	return r.Version + "\x00" + r.Name + "\x00" + r.Description + "\x00" + r.Payload + "\x00" + docSHA
}

func (h *PluginHandler) snapshotMarketplaceCatalog(ctx context.Context, marketplaceID string) map[string]string {
	out := map[string]string{}
	if h.DB == nil {
		return out
	}
	rows, err := h.DB.QueryContext(ctx,
		`SELECT id, version, name, description, payload FROM extension_catalog WHERE marketplace_id=?`, marketplaceID)
	if err != nil {
		return out
	}
	var existing []types.ExtCatalogRow
	for rows.Next() {
		var r types.ExtCatalogRow
		if rows.Scan(&r.ID, &r.Version, &r.Name, &r.Description, &r.Payload) == nil {
			existing = append(existing, r)
		}
	}
	iterErr := rows.Err()
	rows.Close()
	if iterErr != nil {
		slog.WarnContext(ctx, "plugin_sync: snapshot marketplace catalog incomplete", "marketplace", marketplaceID, "err", iterErr)
	}
	for _, r := range existing {
		out[r.ID] = h.catalogRowFingerprint(ctx, r)
	}
	return out
}

func (h *PluginHandler) diffChangedCatalogRows(ctx context.Context, before map[string]string, after []types.ExtCatalogRow) []types.ExtCatalogRow {
	var changed []types.ExtCatalogRow
	for _, r := range after {
		fp := h.catalogRowFingerprint(ctx, r)
		if prev, ok := before[r.ID]; !ok || prev != fp {
			changed = append(changed, r)
		}
	}
	return changed
}

// HandleSyncMarketplaces 手动触发市场同步的 HTTP handler。
func (h *PluginHandler) HandleSyncMarketplaces(w http.ResponseWriter, r *http.Request) {
	localOnly := r.URL.Query().Get("local_only") == "true"
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	marketplaceID := strings.TrimSpace(r.URL.Query().Get("marketplace_id"))
	slog.Info("polaris-server: manual sync marketplaces triggered", "local_only", localOnly, "scope", scope, "marketplace_id", marketplaceID)

	if marketplaceID != "" && marketplaceID == marketplace.BuiltinMCPRegistryID {
		if mp, ok := h.loadBuiltinRegistryMarketplace(r.Context()); ok {
			_ = mp
			httputil.WriteJSON(w, map[string]any{
				"status":       "search_only",
				"synced_count": 0,
				"search_only":  true,
				"message":      "MCP Registry 仅支持联网按需搜索，不执行全量目录同步",
			})
			return
		}
	}

	syncedCount, searchOnly, err := h.syncMarketplacesWithTarget(r.Context(), localOnly, scope, marketplaceID, authenticatedPrincipal(r))
	if err != nil {
		slog.Error("polaris-server: manual sync marketplaces failed", "err", err)
		httputil.RespondError(w, "", err, http.StatusInternalServerError)
		return
	}
	if searchOnly {
		httputil.WriteJSON(w, map[string]any{
			"status":       "search_only",
			"synced_count": 0,
			"search_only":  true,
			"message":      "MCP Registry 仅支持联网按需搜索，不执行全量目录同步",
		})
		return
	}
	slog.Info("polaris-server: manual sync marketplaces finished", "synced_count", syncedCount)
	httputil.WriteJSON(w, map[string]any{"status": "synced", "synced_count": syncedCount})
}
