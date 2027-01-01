package pluginspec

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/internal/protocol"
)

const deskDir = "com.doubao/workbench/"

type deskAction struct {
	Type   string
	Target struct{ Type, ID, URL, Content string }
}
type deskIcon struct {
	Icon  string
	Icons []struct{ Src, Theme string }
}
type deskItem struct {
	deskIcon
	ID, Text, Title string
	Action          deskAction
	Entrypoint      struct {
		Type   string
		Target struct {
			Type string
			Tool json.RawMessage
		}
	}
	Items []deskItem
}
type deskManifest struct {
	SchemaVersion, AdditionalContext string
	Appearance                       struct{ ThemeID string }
	Reconfig                         struct {
		Home struct {
			Mode    string
			Welcome struct {
				Title string
				deskIcon
			}
			ConversationOpenMode string
			Entrypoint           struct {
				Type   string
				Target struct {
					Type string
					HTML struct {
						Path         string
						StartupCalls []json.RawMessage
					}
				}
			}
		}
		Recommendations struct{ Persistent, HomeOnly, ConversationOnly []deskItem }
		Menu            struct{ Items []deskItem } `json:"settings.more-menu"`
		Nav             struct{ Items []deskItem } `json:"nav.rail"`
	}
}

func loadDoubao(root string) (*Plugin, error) {
	var meta struct {
		Name, DisplayName, Description, Version string
		Extensions                              struct {
			Doubao struct{ DisplayName string } `json:"com.doubao"`
		}
	}
	var m deskManifest
	if readLocalJSON(root, "plugin.json", &meta) != nil || !validPluginName(meta.Name) || readLocalJSON(root, deskDir+"manifest.json", &m) != nil || m.SchemaVersion != "1.0" {
		return nil, ErrInvalidPlugin
	}
	h := m.Reconfig.Home
	w := &protocol.Workbench{Version: 1, Name: firstNonEmpty(meta.Extensions.Doubao.DisplayName, meta.DisplayName, meta.Name), Description: meta.Description, Greeting: h.Welcome.Title, Mode: firstNonEmpty(h.Mode, "overlay"), Context: m.AdditionalContext, Theme: m.Appearance.ThemeID, Tasks: []protocol.WorkbenchTask{}}
	p := &Plugin{Root: root, Name: meta.Name, DisplayName: w.Name, Version: meta.Version, Description: w.Description, Formats: []ManifestFormat{"doubao"}, Workbench: w, DefaultEnabled: true}
	if h.ConversationOpenMode != "" && h.ConversationOpenMode != "conversation-page" {
		w.Limitations = append(w.Limitations, "conversationOpenMode "+h.ConversationOpenMode)
	}
	loadDeskServers(p)
	if !m.resources(root, w) {
		return nil, ErrInvalidPlugin
	}
	switch w.Mode {
	case "overlay":
	case "takeover":
		e := h.Entrypoint
		if e.Type != "global" || e.Target.Type != "html" {
			return nil, ErrInvalidPlugin
		}
		var err error
		w.HomeHTML, err = deskPage(root, e.Target.HTML.Path)
		if err != nil {
			return nil, err
		}
		if !deskStartup(w, e.Target.HTML.StartupCalls) {
			return nil, ErrInvalidPlugin
		}
	default:
		return nil, ErrInvalidPlugin
	}
	return p, nil
}

func (m deskManifest) resources(root string, w *protocol.Workbench) bool {
	const file = deskDir + "preinstall-resources.json"
	var pre struct{ PreinstallResources []protocol.WorkbenchResource }
	if present(root, file) && readLocalJSON(root, file, &pre) != nil {
		return false
	}
	known := map[string]bool{}
	for _, r := range pre.PreinstallResources {
		key := r.Type + ":" + r.ID
		if (r.Type != "skill" && r.Type != "plugin") || strings.TrimSpace(r.ID) == "" || known[key] || !slices.Contains([]string{"official", "enterprise", "personal", "store"}, r.Source) {
			return false
		}
		known[key] = true
	}
	w.Resources = pre.PreinstallResources
	return m.loadTasks(root, w, known)
}

func (m deskManifest) loadTasks(root string, w *protocol.Workbench, known map[string]bool) bool {
	c := m.Reconfig
	assets, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer assets.Close()
	bundle := homeBundle{dir: assets, left: 1 << 20}
	w.Icon = c.Home.Welcome.data(&bundle)
	items := c.Recommendations
	if len(items.Persistent)+len(items.HomeOnly)+len(items.ConversationOnly) > 50 {
		return false
	}
	seen := map[string]bool{}
	for _, group := range []struct {
		scope string
		items []deskItem
	}{{"persistent", items.Persistent}, {"homeOnly", items.HomeOnly}, {"conversationOnly", items.ConversationOnly}, {"menu", c.Menu.Items}, {"nav", c.Nav.Items}} {
		for _, item := range group.items {
			if group.scope != "menu" && group.scope != "nav" {
				if item.ID == "" || seen[item.ID] {
					return false
				}
				seen[item.ID] = true
			}
			task := item.task(known)
			task.Icon = item.data(&bundle)
			if group.scope == "nav" || group.scope == "menu" {
				item.bindEntry(&task, w.Servers)
			}
			task.Scope = group.scope
			w.Tasks = append(w.Tasks, task)
		}
	}
	return true
}

func (d deskItem) task(known map[string]bool) protocol.WorkbenchTask {
	t := d.Action.Target
	a := protocol.WorkbenchTask{Title: firstNonEmpty(d.Text, d.Title, d.ID), Invalid: true}
	switch d.Action.Type {
	case "select-resource":
		a.Target = t.Type + ":" + t.ID
		if !known[a.Target] {
			return a
		}
		for _, item := range d.Items {
			q := item.Action.Target
			if item.Action.Type != "prefill" || item.Text == "" || (q.Type != "" && (q.Type != "prompt" || strings.TrimSpace(q.Content) == "")) {
				return a
			}
			a.Questions = append(a.Questions, protocol.WorkbenchTask{Title: item.Text, Prompt: firstNonEmpty(q.Content, item.Text)})
		}
	case "open-link":
		if t.Type != "link" || !httpsDeskURL(t.URL) || len(d.Items) > 0 {
			return a
		}
		a.Link = t.URL
	default:
		return a
	}
	a.Invalid = false
	return a
}

func httpsDeskURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(raw, "\\\r\n")
}

// 仅接受无内嵌凭据的远程声明，安装后须显式启用。
func loadDeskServers(p *Plugin) {
	if !present(p.Root, "mcp.json") {
		return
	}
	p.DefaultEnabled = false
	file, _, err := resolveComponentPath(p.Root, "./mcp.json", false)
	if err != nil {
		p.Workbench.Limitations = append(p.Workbench.Limitations, "mcp.json")
		return
	}
	var set mcpServerSet
	var ds diagnostics
	parseMCPFile(file, &set, &ds)
	p.Diagnostics = ds
	for _, s := range set.list() {
		if s.Type != MCPTypeHTTP || !httpsDeskURL(s.URL) || strings.ContainsAny(s.URL, "?$#") || len(s.Headers) > 0 || s.HeadersHelper != "" || s.Command != "" {
			p.Workbench.Limitations = append(p.Workbench.Limitations, "MCP "+s.Name)
			continue
		}
		p.MCPServers = append(p.MCPServers, s)
		p.Workbench.Servers = append(p.Workbench.Servers, s.Name)
	}
}

// 随包资源只能来自工作台自身的 web 目录，预览不执行脚本。
func deskPage(root, path string) (string, error) {
	if !strings.HasPrefix(path, "web/") || !strings.HasSuffix(path, ".html") || !fs.ValidPath(path) || strings.ContainsAny(path, "?#%:\\") {
		return "", ErrInvalidPlugin
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", ErrInvalidPlugin
	}
	defer dir.Close()
	f, err := dir.OpenRoot(deskDir + "web")
	if err != nil {
		return "", ErrInvalidPlugin
	}
	defer f.Close()
	return bundleHome(f, strings.TrimPrefix(path, "web/"))
}

func deskCall(raw json.RawMessage) *protocol.WorkbenchCall {
	var c protocol.WorkbenchCall
	c.Arguments = map[string]any{}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || c.Arguments == nil || c.Name == "" || len(c.Name) > 256 || c.Server == "" || len(c.Server) > 256 {
		return nil
	}
	return &c
}

func deskStartup(w *protocol.Workbench, calls []json.RawMessage) bool {
	if len(calls) > 32 {
		return false
	}
	for _, raw := range calls {
		c := deskCall(raw)
		if c == nil {
			return false
		}
		if !slices.Contains(w.Servers, c.Server) {
			w.Limitations = append(w.Limitations, "startupCalls "+c.Server)
			continue
		}
		w.StartupCalls = append(w.StartupCalls, *c)
	}
	return true
}

// 图标只接收包内位图，拒绝脚本、远程地址和跨目录引用。
func (i deskIcon) data(bundle *homeBundle) string {
	ref := i.Icon
	for _, icon := range i.Icons {
		if ref == "" || icon.Theme == "light" {
			ref = icon.Src
		}
	}
	if !strings.HasPrefix(ref, "assets/") || !fs.ValidPath(ref) || strings.ContainsAny(ref, "\\%?:#") {
		return ""
	}
	raw, err := bundle.read(deskDir + ref)
	if err != nil || len(raw) > 256<<10 {
		return ""
	}
	mime := http.DetectContentType(raw)
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
	}
	return ""
}

func (d deskItem) bindEntry(task *protocol.WorkbenchTask, servers []string) {
	e := d.Entrypoint
	if e.Type == "" {
		return
	}
	task.Invalid = true
	if d.Action.Type != "" || e.Type != "global" || e.Target.Type != "mcp-tool" {
		return
	}
	task.Tool = deskCall(e.Target.Tool)
	if task.Tool != nil {
		task.Title = firstNonEmpty(d.Text, task.Tool.Name)
		task.Invalid = !slices.Contains(servers, task.Tool.Server)
	}
}
