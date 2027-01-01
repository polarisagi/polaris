package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/gateway/httputil"
	"github.com/polarisagi/polaris/internal/protocol"
)

type deskRequest struct {
	Version string                 `json:"version"`
	Updated string                 `json:"updated_at"`
	Startup bool                   `json:"startup"`
	Call    protocol.WorkbenchCall `json:"call"`
}

// 随包首页没有会话读取权。只接受安装快照中的服务别名，不接受端点或会话标识。
func (s *Server) handleWorkbenchCall(w http.ResponseWriter, r *http.Request) {
	var req deskRequest
	req.Call.Arguments = map[string]any{}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || req.Call.Arguments == nil || req.Call.Name == "" || len(req.Call.Name) > 256 {
		http.Error(w, "invalid workbench request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	id := r.PathValue("id")
	serverID := s.workbenchServer(ctx, id, req)
	if serverID == "" {
		http.Error(w, "workbench tool unavailable", http.StatusForbidden)
		return
	}
	result, err := s.mcpMgr.CallToolAsApp(ctx, serverID, req.Call.Name, req.Call.Arguments, "", "workbench:"+id)
	if err != nil || !json.Valid(result) {
		http.Error(w, "workbench call failed", http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, result)
}

func (s *Server) workbenchServer(ctx context.Context, id string, req deskRequest) string {
	if s.extRepo == nil || s.mcpMgr == nil || !s.appsSandboxCfg.Enabled {
		return ""
	}
	rows, err := s.extRepo.ListPlugins(ctx)
	if err != nil {
		return ""
	}
	for _, row := range rows {
		if row.ID != id || !row.Enabled || row.Version != req.Version || row.UpdatedAt != req.Updated {
			continue
		}
		var p pluginspec.Plugin
		if json.Unmarshal([]byte(row.Manifest), &p) != nil || p.Workbench == nil || !slices.Contains(p.Formats, "doubao") {
			return ""
		}
		serverID := "plugin_" + id + "_" + req.Call.Server
		if !s.validDeskBinding(ctx, id, serverID, &p, req) {
			return ""
		}
		return serverID
	}
	return ""
}

func (s *Server) validDeskBinding(ctx context.Context, id, serverID string, p *pluginspec.Plugin, req deskRequest) bool {
	row, err := s.extRepo.GetMCPServer(ctx, serverID)
	if err != nil || row == nil || !row.Enabled || row.PluginID != id || row.Transport != string(protocol.MCPStreamableHTTP) {
		return false
	}
	if !slices.ContainsFunc(p.MCPServers, func(m pluginspec.MCPServer) bool {
		return m.Name == req.Call.Server && m.URL == row.URL && m.Type == pluginspec.MCPTypeHTTP
	}) {
		return false
	}
	if !s.mcpMgr.IsServerConnected(serverID) {
		return false
	}
	if !req.Startup {
		return true
	}
	return slices.ContainsFunc(p.Workbench.StartupCalls, func(c protocol.WorkbenchCall) bool { return reflect.DeepEqual(c, req.Call) }) && deskReadOnly(s.mcpMgr.ListServers(), serverID, req.Call.Name)
}

// 只读提示只是启动预取的额外过滤，实际执行仍须经 MCP Apps 权限与审计链。
func deskReadOnly(servers []protocol.MCPServerInfo, id, name string) bool {
	for _, server := range servers {
		if server.ID != id {
			continue
		}
		for _, tool := range server.Tools {
			a := tool.Annotations
			if tool.Name == name && a != nil && a.ReadOnlyHint != nil && *a.ReadOnlyHint {
				return a.DestructiveHint == nil || !*a.DestructiveHint
			}
		}
	}
	return false
}
