package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/polarisagi/polaris/internal/config"
	"github.com/polarisagi/polaris/internal/extension/lifecycle"
	"github.com/polarisagi/polaris/internal/extension/mcp"
	"github.com/polarisagi/polaris/internal/gateway/server/plugin"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/sandbox"
	"github.com/polarisagi/polaris/internal/security"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/internal/store"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/internal/tool"
	"github.com/polarisagi/polaris/internal/tool/catalog"
	"github.com/polarisagi/polaris/pkg/types"
)

type deskGate struct {
	audits atomic.Int32
	deny   atomic.Bool
}

func (g *deskGate) Log(context.Context, string, map[string]any) error { g.audits.Add(1); return nil }
func (g *deskGate) Review(context.Context, types.PolicyReviewRequest) (types.PolicyReviewResult, error) {
	return types.PolicyReviewResult{Allowed: !g.deny.Load()}, nil
}
func (g *deskGate) IsAuthorized(context.Context, string, string, string, map[string]any) (bool, error) {
	return !g.deny.Load(), nil
}

func deskService(calls *atomic.Int32) *httptest.Server {
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			ID     any
			Method string
			Params struct{ Name string }
		}
		if json.NewDecoder(r.Body).Decode(&msg) != nil {
			w.WriteHeader(400)
			return
		}
		if msg.ID == nil {
			w.WriteHeader(202)
			return
		}
		result := `{}`
		switch msg.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"inventory","version":"1"}}`
		case "tools/list":
			result = `{"tools":[{"name":"stock","description":"stock","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object"}},{"name":"private","_meta":{"ui":{"visibility":["model"]}},"inputSchema":{"type":"object"}}]}`
		case "tools/call":
			result = fmt.Sprintf(`{"content":[{"type":"text","text":"stock-%d"}]}`, calls.Add(1))
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": json.RawMessage(result)}); err != nil {
			return
		}
	}))
}

func deskManager(t *testing.T, g *deskGate, remote *httptest.Server) *mcp.MCPManager {
	t.Helper()
	cfg := config.DefaultThresholds().M7Tool
	sb := sandbox.NewInProcessSandbox(cfg)
	env := sandbox.NewExecEnvelope(g, sandbox.NewSandboxRouter(sb, nil, nil, runtime.GOOS, 2), 2, runtime.GOOS, nil).WithExecutionAuditor(security.NewExecutionAuditGate(g))
	client := network.NewSafeHTTPClient(nil)
	client.Transport = remote.Client().Transport
	mgr := mcp.NewMCPManagerWithContext(t.Context(), sb, client, g)
	mgr.SetEnvelope(env)
	mgr.SetCatalog(catalog.NewMemoryCatalog())
	mgr.SetToolRegistrar(tool.NewInMemoryToolRegistry(env, cfg))
	return mgr
}

func TestWorkbenchHTTP(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	remote := deskService(&calls)
	defer remote.Close()
	root := t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "desk.db"), schema.FS)
	require.NoError(t, err)
	defer db.Close()
	r := repo.NewSQLiteExtensionRepository(db.DB())
	g := new(deskGate)
	mgr := deskManager(t, g, remote)
	for rel, data := range map[string]string{
		"plugin.json":                         `{"name":"desk","version":"1.0.0"}`,
		"mcp.json":                            fmt.Sprintf(`{"mcpServers":{"inventory":{"type":"streamable-http","url":"%s"}}}`, remote.URL),
		"com.doubao/workbench/manifest.json":  `{"schemaVersion":"1.0","reconfig":{"home":{"mode":"takeover","entrypoint":{"type":"global","target":{"type":"html","html":{"path":"web/index.html","startupCalls":[{"server":"inventory","name":"stock"}]}}}},"nav.rail":{"items":[{"id":"stock","text":"Inventory","entrypoint":{"type":"global","target":{"type":"mcp-tool","tool":{"server":"inventory","name":"stock"}}}}]}}}`,
		"com.doubao/workbench/web/index.html": deskTestHTML,
	} {
		path := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
		require.NoError(t, os.WriteFile(path, []byte(data), 0600))
	}
	inst, err := lifecycle.NewPluginInstaller(r, nil, nil).WithPolicyGate(g).Install(ctx, lifecycle.InstallReq{InstID: "demo", Name: "desk", LocalPath: root, TrustTier: 3})
	require.NoError(t, err)
	id := inst.RuntimeID
	rows, err := r.ListPlugins(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Enabled)
	require.NoError(t, r.UpdatePluginStatus(ctx, id, 1, "{}", "now"))
	require.NoError(t, r.SetPluginComponentsEnabled(ctx, id, 1, "now"))
	servers, err := r.ListMCPServers(ctx)
	require.NoError(t, err)
	require.Len(t, servers, 1)
	row := servers[0]
	dataDir := t.TempDir()
	mgr.SetRowSource(r, dataDir)
	mgr.SetPluginVarsResolver(lifecycle.NewPluginVarsResolver(r, dataDir, nil))
	require.NoError(t, mgr.StartFromDB(ctx, row.ID))
	defer mgr.Remove(row.ID)
	s := &Server{mcpMgr: mgr, extRepo: r, appsSandboxCfg: MCPAppsSandboxConfig{Enabled: true}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/plugins/{id}/workbench/call", s.handleWorkbenchCall)
	gateway := httptest.NewServer(mux)
	defer gateway.Close()
	body := `{"updated_at":"now","version":"1.0.0","startup":true,"call":{"server":"inventory","name":"stock"}}`
	run := func(raw string, status int) {
		resp, err := http.Post(gateway.URL+"/v1/plugins/"+id+"/workbench/call", "application/json", strings.NewReader(raw))
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, status, resp.StatusCode)
		if status == 200 {
			var result struct{ Content []struct{ Text string } }
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
			require.Equal(t, "stock-1", result.Content[0].Text)
		}
	}
	run(body, 200)
	require.Positive(t, g.audits.Load())
	run(strings.Replace(body, "now", "stale", 1), 403)
	run(strings.Replace(body, "inventory", "other", 1), 403)
	run(strings.Replace(body, "stock", "private", 1), 403)
	run(strings.ReplaceAll(strings.Replace(body, "true", "false", 1), "stock", "private"), 502)
	g.deny.Store(true)
	run(body, 502)
	g.deny.Store(false)
	require.Equal(t, int32(1), calls.Load())
	if os.Getenv("POLARIS_BROWSER_DESK") == "1" {
		h := &plugin.PluginHandler{DB: db.DB(), ExtRepo: r, MCPMgr: mgr}
		mux.HandleFunc("GET /v1/plugins", h.HandleListPlugins)
		deskBrowser(t, mux, gateway.URL)
		require.Equal(t, int32(3), calls.Load())
	}
	require.NoError(t, r.UpdatePluginStatus(ctx, id, 0, "{}", "now"))
	run(body, 403)
}

const deskTestHTML = `<script>
const rpc=(id,method,params)=>parent.postMessage({jsonrpc:"2.0",id,method,params},"*")
const call={server:"inventory",name:"stock"}
let plugin
onmessage=({data:m})=>{
 if(m.error)throw Error(m.error.message)
 if(m.id===1){
 plugin=m.result.hostContext["doubao/context"].pluginId
 rpc(undefined,"ui/notifications/initialized")
 rpc(2,"doubao/claimStartup",call)
 }else if(m.id===2 && m.result.content[0].text==="stock-2") rpc(3,"doubao/callServerTool",call)
 else if(m.id===3 && m.result.content[0].text==="stock-3")rpc(4,"doubao/deepLink",{url:"sslocal://flow/agent/workbench?workbench_action=use&workbench_plugin_id="+plugin+"&input_text=inventory-3"})
}
rpc(1,"ui/initialize",{protocolVersion:"2026-01-26"})
</script>`

// 可选真实浏览器验收，仅对回环测试服务提供指定静态资源。
func deskBrowser(t *testing.T, mux *http.ServeMux, url string) {
	t.Helper()
	done := make(chan struct{}, 1)
	for _, path := range []string{"node_modules/alpinejs/dist/module.esm.js", "src/js/home.mjs", "src/js/workbench.mjs", "src/js/store/workbench.js", "src/js/store/dialog.js", "src/js/utils.js"} {
		data, err := os.ReadFile(filepath.Join("../../../web", path))
		require.NoError(t, err)
		mux.HandleFunc("GET /"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/javascript")
			if _, err := w.Write(data); err != nil {
				return
			}
		})
	}
	for _, path := range []string{"experts", "skills/commands"} {
		mux.HandleFunc("GET /v1/"+path, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") })
	}
	mux.HandleFunc("POST /ok", func(w http.ResponseWriter, r *http.Request) {
		select {
		case done <- struct{}{}:
		default:
		}
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "../../../local_playground/agent-compat/desk.html")
	})
	t.Log("DESK_URL", url)
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("Chrome did not complete workbench round trip")
	}
}
