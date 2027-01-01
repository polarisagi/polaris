package plugin

import (
	"github.com/polarisagi/polaris/internal/gateway/authcontext"

	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/polarisagi/polaris/internal/gateway/httputil"

	"github.com/polarisagi/polaris/internal/extension/marketplace"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/concurrent"
	apptypes "github.com/polarisagi/polaris/pkg/types"
	"github.com/polarisagi/polaris/pkg/util"
)

// HandleListPluginCatalog 返回扩展目录列表（用户自建 + 市场缓存）。
// 排序规则：已安装优先 → 精选权重 → 官方市场优先（SortOrder == 0）→ 名字字母序。
// 条目叠加目录覆盖层（中文、四维分类、精选，ADR-0123），响应附带分类词表 taxonomy。
// 已安装的条目只出现一次（installed=true），不在未安装区重复展示。
// 支持 view（workbench/expert/connector/plugin/skill）与 scope（curated/registry/all）服务端过滤。
// GET /v1/plugins/catalog
func (h *PluginHandler) HandleListPluginCatalog(w http.ResponseWriter, r *http.Request) {
	view := r.URL.Query().Get("view")
	switch view {
	case "", "workbench", "expert", "connector", "plugin", "skill":
	default:
		httputil.RespondError(w, "unsupported catalog view", nil, http.StatusBadRequest)
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "registry" {
		if view != "" && view != "connector" {
			httputil.RespondError(w, "registry scope is only supported for connectors", nil, http.StatusBadRequest)
			return
		}
		h.handleRegistrySearch(w, r)
		return
	}
	if view == "connector" && scope == "" {
		scope = "curated"
	}
	filter := CatalogFilter{View: view, Scope: scope}

	installed := h.GetInstalledCatalogIDs(r.Context())
	result := make([]protocol.RegistryEntry, 0)
	result = h.AppendCustomCatalogs(r.Context(), result, installed, filter)
	result = h.AppendCachedCatalogs(r.Context(), result, installed, filter)

	// 去重：同一 ID 只保留第一次出现的条目（已安装版本优先）
	seen := make(map[string]bool)
	uniqueResult := make([]protocol.RegistryEntry, 0, len(result))
	for _, entry := range result {
		if !seen[entry.ID] {
			seen[entry.ID] = true
			uniqueResult = append(uniqueResult, entry)
		} else {
			slog.Warn("polaris-server: found duplicate catalog entry", "id", entry.ID, "name", entry.Name)
		}
	}

	// 目录覆盖层（ADR-0123）：中文与四维分类；失败时降级为上游原文。
	overlay, taxonomy := h.loadCatalogOverlay(r.Context())
	applyCatalogOverlay(uniqueResult, overlay)
	// 用户手动/采用分类优先于来源标注与覆盖层（含主动清空）；未确认草稿不进入列表。
	h.applyUserClassifications(r.Context(), authcontext.FromContext(r.Context()).UserID, uniqueResult)

	// 排序键：(installed_rank=0/1, featured desc, marketplace_sort_order, name_lower)
	sort.Slice(uniqueResult, func(i, j int) bool {
		ei, ej := uniqueResult[i], uniqueResult[j]

		// 已安装的排最前
		if ei.Installed != ej.Installed {
			return ei.Installed
		}

		// 精选权重高的靠前（覆盖层 featured.yaml）
		if ei.Featured != ej.Featured {
			return ei.Featured > ej.Featured
		}

		// 同安装状态：官方市场（SortOrder == 0）排在最前，其他的不再按市场细分排序
		isOfficialI := ei.MarketplaceSortOrder == 0
		isOfficialJ := ej.MarketplaceSortOrder == 0
		if isOfficialI != isOfficialJ {
			return isOfficialI
		}

		// 官方内部或其他市场内部，统一按名称排
		return strings.ToLower(ei.Name) < strings.ToLower(ej.Name)
	})

	resp := map[string]any{
		"catalog": uniqueResult,
		"total":   len(uniqueResult),
	}
	if len(taxonomy) > 0 {
		resp["taxonomy"] = taxonomy
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

// HandleInstallPlugin 一键安装目录条目。
// POST /v1/plugins/install
func (h *PluginHandler) HandleInstallPlugin(w http.ResponseWriter, r *http.Request) { //nolint:gocyclo,nestif
	if h.InstallMgr == nil {
		httputil.RespondError(w, "install manager not initialized", nil, http.StatusServiceUnavailable)
		return
	}

	var req protocol.PluginInstallRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, "", err, http.StatusBadRequest)
		return
	}
	if req.CatalogID == "" {
		httputil.RespondError(w, "catalog_id is required", nil, http.StatusBadRequest)
		return
	}

	entry, isBuiltinReg, ok := h.resolveInstallTarget(w, r, req)
	if !ok {
		return
	}

	// 防重复
	var existCount int
	errExist := h.DB.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM extension_instances WHERE catalog_id=? AND COALESCE(status,'') NOT IN ('error','failed')`, req.CatalogID).
		Scan(&existCount)
	if errExist != nil {
		httputil.RespondError(w, "failed to check existing installation", nil, http.StatusInternalServerError)
		return
	}
	if existCount > 0 {
		httputil.RespondError(w, "already installed", nil, http.StatusConflict)
		return
	}

	now := time.Now().UTC().Format(time.RFC3339)
	extID := marketplace.InstanceID(entry.Name, marketplace.CatalogIdentity(req.CatalogID))

	// PolicyGate 是安全门，不允许 nil 跳过（fail-closed）。
	if h.InstallMgr == nil {
		httputil.RespondError(w, "install manager not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	authCtx := authcontext.FromContext(r.Context())
	authPrincipal := authenticatedPrincipal(r)
	principal := authCtx.UserID
	if principal == "" {
		principal = "user"
	}
	// plugin 类型在下载前无法确认是否含 hooks；
	// trust_tier < 3 (Community 及以下) 保守假设有 hooks，强制走 HITL 审查。
	hasHooks := entry.Type == "plugin" && entry.TrustTier < 3
	installReq := protocol.ExtensionInstallRequest{
		Principal:   principal,
		ExtensionID: extID,
		ExtType:     entry.Type,
		TrustTier:   entry.TrustTier,
		Publisher:   entry.Publisher,
		HasHooks:    hasHooks,
	}
	if pin := r.Header.Get("X-Polaris-Source-Pin"); pin != "" && pin != entry.SourcePin {
		httputil.RespondError(w, "目录来源已变化，请刷新", nil, http.StatusConflict)
		return
	}
	if len(entry.Upstream) > 0 {
		if h.Catalog == nil || entry.SourcePin == "" || entry.ID != req.CatalogID {
			httputil.RespondError(w, "upstream installer unavailable", nil, http.StatusServiceUnavailable)
			return
		}
		installReq.ExtType = "plugin"
	}
	upstreamReq := marketplace.CatalogInstallRequest{CatalogID: req.CatalogID, ExtensionID: extID, Principal: principal, SourcePin: entry.SourcePin}
	if err := h.InstallMgr.Authorize(r.Context(), installReq); err != nil { //nolint:nestif
		if errors.Is(err, marketplace.ErrRequiresApproval) {
			// Trigger HITL via hitlGateway
			if h.HITLGateway != nil {
				bgCtx, cancel := context.WithTimeout(protocol.Detach(r.Context()), 30*time.Minute)
				concurrent.SafeGo(bgCtx, "gateway.plugin.hitl_install_catalog_entry", func(bgCtx context.Context) {
					defer cancel()
					resp, err := h.HITLGateway.Prompt(bgCtx, apptypes.HITLPrompt{
						ID:             extID,
						CheckpointType: "security_review",
						PromptText:     "Approve installation for extension: " + entry.Name + " " + entry.Publisher + " " + entry.SourcePin,
						Options: []apptypes.HITLOption{
							{Key: "approve", Label: "Approve"},
							{Key: "deny", Label: "Deny"},
						},
					})
					if err == nil && resp != nil && resp.Approved {
						err = h.installApproved(bgCtx, upstreamReq, entry, req, now, authPrincipal)
						if err != nil {
							slog.Error("marketplace: failed to install extension after HITL", "id", extID, "err", err)
						} else {
							h.ClearToolSchemaCache()
							slog.Info("marketplace: installed extension via HITL", "id", extID, "type", entry.Type)
						}
					}
				})
				httputil.WriteJSONStatus(w, http.StatusAccepted, map[string]string{"status": "pending_approval", "id": extID}) // 202 Accepted
				return
			}
		}
		httputil.RespondError(w, "", err, http.StatusForbidden)
		return
	}

	if len(entry.Upstream) > 0 {
		id, err := h.Catalog.Install(r.Context(), upstreamReq)
		if err != nil {
			httputil.RespondError(w, "", err, apperr.HTTPStatus(apperr.CodeOf(err)))
			return
		}
		h.triggerAutoDraftForEntry(authPrincipal, entrySourceKey(entry.MarketplaceID), req.CatalogID)
		httputil.WriteJSONStatus(w, http.StatusCreated, map[string]any{"id": id, "status": "installed", "enabled": false, "verified": true})
		return
	}
	if isBuiltinReg {
		// 仅在通过安全门授权后单条写入目录缓存，避免拒绝安装污染缓存或覆盖同源其余已装条目。
		if err := h.persistBuiltinRegistryCatalogEntry(r.Context(), entry); err != nil {
			httputil.RespondError(w, "failed to persist catalog entry", err, apperr.HTTPStatus(apperr.CodeOf(err)))
			return
		}
	}
	switch entry.Type {
	case "mcp", "":
		h.installMCPExtension(w, r, extID, &entry, req, now, authPrincipal)
	default: // skill | plugin | app
		h.installGenericExtension(w, r, extID, &entry, req, now, authPrincipal)
	}
	h.ClearToolSchemaCache()
	slog.Info("marketplace: installed extension", "id", extID, "type", entry.Type, "name", entry.Name)
}

// HandleUninstallPlugin 卸载扩展（通过 catalog_id 定位 extension_instances）。
// DELETE /v1/plugins/{catalogID}
func (h *PluginHandler) HandleUninstallPlugin(w http.ResponseWriter, r *http.Request) {
	catalogID := r.PathValue("catalogID")

	if h.InstallMgr == nil {
		httputil.RespondError(w, "marketplace manager not initialized", nil, http.StatusInternalServerError)
		return
	}

	err := h.InstallMgr.UninstallExtension(r.Context(), catalogID)
	if err != nil {
		if strings.Contains(err.Error(), "not installed") {
			httputil.RespondError(w, "", err, http.StatusNotFound)
		} else {
			httputil.RespondError(w, "", err, http.StatusInternalServerError)
		}
		return
	}
	h.ClearToolSchemaCache()

	// UninstallExtension 现为异步流程（D2）：这里仅确认请求已受理并进入
	// "uninstalling"，实际的 Hook 执行/文件擦除由 sandbox.ExtensionUninstallHandler
	// 消费 outbox 事件后台完成。调用方需轮询 GET /v1/plugins（catalog 列表接口，
	// 复用既有 extension_instances.status 字段）观察最终状态是否变为已删除/error。
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(map[string]string{"status": "uninstalling"}); err != nil {
		slog.Warn("uninstall response failed", "err", err)
	}
}

// Marketplace CRUD ---------------------------------------------------------

// HandleListMarketplaces GET /v1/plugins/marketplaces
func (h *PluginHandler) HandleListMarketplaces(w http.ResponseWriter, r *http.Request) {
	var mps []protocol.Marketplace
	rows, err := h.DB.QueryContext(r.Context(),
		`SELECT id, name, type, publisher, repo_url, description, is_builtin, trust_tier, enabled, sort_order, created_at
		 FROM plugin_marketplaces
		 ORDER BY sort_order ASC, created_at ASC`)
	if err == nil {
		for rows.Next() {
			var m protocol.Marketplace
			if rows.Scan(&m.ID, &m.Name, &m.Type, &m.Publisher, &m.RepoURL,
				&m.Description, &m.IsBuiltin, &m.TrustTier, &m.Enabled, &m.SortOrder, &m.CreatedAt) == nil {
				mps = append(mps, m)
			}
		}
		iterErr := rows.Err()
		rows.Close()
		if iterErr != nil {
			slog.Warn("plugin_catalog: list marketplaces rows failed", "err", iterErr)
		}
	}
	httputil.WriteJSON(w, map[string]any{"marketplaces": mps, "total": len(mps)})
}

// HandleAddMarketplace POST /v1/plugins/marketplaces
// 添加市场是信任决策（其条目随后可被安装），须 plugin:manage 授权；来源先规范化，插件/技能市场
// 立即同步一次校验格式与保留名，失败即撤销（MCP 注册表体量大，不在请求内同步）。
func (h *PluginHandler) HandleAddMarketplace(w http.ResponseWriter, r *http.Request) {
	var req protocol.Marketplace
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, "", err, http.StatusBadRequest)
		return
	}
	if h.InstallMgr == nil {
		httputil.RespondError(w, "install manager not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if err := h.InstallMgr.AuthorizeAction(r.Context(), requestPrincipal(r), "plugin:manage", nil); err != nil {
		httputil.RespondError(w, "", err, http.StatusForbidden)
		return
	}
	req.Type = cond(req.Type == "", "plugin", req.Type)
	source, err := marketplace.NormalizeMarketplaceSource(req.RepoURL, req.Type)
	if err != nil {
		httputil.RespondError(w, "", err, http.StatusBadRequest)
		return
	}
	req.RepoURL = source
	// 按规范化来源派生（ADR-0124）：删除再添加同一市场，catalog_id 与已装插件的身份不变。
	req.ID = util.DeterministicID("mp", req.Name, source)
	if exist, err := h.ExtRepo.GetMarketplace(r.Context(), req.ID); err != nil {
		httputil.RespondError(w, "", err, http.StatusInternalServerError)
		return
	} else if exist != nil {
		httputil.RespondError(w, "Marketplace is already added", nil, http.StatusConflict)
		return
	}
	req.IsBuiltin, req.TrustTier, req.Enabled = 0, 2, 1 // 用户添加的市场按 Community 信任
	req.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	// 新增市场排在所有现有市场之后：取当前最大 sort_order + 10，留出调整空间
	maxOrder, _ := h.ExtRepo.GetMaxMarketplaceSortOrder(r.Context())
	req.SortOrder = maxOrder + 10
	if err := h.ExtRepo.CreateMarketplace(r.Context(), req); err != nil {
		httputil.RespondError(w, "", err, http.StatusInternalServerError)
		return
	}
	if req.Type != "mcp" && h.CatalogSync != nil {
		rows, syncErr := h.CatalogSync.Sync(r.Context(), req, false)
		if syncErr != nil {
			if _, delErr := h.ExtRepo.DeleteMarketplace(r.Context(), req.ID); delErr != nil {
				slog.Warn("plugin_catalog: rollback marketplace failed", "id", req.ID, "err", delErr)
			}
			httputil.RespondError(w, "", syncErr, http.StatusUnprocessableEntity)
			return
		}
		h.indexCatalogRows(rows)
		h.triggerAutoDraftsForSource(authenticatedPrincipal(r), req.ID, rows)
	}
	httputil.WriteJSONStatus(w, http.StatusCreated, req)
}

func entrySourceKey(marketplaceID string) string {
	if strings.TrimSpace(marketplaceID) != "" {
		return strings.TrimSpace(marketplaceID)
	}
	return "user"
}

// triggerAutoDraftForEntry 在安装或导入成功后，仅对已认证主体且已开启自动草稿与授权的来源异步生成草稿。
func (h *PluginHandler) triggerAutoDraftForEntry(principalID, sourceKey, catalogID string) {
	p := strings.TrimSpace(principalID)
	if h.CustomEnrichment == nil || p == "" || strings.TrimSpace(catalogID) == "" {
		return
	}
	sk := entrySourceKey(sourceKey)
	concurrent.SafeGo(context.Background(), "gateway.plugin.auto_enrichment_draft", func(ctx context.Context) {
		if _, err := h.CustomEnrichment.TriggerAutoDraftOnSourceChange(ctx, p, sk, catalogID); err != nil {
			slog.Debug("plugin_enrichment: auto draft skipped", "catalog_id", catalogID, "err", err)
		}
	})
}

// triggerAutoDraftsForSource 仅在用户显式为该自定义来源开启自动草稿时，异步为新增/变更条目生成草稿（默认关闭、零调用）。
// 严格要求已认证主体，禁止以后台默认身份代替用户。
func (h *PluginHandler) triggerAutoDraftsForSource(principalID, sourceKey string, rows []apptypes.ExtCatalogRow) {
	p := strings.TrimSpace(principalID)
	if h.CustomEnrichment == nil || p == "" || len(rows) == 0 {
		return
	}
	limit := min(len(rows), 20)
	batch := append([]apptypes.ExtCatalogRow(nil), rows[:limit]...)
	concurrent.SafeGo(context.Background(), "gateway.plugin.auto_enrichment_drafts", func(ctx context.Context) {
		for _, r := range batch {
			if ctx.Err() != nil {
				return
			}
			if _, err := h.CustomEnrichment.TriggerAutoDraftOnSourceChange(ctx, p, sourceKey, r.ID); err != nil {
				slog.Debug("plugin_enrichment: auto draft skipped", "catalog_id", r.ID, "err", err)
			}
		}
	})
}

// HandleDeleteMarketplace DELETE /v1/plugins/marketplaces/{id}
func (h *PluginHandler) HandleDeleteMarketplace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleted, err := h.ExtRepo.DeleteMarketplace(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, "", err, http.StatusInternalServerError)
		return
	}
	if !deleted {
		httputil.RespondError(w, "marketplace not found or is builtin", nil, http.StatusForbidden)
		return
	}
	httputil.WriteJSON(w, map[string]string{"status": "deleted"})
}

// cond 三元运算辅助（Go 无三元）
func cond(pred bool, a, b string) string {
	if pred {
		return a
	}
	return b
}

func (h *PluginHandler) resolveInstallTarget(w http.ResponseWriter, r *http.Request, req protocol.PluginInstallRequest) (protocol.RegistryEntry, bool, bool) {
	if marketplace.IsBuiltinMCPRegistryCatalogID(req.CatalogID) {
		entry, status, err := h.resolveBuiltinRegistryInstall(r.Context(), r, req)
		if err != nil {
			httputil.RespondError(w, registryErrorMessage(err), err, status)
			return protocol.RegistryEntry{}, true, false
		}
		return entry, true, true
	}
	// TrustUntrusted(0) 安装直接拒绝
	var trustTier int
	var payload string
	if err := h.DB.QueryRowContext(r.Context(),
		`SELECT trust_tier, payload FROM extension_catalog WHERE id=?`, req.CatalogID).
		Scan(&trustTier, &payload); err != nil {
		httputil.RespondError(w, "Catalog entry not found", err, http.StatusNotFound)
		return protocol.RegistryEntry{}, false, false
	}
	if trustTier == 0 {
		httputil.RespondError(w, "untrusted entry, installation rejected", nil, http.StatusForbidden)
		return protocol.RegistryEntry{}, false, false
	}
	var entry protocol.RegistryEntry
	if err := json.Unmarshal([]byte(payload), &entry); err != nil {
		httputil.RespondError(w, "malformed catalog entry", nil, http.StatusInternalServerError)
		return protocol.RegistryEntry{}, false, false
	}
	return entry, false, true
}

func (h *PluginHandler) installApproved(bgCtx context.Context, upstreamReq marketplace.CatalogInstallRequest, entry protocol.RegistryEntry, req protocol.PluginInstallRequest, now, authPrincipal string) error {
	var err error
	extID := upstreamReq.ExtensionID
	if marketplace.IsBuiltinMCPRegistryCatalogID(req.CatalogID) {
		if err := h.persistBuiltinRegistryCatalogEntry(bgCtx, entry); err != nil {
			return err
		}
	}
	if len(entry.Upstream) > 0 {
		upstreamReq.BypassAuth = true
		_, err = h.Catalog.Install(bgCtx, upstreamReq)
		if err == nil {
			h.triggerAutoDraftForEntry(authPrincipal, entrySourceKey(entry.MarketplaceID), req.CatalogID)
		}
	} else {
		switch entry.Type {
		case "mcp", "":
			_, err = h.internalInstallMCP(bgCtx, extID, &entry, req, now, true, authPrincipal)
		default: // skill | plugin | app
			_, err = h.internalInstallGeneric(bgCtx, extID, &entry, req, now, true, authPrincipal)
		}
	}
	return err
}
