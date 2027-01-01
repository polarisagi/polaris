package plugin

import (
	"net/http"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/gateway/httputil"
)

// 只公开能力摘要。正文、文件路径、命令参数和凭据不进入预览响应。
func (h *PluginHandler) previewSource(w http.ResponseWriter, r *http.Request, source string) {
	if h.InstallMgr == nil || h.InstallMgr.AuthorizeAction(r.Context(), requestPrincipal(r), "plugin:manage", nil) != nil {
		httputil.RespondError(w, "preview denied", nil, http.StatusForbidden)
		return
	}
	src, err := pluginspec.ParseSourceSpec(source)
	if err != nil {
		httputil.RespondError(w, "invalid source", nil, http.StatusBadRequest)
		return
	}
	p, digest, err := marketplace.PreviewLocal(src)
	if err != nil {
		httputil.RespondError(w, "preview unavailable", err, http.StatusBadRequest)
		return
	}
	warnings := make([]string, 0, len(p.Diagnostics))
	for _, d := range p.Diagnostics {
		warnings = append(warnings, d.Rule)
	}
	tools := make(map[string][]string)
	for _, a := range p.Agents {
		tools[a.Name] = a.Tools
	}
	servers := make(map[string]string)
	for _, s := range p.MCPServers {
		servers[s.Name] = s.Type
	}
	httputil.WriteJSON(w, map[string]any{"name": p.Name, "version": p.Version, "formats": p.Formats, "digest": digest,
		"experts": len(p.Experts), "skills": len(p.Skills), "workbench": p.Workbench != nil, "hooks": len(p.Hooks), "agents": tools,
		"mcp": servers, "settings": len(p.UserConfig), "tasks": len(p.ScheduledTasks), "diagnostics": warnings})
}
