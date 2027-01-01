package marketplace

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

const officialID = "polarisagi/polaris-official"
const officialURL = "https://github.com/" + officialID

//go:embed upstreams.schema.json
var upstreamSchema string

type upstreamEntry struct {
	Kind, Mode, Homepage, Availability string
	Card                               struct {
		Zh                                struct{ Name, Summary string }
		Topic, Department, Industry, Life []string
	}
	Source upstreamSource
}

type upstreamSource struct {
	Type, URL, Path, SHA, SHA256, Integrity string
	MCPServers                              map[string]pluginspec.MCPServer
	UserConfig                              map[string]pluginspec.UserConfigOption
}

func invalidSource(msg string) error { return apperr.New(apperr.CodeInvalidInput, "upstream: "+msg) }

// 标准库默认让后一个同名键覆盖前者，签入目录与发行清单都不能有歧义。
func uniqueJSON(raw []byte) bool {
	if len(raw) > 8<<20 || !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var read func(int) bool
	read = func(depth int) bool {
		if depth > 48 {
			return false
		}
		t, err := dec.Token()
		if err != nil {
			return false
		}
		if t != json.Delim('{') && t != json.Delim('[') {
			return true
		}
		keys := map[string]bool{}
		for dec.More() {
			if t == json.Delim('{') {
				k, _ := dec.Token()
				key, ok := k.(string)
				if !ok || keys[key] {
					return false
				}
				keys[key] = true
			}
			if !read(depth + 1) {
				return false
			}
		}
		_, err = dec.Token()
		return err == nil
	}
	return read(0)
}

func fixedSchema() (*jsonschema.Schema, error) {
	// RE2 不支持负向前瞻，路径段的 . 和 .. 另由 fs.ValidPath 拒绝。
	raw := strings.ReplaceAll(upstreamSchema, `(?!\\.{1,2}(?:/|$))`, "")
	var doc any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, invalidSource("invalid embedded schema")
	}
	c := jsonschema.NewCompiler()
	const id = "urn:polaris:upstreams:v2"
	if err := c.AddResource(id, doc); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "upstream schema", err)
	}
	schema, err := c.Compile(id)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "compile upstream schema", err)
	}
	return schema, nil
}

func parseUpstreams(raw []byte) ([]protocol.RegistryEntry, map[string]string, error) {
	var root map[string]any
	if !uniqueJSON(raw) || json.Unmarshal(raw, &root) != nil || root["version"] != float64(2) {
		return nil, nil, invalidSource("invalid or duplicate JSON keys / unsupported version")
	}
	items, ok := root["entries"].(map[string]any)
	if !ok || len(items) == 0 {
		return nil, nil, invalidSource("missing entries")
	}
	schema, err := fixedSchema()
	if err != nil {
		return nil, nil, err
	}
	rejected := map[string]string{}
	var rows []protocol.RegistryEntry
	for _, key := range slices.Sorted(maps.Keys(items)) {
		root["entries"] = map[string]any{key: items[key]}
		if schema.Validate(root) != nil {
			rejected[key] = "V2 schema mismatch"
			continue
		}
		data, _ := json.Marshal(items[key])
		var item upstreamEntry
		if json.Unmarshal(data, &item) != nil || !fs.ValidPath(firstNonEmpty(item.Source.Path, ".")) {
			rejected[key] = "invalid fields or path"
			continue
		}
		if item.Mode != "upstream" {
			continue
		}
		entry, err := item.registry(key, data)
		if err != nil {
			rejected[key] = err.Error()
			continue
		}
		rows = append(rows, entry)
	}
	if len(rejected) == len(items) {
		return nil, rejected, invalidSource("all entries rejected")
	}
	return rows, rejected, nil
}

func (e upstreamEntry) registry(key string, data []byte) (protocol.RegistryEntry, error) {
	src := e.Source
	card := e.Card
	u, err := url.Parse(src.URL)
	if err != nil {
		return protocol.RegistryEntry{}, invalidSource("invalid URL")
	}
	kind, publisher, version := e.Kind, u.Hostname(), src.SHA
	pin := fmt.Sprintf("%x", sha256.Sum256(mustSourceJSON(data)))
	switch src.Type {
	case "git":
		if strings.Contains(strings.ToLower("/"+src.Path+"/"), "/.git/") {
			return protocol.RegistryEntry{}, invalidSource("reserved Git path")
		}
	case "archive":
		if src.SHA256 == "" {
			return protocol.RegistryEntry{}, invalidSource("缺少 sha256，请刷新目录")
		}
		version = u.Query().Get("version")
		publisher += "/" + firstNonEmpty(u.Query().Get("owner"), strings.Split(u.Query().Get("slug"), "/")[0])
	case "mcp":
		kind = "connector"
		for name, srv := range src.MCPServers {
			if err := src.validateServer(name, srv); err != nil {
				return protocol.RegistryEntry{}, err
			}
			endpoint, parseErr := url.Parse(srv.URL)
			if parseErr != nil {
				return protocol.RegistryEntry{}, invalidSource("invalid MCP URL")
			}
			publisher, version = endpoint.Hostname(), pin
			if srv.Type == "stdio" {
				publisher = "npm/" + srv.Args[1][:strings.LastIndexByte(srv.Args[1], '@')]
				version = srv.Args[1][strings.LastIndexByte(srv.Args[1], '@')+1:]
			}
		}
	}
	return protocol.RegistryEntry{ID: officialID + "/" + key, Name: key, Type: e.Kind, Publisher: publisher, Version: version,
		BrowseKinds: []string{kind}, Homepage: e.Homepage, Description: card.Zh.Summary, NameZh: card.Zh.Name, SummaryZh: card.Zh.Summary,
		Topics: card.Topic, Departments: card.Department, Industries: card.Industry, Life: card.Life, Upstream: data, SourcePin: pin}, nil
}

func mustSourceJSON(data []byte) []byte {
	var fields map[string]any
	if json.Unmarshal(data, &fields) != nil {
		return nil
	}
	b, _ := json.Marshal([]any{fields["kind"], fields["source"], fields["availability"]})
	return b
}

func (s upstreamSource) validateServer(name string, srv pluginspec.MCPServer) error {
	valid := regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	if ok, _ := regexp.MatchString(`^[a-zA-Z0-9_.-]+$`, name); !ok {
		return invalidSource("invalid MCP name")
	}
	for k, opt := range s.UserConfig {
		if !valid.MatchString(k) || opt.Sensitive && len(opt.Default) > 0 || !slices.Contains([]string{"string", "number", "boolean"}, opt.Type) {
			return invalidSource("invalid userConfig")
		}
	}
	if srv.Type == "stdio" && s.Integrity == "" {
		return invalidSource("缺少 integrity，请刷新目录")
	}
	if err := checkProcessFields(srv, valid); err != nil {
		return err
	}
	return s.validateTemplates(srv)
}

func (s *CatalogSync) mergeUpstreams(root string, local []protocol.RegistryEntry) ([]protocol.RegistryEntry, error) {
	if !resolvedPathWithinRoot(root, root+"/catalog/upstreams.json") {
		return nil, invalidSource("catalog escapes marketplace")
	}
	raw, err := os.ReadFile(root + "/catalog/upstreams.json")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNotFound, "upstream catalog unavailable", err)
	}
	rows, bad, err := parseUpstreams(raw)
	for key, msg := range bad {
		slog.Warn("marketplace: skipped upstream", "key", key, "reason", msg)
	}
	if err != nil {
		return nil, err
	}
	seen := s.LegacyCatalogAliases()
	for _, e := range local {
		seen[e.ID] = e.ID
	}
	for _, e := range rows {
		if _, ok := seen[e.ID]; ok {
			slog.Warn("marketplace: upstream ID conflicts with local or legacy package", "id", e.ID)
			continue
		}
		local = append(local, e)
	}
	if err := applyBindings(root, local); err != nil {
		return nil, err
	}
	return local, nil
}

func noLocalManifest(root string) bool {
	for _, rel := range []string{"/.claude-plugin/marketplace.json", "/.agents/plugins/marketplace.json"} {
		if _, err := os.Lstat(root + rel); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

func checkProcessFields(srv pluginspec.MCPServer, valid *regexp.Regexp) error {
	for _, arg := range srv.Args {
		if strings.ContainsAny(arg, "$\r\n\x00") {
			return invalidSource("invalid npm argument")
		}
	}
	for k := range srv.Env {
		if !valid.MatchString(k) || strings.HasPrefix(k, "NODE") || strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_") || strings.EqualFold(k, "PATH") {
			return invalidSource("unsafe environment key")
		}
	}
	return nil
}

func (s upstreamSource) validateTemplates(srv pluginspec.MCPServer) error {
	for k, v := range srv.Headers {
		if !slices.Contains([]string{"Authorization", "WyHeader"}, k) || !strings.Contains(v, "${user_config.") {
			return invalidSource("unsafe MCP header")
		}
	}
	for _, v := range append(append(slices.Collect(maps.Values(srv.Headers)), slices.Collect(maps.Values(srv.Env))...), srv.URL) {
		if strings.ContainsAny(v, "\r\n\x00") {
			return invalidSource("invalid control character")
		}
		for _, p := range strings.Split(v, "${")[1:] {
			expr, _, ok := strings.Cut(p, "}")
			key := strings.TrimPrefix(expr, "user_config.")
			opt, exists := s.UserConfig[key]
			if !ok || key == expr || !exists || opt.Sensitive && v == srv.URL {
				return invalidSource("undeclared or unsafe variable")
			}
		}
	}
	return nil
}
