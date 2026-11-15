package plugin

import (
	"context"
	"log/slog"
	"net/http"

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
	return h.SyncMarketplaces(ctx, localOnly, "")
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

func filterMarketplacesByScope(mps []protocol.Marketplace, scope string) []protocol.Marketplace {
	targetMps := make([]protocol.Marketplace, 0, len(mps))
	for _, mp := range mps {
		if scope == "curated" && mp.ID == "mcp-registry" {
			continue
		}
		if scope == "registry" && mp.ID != "mcp-registry" {
			continue
		}
		targetMps = append(targetMps, mp)
	}
	return targetMps
}

// SyncMarketplaces 同步指定范围或全部活跃市场并更新缓存。
// scope 支持 "curated"（官方/精选）、"registry"（外部 MCP Registry）或 ""（全量）。
// 关键约束：DeleteOrphanCatalogEntries 必须始终接收全量启用市场，不能用本次同步的 scope 误删其他活跃市场缓存。
func (h *PluginHandler) SyncMarketplaces(ctx context.Context, localOnly bool, scope string) (int, error) {
	mps, err := loadActiveMarketplaces(ctx, h.DB)
	if err != nil {
		return 0, err
	}

	// 始终使用全量活跃市场列表清理孤儿市场缓存，防止按 scope 同步时误删其他市场
	allActiveIDs := make([]any, 0, len(mps))
	for _, mp := range mps {
		allActiveIDs = append(allActiveIDs, mp.ID)
	}
	if err := h.ExtRepo.DeleteOrphanCatalogEntries(ctx, allActiveIDs); err != nil {
		slog.Warn("plugin_sync: delete orphan catalog entries failed", "err", err)
	}

	if h.CatalogSync == nil {
		return 0, apperr.New(apperr.CodeInternal, "Server.SyncMarketplaces: catalog sync not configured")
	}

	targetMps := filterMarketplacesByScope(mps, scope)
	syncedCount := 0
	for _, mp := range targetMps {
		rows, err := h.CatalogSync.Sync(ctx, mp, localOnly)
		if err != nil {
			// 单个市场失败不影响其余市场；原因留痕（HE-1）。
			slog.Warn("plugin_sync: marketplace sync failed", "marketplace", mp.ID, "err", err)
			continue
		}
		syncedCount += len(rows)
		h.indexCatalogRows(rows)
	}
	// 覆盖层与说明文档索引只在联网同步时拉取（localOnly 是启动时的离线快速重建）。
	if !localOnly {
		h.syncCatalogOverlay(ctx)
		h.syncDocIndex(ctx)
	}
	return syncedCount, nil
}

// HandleSyncMarketplaces 手动触发市场同步的 HTTP handler。
func (h *PluginHandler) HandleSyncMarketplaces(w http.ResponseWriter, r *http.Request) {
	localOnly := r.URL.Query().Get("local_only") == "true"
	scope := r.URL.Query().Get("scope")
	slog.Info("polaris-server: manual sync marketplaces triggered", "local_only", localOnly, "scope", scope)
	syncedCount, err := h.SyncMarketplaces(r.Context(), localOnly, scope)
	if err != nil {
		slog.Error("polaris-server: manual sync marketplaces failed", "err", err)
		httputil.RespondError(w, "", err, http.StatusInternalServerError)
		return
	}
	slog.Info("polaris-server: manual sync marketplaces finished", "synced_count", syncedCount)
	httputil.WriteJSON(w, map[string]any{"status": "synced", "synced_count": syncedCount})
}
