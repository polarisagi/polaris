package marketplace

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

func (f *SourceFetcher) stageUpstream(ctx context.Context, s upstreamSource, dest string) error {
	switch s.Type {
	case "git":
		got, err := f.fetchGit(ctx, s.URL, "", s.SHA, s.Path, dest)
		if err != nil {
			return err
		}
		if got.Revision != s.SHA {
			return invalidSource("Git revision mismatch")
		}
		return preserveRootLegalFiles(dest, got.RootLegalFiles)
	case "archive":
		return f.restricted().fetchRelease(ctx, s, dest)
	case "mcp":
		for _, srv := range s.MCPServers {
			if srv.Type == "stdio" {
				name, version := npmIdentity(srv)
				_, err := f.restricted().fetchNPMChecked(ctx, pluginspec.PluginSource{Package: name, Version: version}, dest, s.Integrity)
				return err
			}
			return upstreamError(os.Mkdir(dest, 0700))
		}
	}
	return invalidSource("unsupported source")
}

func npmIdentity(srv pluginspec.MCPServer) (string, string) {
	i := strings.LastIndexByte(srv.Args[1], '@')
	return srv.Args[1][:i], srv.Args[1][i+1:]
}

func checkNPMArchive(file *os.File) error {
	gz, err := gzip.NewReader(file)
	if err != nil {
		return invalidSource("invalid npm gzip")
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, 256<<20))
	seen := map[string]bool{}
	info, err := file.Stat()
	if err != nil {
		return invalidSource("missing tarball")
	}
	var size int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return invalidSource("invalid npm member")
		}
		name := strings.ToLower(strings.TrimSuffix(h.Name, "/"))
		size += h.Size
		if !strings.HasPrefix(h.Name, "package/") || !safeMember(name) || seen[name] || len(seen) >= 10000 || size > 200*info.Size() {
			return invalidSource("unsafe npm tarball")
		}
		seen[name] = true
	}
	_, err = file.Seek(0, io.SeekStart)
	return upstreamError(err)
}

func pinNode(root string, srv *pluginspec.MCPServer) error {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	var pkg struct {
		Name, Version                                        string
		Bin                                                  any
		Scripts                                              map[string]string
		Dependencies, OptionalDependencies, PeerDependencies map[string]any
	}
	name, version := npmIdentity(*srv)
	if err != nil || !uniqueJSON(data) || json.Unmarshal(data, &pkg) != nil || pkg.Name != name || pkg.Version != version {
		return invalidSource("npm package identity mismatch")
	}
	for _, key := range []string{"preinstall", "install", "postinstall", "prepare"} {
		if pkg.Scripts[key] != "" {
			return invalidSource("npm lifecycle scripts require review")
		}
	}
	if len(pkg.Dependencies)+len(pkg.OptionalDependencies)+len(pkg.PeerDependencies) > 0 {
		return invalidSource("npm 传递依赖未锁定，无法安全启用")
	}
	return bindNode(root, srv, pkg.Bin)
}
func bindNode(root string, srv *pluginspec.MCPServer, binField any) error {
	bin, _ := binField.(string)
	if m, ok := binField.(map[string]any); ok && len(m) == 1 {
		for _, v := range m {
			bin, _ = v.(string)
		}
	}
	bin = strings.TrimPrefix(bin, "./")
	if !safeMember(bin) {
		return invalidSource("missing or ambiguous npm bin")
	}
	file := filepath.Join(root, bin)
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return invalidSource("npm bin unavailable")
	}
	node, err := exec.LookPath("node")
	if err != nil || !filepath.IsAbs(node) || resolvedPathWithinRoot(root, node) {
		return invalidSource("trusted Node.js runtime unavailable")
	}
	srv.Command = node
	srv.Args = append([]string{"--no-global-search-paths", "--", file}, srv.Args[2:]...)
	return nil
}

func upstreamPlugin(root string, entry protocol.RegistryEntry) (*pluginspec.Plugin, error) {
	var e upstreamEntry
	if json.Unmarshal(entry.Upstream, &e) != nil {
		return nil, invalidSource("invalid upstream metadata")
	}
	digest, err := pluginspec.TreeDigest(root)
	if err != nil {
		return nil, upstreamError(err)
	}
	plug := &pluginspec.Plugin{}
	switch e.Kind {
	case "plugin":
		plug, err = loadReviewedPlugin(root)
		if err != nil {
			return nil, err
		}
	case "skill":
		plug.Skills, err = pluginspec.UpstreamSkills(root)
		if err != nil {
			return nil, upstreamError(err)
		}
	case "mcp":
		for name, srv := range e.Source.MCPServers {
			srv.Name = name
			if srv.Type == "stdio" {
				if err := pinNode(root, &srv); err != nil {
					return nil, err
				}
			}
			plug.MCPServers = append(plug.MCPServers, srv)
		}
		for _, k := range slices.Sorted(maps.Keys(e.Source.UserConfig)) {
			opt := e.Source.UserConfig[k]
			opt.Key = k
			plug.UserConfig = append(plug.UserConfig, opt)
		}
	default:
		return nil, invalidSource("unknown kind")
	}
	if err := bindExternal(plug, entry.Experts); err != nil {
		return nil, err
	}
	plug.UpstreamDigest = digest
	plug.Root, plug.DefaultEnabled = root, false
	plug.Name, plug.Version = "upstream-"+entry.Name, entry.Version
	plug.DisplayName, plug.Description, plug.Homepage = entry.NameZh, entry.SummaryZh, entry.Homepage
	if e.Source.Type == "archive" {
		addReleaseMeta(plug)
	}
	return plug, nil
}

func addReleaseMeta(plug *pluginspec.Plugin) {
	if raw, err := os.ReadFile(filepath.Join(plug.Root, "_meta.json")); err == nil {
		var meta struct{ Slug, Version string }
		if json.Unmarshal(raw, &meta) == nil {
			plug.Diagnostics = append(plug.Diagnostics, pluginspec.Diagnostic{Rule: "upstream.metadata", Message: fmt.Sprintf("归档内部标识 %s @ %s，安装版本 %s", meta.Slug, meta.Version, plug.Version)})
		}
	}
}

func upstreamError(err error) error {
	if err == nil {
		return nil
	}
	return apperr.Wrap(apperr.CodeInternal, "upstream install", err)
}

func loadReviewedPlugin(root string) (*pluginspec.Plugin, error) {
	plug, err := pluginspec.Load(root, pluginspec.LoadOptions{})
	if err != nil || len(plug.Formats) == 0 {
		return nil, invalidSource("missing or invalid plugin manifest")
	}
	if len(plug.Dependencies)+len(plug.MCPServers)+len(plug.Hooks)+len(plug.Channels)+len(plug.ScheduledTasks)+len(pluginspec.ListRemoteBundles(root)) > 0 {
		return nil, invalidSource("插件依赖、钩子、任务或内嵌服务需要单独审查")
	}
	for _, s := range plug.Skills {
		if s.Kind == pluginspec.SkillKindCommand {
			return nil, invalidSource("插件命令需要单独审查")
		}
	}
	for _, d := range plug.Diagnostics {
		if d.Severity == pluginspec.SeverityError {
			return nil, invalidSource("invalid plugin component: " + d.Rule)
		}
	}
	return plug, nil
}
