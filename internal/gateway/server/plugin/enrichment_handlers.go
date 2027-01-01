package plugin

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/gateway/authcontext"
	"github.com/polarisagi/polaris/internal/gateway/httputil"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// enrichmentDraftHTTPRequest POST /v1/plugins/enrichment/drafts 请求体（严防客户端注入正文/路径/密钥）。
type enrichmentDraftHTTPRequest struct {
	CatalogID       string `json:"catalog_id"`
	ConsentOutbound bool   `json:"consent_outbound,omitempty"`
	ForceRefresh    bool   `json:"force_refresh,omitempty"`

	// 严禁客户端注入正文、路径或模型密钥
	Markdown string `json:"markdown,omitempty"`
	Content  string `json:"content,omitempty"`
	URL      string `json:"url,omitempty"`
	Path     string `json:"path,omitempty"`
	ModelKey string `json:"model_key,omitempty"`
	APIKey   string `json:"api_key,omitempty"`
}

func (h *PluginHandler) requireEnrichmentManageAuth(w http.ResponseWriter, r *http.Request) bool {
	if h.InstallMgr == nil {
		httputil.RespondError(w, "install manager not initialized", nil, http.StatusServiceUnavailable)
		return false
	}
	if err := h.InstallMgr.AuthorizeAction(r.Context(), requestPrincipal(r), "plugin:manage", nil); err != nil {
		httputil.RespondError(w, "", err, http.StatusForbidden)
		return false
	}
	return true
}

// HandleSuggestLocalClassificationRules GET /v1/plugins/enrichment/rules?catalog_id=...
// 零模型成本的本地确定性分类规则建议（非内置扩展专用）。
func (h *PluginHandler) HandleSuggestLocalClassificationRules(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	catalogID := strings.TrimSpace(r.URL.Query().Get("catalog_id"))
	if catalogID == "" {
		httputil.RespondError(w, "catalog_id is required", nil, http.StatusBadRequest)
		return
	}
	res, err := h.CustomEnrichment.SuggestLocalRules(r.Context(), catalogID)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, res)
}

// HandleGetEnrichmentPolicy GET /v1/plugins/enrichment/policy?source_key=...
// 返回全局开关、来源自动草稿状态以及模型、发送字段、费用与关闭方式披露。
func (h *PluginHandler) HandleGetEnrichmentPolicy(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	auth := authcontext.FromContext(r.Context())
	sourceKey := strings.TrimSpace(r.URL.Query().Get("source_key"))
	res, err := h.CustomEnrichment.GetPolicy(r.Context(), auth.UserID, sourceKey)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, res)
}

// HandleUpdateEnrichmentPolicy PUT /v1/plugins/enrichment/policy
// 更新全局禁用开关或指定自定义来源的自动草稿与私有来源外发授权（默认关闭）。
func (h *PluginHandler) HandleUpdateEnrichmentPolicy(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		httputil.RespondError(w, "invalid request body", nil, http.StatusBadRequest)
		return
	}
	var req marketplace.EnrichmentPolicyUpdate
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.RespondError(w, "invalid json body", nil, http.StatusBadRequest)
		return
	}
	auth := authcontext.FromContext(r.Context())
	res, err := h.CustomEnrichment.UpdatePolicy(r.Context(), auth.UserID, req)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, res)
}

// HandleSaveManualClassification PUT /v1/plugins/classification
// 手动保存（或主动清空 cleared=true）扩展分类与短摘要；零模型调用、不改写原包或授权。
func (h *PluginHandler) HandleSaveManualClassification(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		httputil.RespondError(w, "invalid request body", nil, http.StatusBadRequest)
		return
	}
	var req marketplace.ManualClassificationRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.RespondError(w, "invalid json body", nil, http.StatusBadRequest)
		return
	}
	auth := authcontext.FromContext(r.Context())
	row, err := h.CustomEnrichment.SaveManualClassification(r.Context(), auth.UserID, req)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, map[string]any{
		"catalog_id": row.CatalogID,
		"cleared":    row.Cleared == 1,
		"origin":     row.Origin,
		"updated_at": row.UpdatedAt,
	})
}

// HandleUndoClassification POST /v1/plugins/classification/undo
// 撤销指定条目最近一次手动或采用的分类变更。
func (h *PluginHandler) HandleUndoClassification(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil {
		httputil.RespondError(w, "invalid request body", nil, http.StatusBadRequest)
		return
	}
	var req struct {
		CatalogID string `json:"catalog_id"`
	}
	if err := json.Unmarshal(body, &req); err != nil || strings.TrimSpace(req.CatalogID) == "" {
		httputil.RespondError(w, "catalog_id is required", nil, http.StatusBadRequest)
		return
	}
	auth := authcontext.FromContext(r.Context())
	restored, err := h.CustomEnrichment.UndoClassification(r.Context(), auth.UserID, strings.TrimSpace(req.CatalogID))
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, map[string]any{
		"status":   "undone",
		"restored": restored != nil,
	})
}

// HandleCreateEnrichmentDraft POST /v1/plugins/enrichment/drafts
// 显式触发自建扩展“建议分类 + 生成中文说明”预览草稿任务（内置来源 403 拒绝）。
func (h *PluginHandler) HandleCreateEnrichmentDraft(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		httputil.RespondError(w, "invalid request body", nil, http.StatusBadRequest)
		return
	}
	var req enrichmentDraftHTTPRequest
	if err := json.Unmarshal(body, &req); err != nil {
		httputil.RespondError(w, "invalid json body", nil, http.StatusBadRequest)
		return
	}
	if req.Markdown != "" || req.Content != "" || req.URL != "" || req.Path != "" || req.ModelKey != "" || req.APIKey != "" {
		httputil.RespondError(w, "client-provided content, model or paths are strictly rejected", nil, http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.CatalogID) == "" {
		httputil.RespondError(w, "catalog_id is required", nil, http.StatusBadRequest)
		return
	}

	auth := authcontext.FromContext(r.Context())
	draft, err := h.CustomEnrichment.RequestDraft(r.Context(), auth.UserID, marketplace.EnrichmentDraftRequest{
		CatalogID:       strings.TrimSpace(req.CatalogID),
		ConsentOutbound: req.ConsentOutbound,
		ForceRefresh:    req.ForceRefresh,
	})
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSONStatus(w, http.StatusAccepted, draft)
}

// HandleGetEnrichmentDraft GET /v1/plugins/enrichment/drafts?draft_id=... 或 ?catalog_id=...
func (h *PluginHandler) HandleGetEnrichmentDraft(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	auth := authcontext.FromContext(r.Context())
	draftID := strings.TrimSpace(r.URL.Query().Get("draft_id"))
	if draftID != "" {
		draft, err := h.CustomEnrichment.GetDraft(r.Context(), auth.UserID, draftID)
		if err != nil {
			writeEnrichmentError(w, err)
			return
		}
		httputil.WriteJSON(w, draft)
		return
	}
	catalogID := strings.TrimSpace(r.URL.Query().Get("catalog_id"))
	if catalogID == "" {
		httputil.RespondError(w, "draft_id or catalog_id is required", nil, http.StatusBadRequest)
		return
	}
	drafts, err := h.CustomEnrichment.ListDraftsByCatalog(r.Context(), auth.UserID, catalogID)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, map[string]any{"drafts": drafts})
}

// HandleAdoptEnrichmentDraft POST /v1/plugins/enrichment/drafts/{draftID}/adopt
func (h *PluginHandler) HandleAdoptEnrichmentDraft(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	draftID := strings.TrimSpace(r.PathValue("draftID"))
	if draftID == "" {
		httputil.RespondError(w, "draftID is required", nil, http.StatusBadRequest)
		return
	}
	var req marketplace.AdoptDraftRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		httputil.RespondError(w, "invalid request body", nil, http.StatusBadRequest)
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			httputil.RespondError(w, "invalid json body", nil, http.StatusBadRequest)
			return
		}
	}
	auth := authcontext.FromContext(r.Context())
	draft, err := h.CustomEnrichment.AdoptDraft(r.Context(), auth.UserID, draftID, req)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, draft)
}

// HandleRejectEnrichmentDraft POST /v1/plugins/enrichment/drafts/{draftID}/reject
func (h *PluginHandler) HandleRejectEnrichmentDraft(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	draftID := strings.TrimSpace(r.PathValue("draftID"))
	auth := authcontext.FromContext(r.Context())
	draft, err := h.CustomEnrichment.RejectDraft(r.Context(), auth.UserID, draftID)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, draft)
}

// HandleCancelEnrichmentDraft POST /v1/plugins/enrichment/drafts/{draftID}/cancel
func (h *PluginHandler) HandleCancelEnrichmentDraft(w http.ResponseWriter, r *http.Request) {
	if h.CustomEnrichment == nil {
		httputil.RespondError(w, "enrichment service not initialized", nil, http.StatusServiceUnavailable)
		return
	}
	if !h.requireEnrichmentManageAuth(w, r) {
		return
	}
	draftID := strings.TrimSpace(r.PathValue("draftID"))
	auth := authcontext.FromContext(r.Context())
	draft, err := h.CustomEnrichment.CancelDraft(r.Context(), auth.UserID, draftID)
	if err != nil {
		writeEnrichmentError(w, err)
		return
	}
	httputil.WriteJSON(w, draft)
}

func writeEnrichmentError(w http.ResponseWriter, err error) {
	msg := err.Error()
	for _, token := range []struct {
		key    string
		status int
	}{
		{"builtin_translation_managed", http.StatusForbidden},
		{"enrichment_disabled", http.StatusForbidden},
		{"private_outbound_approval_required", http.StatusForbidden},
		{"consent_model_changed", http.StatusForbidden},
		{"consent_source_changed", http.StatusForbidden},
		{"consent_scope_mismatch", http.StatusForbidden},
		{"manual_classification_protected", http.StatusConflict},
		{"draft_expired_source_changed", http.StatusConflict},
		{"draft_in_progress", http.StatusConflict},
		{"policy_unavailable", http.StatusServiceUnavailable},
		{"provider_unavailable", http.StatusServiceUnavailable},
	} {
		if strings.Contains(msg, token.key) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(token.status)
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"error": token.key,
				"code":  token.key,
			}); encErr != nil {
				slog.Warn("plugin_enrichment_handler: encode error response failed", "err", encErr)
			}
			return
		}
	}
	httputil.RespondError(w, "", err, apperr.HTTPStatus(apperr.CodeOf(err)))
}
