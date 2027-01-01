package plugin

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/polarisagi/polaris/internal/config"
	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/types"
)

// CatalogOverlaySyncer 目录覆盖层同步（marketplace.OverlaySync 实现，ADR-0123）。
type CatalogOverlaySyncer interface {
	Sync(ctx context.Context) (int, error)
}

// loadCatalogOverlay 读取覆盖层行并返回本地正式单源词表。
// 无网络、无覆盖层或仅有旧缓存时仍返回本地词表；远端 taxonomy 不得改写本地标签、顺序和定义（ADR-0123 2027-01-01 复核）。
func (h *PluginHandler) loadCatalogOverlay(ctx context.Context) (map[string]types.ExtCatalogOverlayRow, json.RawMessage) {
	localTax := marketplace.BuiltinOverlayTaxonomyJSON()
	if h.ExtRepo == nil {
		return nil, localTax
	}
	rows, err := h.ExtRepo.ListCatalogOverlay(ctx)
	if err != nil {
		slog.Warn("plugin_catalog: load overlay failed", "err", err)
		return nil, localTax
	}
	return rows, localTax
}

// applyCatalogOverlay 把卡片短元数据叠加到目录条目（原地修改）。
// 新鲜度指纹使用原始名称与描述；完整说明由文档接口按 README 解析。
// 对于 Polaris mode=upstream 条目：仅当来源指纹匹配时叠加展示摘要，严格保留其 card 分类、信任与安装源（CONTRACT §4）。
func applyCatalogOverlay(entries []protocol.RegistryEntry, overlay map[string]types.ExtCatalogOverlayRow) {
	if len(overlay) == 0 {
		return
	}
	localTax, _ := marketplace.GetBuiltinTaxonomy()
	for i := range entries {
		e := &entries[i]
		o, ok := overlay[e.ID]
		if !ok {
			continue
		}
		// 统一以叠加前原始名称与描述计算指纹，避免拿已覆盖展示值循环计算。
		fresh := marketplace.OverlaySourceHash(e.Name, e.Description) == o.SrcHash
		if len(e.Upstream) > 0 {
			applyUpstreamOverlay(e, o, fresh)
			continue
		}
		e.I18nStale = !fresh
		e.NameZh, e.SummaryZh, e.SummaryEn = o.NameZh, o.SummaryZh, o.SummaryEn
		// 老数据库列继续兼容，但卡片接口不再下发第二份长说明。
		e.DescriptionZh = ""
		e.Topics = sanitizeOverlayFacet(localTax, "topic", decodeFacet(o.Topics))
		e.Departments = sanitizeOverlayFacet(localTax, "department", decodeFacet(o.Departments))
		e.Industries = sanitizeOverlayFacet(localTax, "industry", decodeFacet(o.Industries))
		e.Life = sanitizeOverlayFacet(localTax, "life", decodeFacet(o.Life))
		e.Featured = o.Featured
	}
}

func applyUpstreamOverlay(e *protocol.RegistryEntry, o types.ExtCatalogOverlayRow, fresh bool) {
	if fresh {
		if o.NameZh != "" {
			e.NameZh = o.NameZh
		}
		if o.SummaryZh != "" {
			e.SummaryZh = o.SummaryZh
		}
		if o.SummaryEn != "" {
			e.SummaryEn = o.SummaryEn
		}
	}
	// 保留 card 原始分类、状态、信任、安装源及不可用原因，不复活长说明。
	e.DescriptionZh = ""
}

func sanitizeOverlayFacet(tax *marketplace.Taxonomy, facet string, vals []string) []string {
	if len(vals) == 0 {
		return nil
	}
	if tax == nil {
		return vals
	}
	return tax.FilterFacet(facet, vals)
}

// applyUserClassifications 叠加当前用户的手动分类与采用摘要（CONTRACT §2.1）：
// 优先级高于来源标注与覆盖层，支持主动清空（Cleared == 1）；未确认草稿绝不进入此路径。
// 校验 source_key 与来源指纹，确保同名换源时旧覆盖不污染新来源。
func (h *PluginHandler) applyUserClassifications(ctx context.Context, principalID string, entries []protocol.RegistryEntry) {
	if h.ExtRepo == nil || len(entries) == 0 {
		return
	}
	p := principalID
	if p == "" {
		p = "anonymous"
	}
	rows, err := h.ExtRepo.ListUserClassifications(ctx, p)
	if err != nil || len(rows) == 0 {
		return
	}
	sourceFPs := map[string]string{"user": "user"}
	resolveFP := func(sourceKey string) string {
		if fp, ok := sourceFPs[sourceKey]; ok {
			return fp
		}
		mp, mpErr := h.ExtRepo.GetMarketplace(ctx, sourceKey)
		if mpErr != nil || mp == nil {
			sourceFPs[sourceKey] = ""
			return ""
		}
		fp := marketplace.MarketplaceFingerprint(mp)
		sourceFPs[sourceKey] = fp
		return fp
	}
	localTax, _ := marketplace.GetBuiltinTaxonomy()
	for i := range entries {
		e := &entries[i]
		u, ok := rows[e.ID]
		if !ok {
			continue
		}
		applySingleUserClassification(localTax, e, u, resolveFP)
	}
}

func applySingleUserClassification(localTax *marketplace.Taxonomy, e *protocol.RegistryEntry, u types.ExtUserClassificationRow, resolveFP func(string) string) {
	entrySourceKey := e.MarketplaceID
	if entrySourceKey == "" {
		entrySourceKey = "user"
	}
	if u.SourceKey != "" && u.SourceKey != entrySourceKey {
		return
	}
	if u.SourceFP != "" && u.SourceFP != resolveFP(entrySourceKey) {
		return
	}
	e.PurposesCleared = u.Cleared == 1
	if u.Cleared == 1 {
		e.Topics, e.Departments, e.Industries, e.Life = nil, nil, nil, nil
	} else {
		e.Topics = sanitizeOverlayFacet(localTax, "topic", decodeFacet(u.Topics))
		e.Departments = sanitizeOverlayFacet(localTax, "department", decodeFacet(u.Departments))
		e.Industries = sanitizeOverlayFacet(localTax, "industry", decodeFacet(u.Industries))
		e.Life = sanitizeOverlayFacet(localTax, "life", decodeFacet(u.Life))
	}
	if u.NameZh != "" {
		e.NameZh = u.NameZh
		e.I18nStale = false
	}
	if u.SummaryZh != "" {
		e.SummaryZh = u.SummaryZh
		e.I18nStale = false
	}
	if u.SummaryEn != "" {
		e.SummaryEn = u.SummaryEn
		e.I18nStale = false
	}
}

// decodeFacet 解析 JSON 字符串数组；坏数据视为空（落库前已由 SanitizeOverlay 清洗）。
func decodeFacet(s string) []string {
	var out []string
	if s == "" || json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// syncCatalogOverlay 市场同步之后拉取覆盖层；失败只留痕，不影响同步结果（HE-1）。
func (h *PluginHandler) syncCatalogOverlay(ctx context.Context) {
	if h.CatalogOverlay == nil {
		return
	}
	n, err := h.CatalogOverlay.Sync(ctx)
	if err != nil {
		slog.Warn("plugin_sync: catalog overlay sync failed", "err", err)
		return
	}
	slog.Info("plugin_sync: catalog overlay synced", "entries", n, "not_modified", n == 0)
}

// syncDocIndex 市场同步之后拉取说明文档集中索引；失败只留痕，不影响同步结果（ADR-0123 2026-11-14 复核）。
func (h *PluginHandler) syncDocIndex(ctx context.Context) {
	if h.DocIndex == nil {
		return
	}
	url := config.CatalogDocIndexURL()
	n, err := h.DocIndex.Sync(ctx, url)
	if err != nil {
		slog.Warn("plugin_sync: doc index sync failed", "url", url, "err", err)
		return
	}
	slog.Info("plugin_sync: doc index synced", "entries", n, "not_modified", n == 0)
}
