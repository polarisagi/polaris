package marketplace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
)

func TestSafePackagePath_AcceptsContainedAbsolutePath(t *testing.T) {
	root := t.TempDir()
	pkgDir := filepath.Join(root, "experts", "research")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	gotDir, gotRel, ok := safePackagePath(root, pkgDir)
	if !ok || gotDir != pkgDir || gotRel != "experts/research" {
		t.Fatalf("safePackagePath(%q) = (%q, %q, %v)", pkgDir, gotDir, gotRel, ok)
	}
}

func TestSafePackagePath_RejectsEscapingAbsoluteAndSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsidePackage := filepath.Join(outside, "package")
	if err := os.MkdirAll(outsidePackage, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := safePackagePath(root, outsidePackage); ok {
		t.Fatal("absolute package path outside marketplace root was accepted")
	}

	link := filepath.Join(root, "experts")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, ok := safePackagePath(root, filepath.Join(link, "package")); ok {
		t.Fatal("package path escaping through a symlink was accepted")
	}
}

func TestPluginEntries_SkipsRoleDirectories(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"experts", "teams", "plugins"} {
		path := filepath.Join(root, dir, "research")
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "plugin.json"), []byte(`{"name":"research"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marketplace := `{"name":"official","plugins":[{"name":"research","source":"./experts/research"},{"name":"research-team","source":"./teams/research"},{"name":"ordinary","source":"./plugins/research"}]}`
	marketplaceDir := filepath.Join(root, ".claude-plugin")
	if err := os.MkdirAll(marketplaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(marketplaceDir, "marketplace.json"), []byte(marketplace), 0o600); err != nil {
		t.Fatal(err)
	}

	parsed, err := pluginspec.GetMarketplace(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range parsed.Plugins {
		if !filepath.IsAbs(entry.Source.Path) {
			t.Fatalf("relative source was not normalized to absolute path: %q", entry.Source.Path)
		}
	}
	rows, err := pluginEntries(protocol.Marketplace{ID: "test/official", Name: parsed.Name, Type: "plugin"}, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "ordinary" || len(rows[0].BrowseKinds) != 1 || rows[0].BrowseKinds[0] != "plugin" {
		t.Fatalf("unexpected catalog: %+v", rows)
	}
}
