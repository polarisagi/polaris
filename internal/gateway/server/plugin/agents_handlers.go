package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"

	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/gateway/httputil"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// AgentDefinitionLister 子 Agent 定义列表（lifecycle.AgentDefinitionProvider 实现）。
type AgentDefinitionLister interface {
	ListAgentDefinitions(ctx context.Context) ([]lifecycle.AgentDefinition, []pluginspec.Diagnostic, error)
}

type ExpertDefinitionLister interface {
	ListExperts(ctx context.Context) ([]lifecycle.ExpertDefinition, []pluginspec.Diagnostic, error)
}

// HandleListAgents GET /v1/agents：全部可委派子 Agent 及解析诊断（含"已解析但不适用"的字段）。
func (h *PluginHandler) HandleListAgents(w http.ResponseWriter, r *http.Request) {
	if h.AgentDefs == nil {
		httputil.RespondError(w, "agent definitions not configured", nil, http.StatusServiceUnavailable)
		return
	}
	defs, diags, err := h.AgentDefs.ListAgentDefinitions(r.Context())
	if err != nil {
		httputil.RespondError(w, "", err, apperr.HTTPStatus(apperr.CodeOf(err)))
		return
	}
	if defs == nil {
		defs = []lifecycle.AgentDefinition{}
	}
	httputil.WriteJSON(w, map[string]any{"agents": defs, "diagnostics": diags})
}

// HandleListExperts 只公开插件清单显式登记的入口，避免普通子 Agent 被误认为产品专家。
func (h *PluginHandler) HandleListExperts(w http.ResponseWriter, r *http.Request) {
	lister, ok := h.AgentDefs.(ExpertDefinitionLister)
	if !ok {
		httputil.RespondError(w, "expert definitions not configured", nil, http.StatusServiceUnavailable)
		return
	}
	experts, diags, err := lister.ListExperts(r.Context())
	if err != nil {
		httputil.RespondError(w, "", err, apperr.HTTPStatus(apperr.CodeOf(err)))
		return
	}
	if experts == nil {
		experts = []lifecycle.ExpertDefinition{}
	}
	if diags == nil {
		diags = []pluginspec.Diagnostic{}
	}
	httputil.WriteJSON(w, map[string]any{"experts": experts, "diagnostics": diags})
}

func loadInstalledPluginsMap(ctx context.Context, repo protocol.ExtensionRepository) map[string]types.PluginRow {
	installedMap := make(map[string]types.PluginRow)
	if repo == nil {
		return installedMap
	}
	plugins, err := repo.ListPlugins(ctx)
	if err != nil {
		return installedMap
	}
	for _, p := range plugins {
		if p.CatalogID != "" {
			installedMap[p.CatalogID] = p
		}
		installedMap[p.Name] = p
	}
	return installedMap
}

func loadRunnableExpertsMap(ctx context.Context, agentDefs any) (map[string]bool, []pluginspec.Diagnostic) {
	runnableMap := make(map[string]bool)
	var allDiags []pluginspec.Diagnostic
	if lister, ok := agentDefs.(ExpertDefinitionLister); ok {
		runnable, diags, err := lister.ListExperts(ctx)
		if err == nil {
			allDiags = append(allDiags, diags...)
			for _, re := range runnable {
				runnableMap[re.PluginID+":"+re.ID] = true
				runnableMap[re.PluginName+":"+re.EntryAgent] = true
			}
		}
	}
	return runnableMap, allDiags
}

func buildExpertCatalogEntry(catID, mpID string, regEntry protocol.RegistryEntry, preview protocol.ExpertPreview, overlay map[string]types.ExtCatalogOverlayRow, installedMap map[string]types.PluginRow, runnableMap map[string]bool) protocol.ExpertCatalogEntry {
	title := regEntry.DisplayName
	if title == "" {
		title = regEntry.Name
	}

	ece := protocol.ExpertCatalogEntry{
		CatalogID:     catID,
		MarketplaceID: mpID,
		ExpertID:      preview.ID,
		Type:          preview.Type,
		EntryAgent:    preview.EntryAgent,
		DisplayName:   preview.DisplayName,
		Description:   preview.Description,
		QuickPrompts:  preview.QuickPrompts,
		Members:       preview.Members,
		Greeting:      preview.Greeting,
		PackageName:   regEntry.Name,
		PackageTitle:  title,
	}

	if o, found := overlay[catID]; found {
		ece.Topics = decodeFacet(o.Topics)
		ece.Departments = decodeFacet(o.Departments)
		ece.Industries = decodeFacet(o.Industries)
		ece.Life = decodeFacet(o.Life)
		if o.NameZh != "" {
			ece.PackageTitleZh = o.NameZh
		}
	}

	inst, isInstalled := installedMap[catID]
	if !isInstalled {
		inst, isInstalled = installedMap[regEntry.Name]
	}
	if isInstalled {
		ece.Installed = true
		ece.InstalledPluginID = inst.ID
		if !inst.Enabled {
			ece.Availability = "installed_disabled"
		} else if runnableMap[inst.ID+":"+preview.ID] || runnableMap[inst.Name+":"+preview.EntryAgent] {
			ece.Availability = "ready"
		} else {
			ece.Availability = "invalid"
		}
	} else {
		ece.Installed = false
		ece.Availability = "available_to_install"
	}
	return ece
}

func sortExpertCatalogEntries(out []protocol.ExpertCatalogEntry) {
	availabilityRank := func(avail string) int {
		switch avail {
		case "ready":
			return 0
		case "installed_disabled":
			return 1
		case "available_to_install":
			return 2
		default:
			return 3
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := availabilityRank(out[i].Availability), availabilityRank(out[j].Availability)
		if ri != rj {
			return ri < rj
		}
		if out[i].PackageName != out[j].PackageName {
			return out[i].PackageName < out[j].PackageName
		}
		return out[i].ExpertID < out[j].ExpertID
	})
}

func isMarketplaceAllowed(mpID, scope string, disabledMPs map[string]bool) bool {
	if disabledMPs[mpID] {
		return false
	}
	if scope == "curated" && mpID == "mcp-registry" {
		return false
	}
	if scope == "registry" && mpID != "mcp-registry" {
		return false
	}
	return true
}

func scanExpertCatalogRows(rows *sql.Rows, scope, reqType string, disabledMPs map[string]bool, overlay map[string]types.ExtCatalogOverlayRow, installedMap map[string]types.PluginRow, runnableMap map[string]bool) ([]protocol.ExpertCatalogEntry, error) {
	out := make([]protocol.ExpertCatalogEntry, 0)
	for rows.Next() {
		var catID, mpID, pkgName, payload string
		var sortOrder int
		if err := rows.Scan(&catID, &mpID, &pkgName, &payload, &sortOrder); err != nil {
			continue
		}
		if !isMarketplaceAllowed(mpID, scope, disabledMPs) {
			continue
		}

		var regEntry protocol.RegistryEntry
		if err := json.Unmarshal([]byte(payload), &regEntry); err != nil || len(regEntry.ExpertPreviews) == 0 {
			continue
		}

		for _, preview := range regEntry.ExpertPreviews {
			if reqType != "" && preview.Type != reqType {
				continue
			}
			ece := buildExpertCatalogEntry(catID, mpID, regEntry, preview, overlay, installedMap, runnableMap)
			out = append(out, ece)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "scanExpertCatalogRows: rows", err)
	}
	return out, nil
}

// HandleListExpertsCatalog GET /v1/experts/catalog：专家发现目录（返回官方未安装与已安装角色的预览、分类及可用性状态）。
func (h *PluginHandler) HandleListExpertsCatalog(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil {
		httputil.RespondError(w, "database unavailable", nil, http.StatusServiceUnavailable)
		return
	}

	reqType := r.URL.Query().Get("type")
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = "curated"
	}

	overlay, taxonomy := h.loadCatalogOverlay(r.Context())
	installedMap := loadInstalledPluginsMap(r.Context(), h.ExtRepo)
	runnableMap, allDiags := loadRunnableExpertsMap(r.Context(), h.AgentDefs)
	disabledMPs := h.getDisabledMarketplaceIDs(r.Context())

	// 查询目录快照
	rows, err := h.DB.QueryContext(r.Context(), `
		SELECT c.id, c.marketplace_id, c.name, c.payload, COALESCE(m.sort_order, 999)
		FROM extension_catalog c
		LEFT JOIN plugin_marketplaces m ON c.marketplace_id = m.id`)
	if err != nil {
		httputil.RespondError(w, "query catalog failed", err, http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	out, err := scanExpertCatalogRows(rows, scope, reqType, disabledMPs, overlay, installedMap, runnableMap)
	if err != nil {
		httputil.RespondError(w, "iterate catalog rows failed", err, http.StatusInternalServerError)
		return
	}

	if allDiags == nil {
		allDiags = []pluginspec.Diagnostic{}
	}

	sortExpertCatalogEntries(out)

	resp := map[string]any{
		"experts":     out,
		"total":       len(out),
		"diagnostics": allDiags,
	}
	if len(taxonomy) > 0 {
		resp["taxonomy"] = taxonomy
	}
	httputil.WriteJSON(w, resp)
}
