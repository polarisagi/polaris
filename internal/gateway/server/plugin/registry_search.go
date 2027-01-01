package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/gateway/httputil"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	apptypes "github.com/polarisagi/polaris/pkg/types"
)

func (h *PluginHandler) builtinRegistryClient() BuiltinRegistryClient {
	if h.RegistryClient != nil {
		return h.RegistryClient
	}
	if client, ok := h.CatalogSync.(BuiltinRegistryClient); ok {
		return client
	}
	return nil
}

// loadBuiltinRegistryMarketplace 读取并严格校验内置官方 MCP Registry 市场行。
// 假名、用户自建源或被篡改地址均返回 false，避免非内置源误获内置身份。
func (h *PluginHandler) loadBuiltinRegistryMarketplace(ctx context.Context) (protocol.Marketplace, bool) {
	if h.DB == nil {
		return protocol.Marketplace{}, false
	}
	var mp protocol.Marketplace
	err := h.DB.QueryRowContext(ctx,
		`SELECT id, name, type, publisher, repo_url, description, is_builtin, trust_tier, enabled, sort_order, created_at
		 FROM plugin_marketplaces WHERE id = ?`, marketplace.BuiltinMCPRegistryID).
		Scan(&mp.ID, &mp.Name, &mp.Type, &mp.Publisher, &mp.RepoURL, &mp.Description,
			&mp.IsBuiltin, &mp.TrustTier, &mp.Enabled, &mp.SortOrder, &mp.CreatedAt)
	if err != nil {
		return protocol.Marketplace{}, false
	}
	if !marketplace.IsBuiltinMCPRegistry(mp) {
		return protocol.Marketplace{}, false
	}
	return mp, true
}

// handleRegistrySearch 处理 GET /v1/plugins/catalog?view=connector&scope=registry&q=...&cursor=...
// 按需单页向固定官方 MCP Registry 搜索，只读不落库，空词零请求，短词直接提示。
func (h *PluginHandler) handleRegistrySearch(w http.ResponseWriter, r *http.Request) {
	mp, ok := h.loadBuiltinRegistryMarketplace(r.Context())
	if !ok {
		httputil.RespondError(w, "MCP Registry source is unavailable",
			apperr.New(apperr.CodeServiceUnavailable, "builtin MCP Registry not configured"), http.StatusServiceUnavailable)
		return
	}
	if mp.Enabled == 0 {
		httputil.RespondError(w, "MCP Registry source is disabled",
			apperr.New(apperr.CodeForbidden, "builtin MCP Registry disabled"), http.StatusForbidden)
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	if q == "" {
		httputil.WriteJSON(w, map[string]any{
			"catalog":     []protocol.RegistryEntry{},
			"total":       0,
			"source":      mp.ID,
			"search_only": true,
		})
		return
	}
	if utf8.RuneCountInString(q) < marketplace.RegistrySearchMinRunes {
		httputil.RespondError(w, "搜索关键词至少需要 3 个字符",
			apperr.New(apperr.CodeInvalidInput, "search query too short"), http.StatusBadRequest)
		return
	}

	client := h.builtinRegistryClient()
	if client == nil {
		httputil.RespondError(w, "MCP Registry search client unavailable",
			apperr.New(apperr.CodeServiceUnavailable, "builtin registry client nil"), http.StatusServiceUnavailable)
		return
	}

	page, err := client.SearchPage(r.Context(), q, cursor, marketplace.RegistrySearchDefaultPageLimit)
	if err != nil {
		httputil.RespondError(w, registryErrorMessage(err), err, apperr.HTTPStatus(apperr.CodeOf(err)))
		return
	}

	installed := h.GetInstalledCatalogIDs(r.Context())
	entries := page.Entries
	if entries == nil {
		entries = []protocol.RegistryEntry{}
	}
	for i := range entries {
		entries[i].MarketplaceSortOrder = mp.SortOrder
		matches := resolveInstalledMatches(entries[i], installed)
		applyInstalledMetadata(&entries[i], matches)
	}

	resp := map[string]any{
		"catalog":     entries,
		"total":       len(entries),
		"source":      mp.ID,
		"search_only": true,
	}
	if page.NextCursor != "" {
		resp["next_cursor"] = page.NextCursor
	}
	httputil.WriteJSON(w, resp)
}

func registryErrorMessage(err error) string {
	switch apperr.CodeOf(err) {
	case apperr.CodeResourceExhausted:
		return "MCP Registry 请求过于频繁，请稍后重试"
	case apperr.CodeTimeout:
		return "MCP Registry 搜索超时，请重试"
	case apperr.CodeNetworkUnavailable:
		return "无法连接 MCP Registry，请检查网络后重试"
	case apperr.CodeInvalidInput:
		return "搜索参数无效，请检查关键词后重试"
	case apperr.CodeNotFound:
		return "MCP Registry 中未找到该连接器"
	case apperr.CodeConflict:
		return "连接器版本或状态已变更，请重新搜索确认"
	default:
		return "MCP Registry 请求失败，请稍后重试"
	}
}

// resolveBuiltinRegistryInstall 安装外部 MCP Registry 条目前，向固定源按完整名称与版本精确复核。
// 拒绝浏览器伪造命令/参数/地址覆盖，校验条目活跃状态与所见内容指纹；变化时返回 409 要求重新确认。
func (h *PluginHandler) resolveBuiltinRegistryInstall(
	ctx context.Context, r *http.Request, req protocol.PluginInstallRequest,
) (protocol.RegistryEntry, int, error) {
	serverName, err := marketplace.ParseBuiltinMCPRegistryServerName(req.CatalogID)
	if err != nil {
		return protocol.RegistryEntry{}, http.StatusBadRequest, apperr.Wrap(apperr.CodeInvalidInput, "invalid builtin registry catalog_id", err)
	}
	if hasClientExecutionOverride(req) {
		return protocol.RegistryEntry{}, http.StatusBadRequest,
			apperr.New(apperr.CodeInvalidInput, "external registry install does not accept client execution overrides")
	}

	mp, status, mpErr := h.requireEnabledBuiltinRegistry(ctx)
	if mpErr != nil {
		return protocol.RegistryEntry{}, status, mpErr
	}
	client := h.builtinRegistryClient()
	if client == nil {
		return protocol.RegistryEntry{}, http.StatusServiceUnavailable,
			apperr.New(apperr.CodeServiceUnavailable, "builtin registry client unavailable")
	}

	entry, err := client.ResolveServerVersion(ctx, serverName, req.ExpectedVersion)
	if err != nil {
		return protocol.RegistryEntry{}, apperr.HTTPStatus(apperr.CodeOf(err)), apperr.Wrap(apperr.CodeOf(err), "resolve builtin registry server", err)
	}
	if st, matchErr := validateBuiltinRegistryMatch(r, req, entry); matchErr != nil {
		return protocol.RegistryEntry{}, st, matchErr
	}

	// 内置注册表条目由社区发布，强制按社区信任（TrustCommunity=2）处理。
	entry.TrustTier = int(apptypes.TrustCommunity)
	entry.MarketplaceSortOrder = mp.SortOrder
	return entry, http.StatusOK, nil
}

func hasClientExecutionOverride(req protocol.PluginInstallRequest) bool {
	return req.URL != "" || len(req.Args) > 0 || req.Name != "" || req.Timeout > 0
}

func (h *PluginHandler) requireEnabledBuiltinRegistry(ctx context.Context) (protocol.Marketplace, int, error) {
	mp, ok := h.loadBuiltinRegistryMarketplace(ctx)
	if !ok {
		return protocol.Marketplace{}, http.StatusServiceUnavailable,
			apperr.New(apperr.CodeServiceUnavailable, "builtin MCP Registry not configured")
	}
	if mp.Enabled == 0 {
		return protocol.Marketplace{}, http.StatusForbidden,
			apperr.New(apperr.CodeForbidden, "MCP Registry source is disabled")
	}
	return mp, http.StatusOK, nil
}

func validateBuiltinRegistryMatch(r *http.Request, req protocol.PluginInstallRequest, entry protocol.RegistryEntry) (int, error) {
	if req.ExpectedVersion != "" && entry.Version != req.ExpectedVersion {
		return http.StatusConflict, apperr.New(apperr.CodeConflict, "连接器版本已变化，请重新搜索确认")
	}
	seenPin := firstNonEmptyStr(req.ExpectedPin, r.Header.Get("X-Polaris-Source-Pin"))
	if seenPin != "" && seenPin != entry.SourcePin {
		return http.StatusConflict, apperr.New(apperr.CodeConflict, "连接器内容已变化，请重新搜索确认")
	}
	for key := range req.Env {
		if _, declared := entry.Env[key]; !declared {
			return http.StatusBadRequest, apperr.New(apperr.CodeInvalidInput, "undeclared environment variable in install request")
		}
	}
	return http.StatusOK, nil
}

// persistBuiltinRegistryCatalogEntry 单条写入/更新选中外部条目，禁止用 ReplaceMarketplaceCatalog 覆盖全源。
func (h *PluginHandler) persistBuiltinRegistryCatalogEntry(ctx context.Context, entry protocol.RegistryEntry) error {
	if h.ExtRepo == nil {
		return apperr.New(apperr.CodeServiceUnavailable, "extension repository unavailable")
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "marshal builtin registry entry", err)
	}
	if err := h.ExtRepo.UpsertCatalogEntry(ctx, apptypes.ExtCatalogRow{
		ID:            entry.ID,
		MarketplaceID: entry.MarketplaceID,
		Type:          entry.Type,
		Name:          entry.Name,
		Description:   entry.Description,
		Publisher:     entry.Publisher,
		TrustTier:     entry.TrustTier,
		URL:           entry.URL,
		Version:       entry.Version,
		Payload:       string(payload),
	}); err != nil {
		return apperr.Wrap(apperr.CodeOf(err), "persist builtin registry catalog entry", err)
	}
	return nil
}
