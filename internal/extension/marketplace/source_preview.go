package marketplace

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// PreviewLocal 不发起网络请求。按安装布局生成临时快照，返回摘要供确认时复核。
func PreviewLocal(src pluginspec.PluginSource) (*pluginspec.Plugin, string, error) {
	if src.Type != pluginspec.SourceRelative || !filepath.IsAbs(src.Path) {
		return nil, "", invalidSource("local package required")
	}
	info, err := os.Lstat(src.Path)
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return nil, "", invalidSource("unsupported package path")
	}
	tmp, err := os.MkdirTemp("", "polaris-preview-*")
	if err != nil {
		return nil, "", apperr.Wrap(apperr.CodeInternal, "preview", err)
	}
	defer os.RemoveAll(tmp)
	root := filepath.Join(tmp, "package")
	err = stagePreview(src, info, tmp, root)
	if err != nil {
		return nil, "", invalidSource("invalid package, link or archive limit exceeded")
	}
	return readPreview(root)
}

func stagePreview(src pluginspec.PluginSource, info os.FileInfo, tmp, root string) error {
	var err error
	switch {
	case strings.HasSuffix(strings.ToLower(src.Path), ".zip") && info.Mode().IsRegular() && info.Size() <= maxPluginDownloadBytes:
		err = extractPluginZip(src.Path, root)
	case info.IsDir() && hasPluginMarker(src.Path) && !resolvedPathWithinRoot(src.Path, tmp):
		if _, err = pluginspec.TreeDigest(src.Path); err == nil {
			err = copyTree(src.Path, root)
		}
	default:
		return invalidSource("expected a plugin directory or zip")
	}
	return err
}

func readPreview(root string) (*pluginspec.Plugin, string, error) {
	digest, err := pluginspec.TreeDigest(root)
	if err != nil {
		return nil, "", apperr.Wrap(apperr.CodeInvalidInput, "preview snapshot", err)
	}
	p, err := pluginspec.Load(root, pluginspec.LoadOptions{})
	if err != nil {
		return nil, "", invalidSource("unsupported package manifest")
	}
	return p, digest, nil
}
