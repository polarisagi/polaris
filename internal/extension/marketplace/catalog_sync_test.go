package marketplace

import (
	"os"
	"path/filepath"
	"strings"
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

func TestPluginEntries_SkipsUndeclaredRoles(t *testing.T) {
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

func TestOfficialWorkbenchCatalog(t *testing.T) {
	root, err := filepath.Abs("../../../../polaris-plugins-official")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(root); os.IsNotExist(err) {
		t.Skip("official checkout unavailable")
	}
	entries, err := pluginEntries(protocol.Marketplace{ID: "local/official"}, root, false)
	if err != nil {
		t.Fatal(err)
	}
	count, total := 0, 0
	targets := map[string]string{}
	roles := map[string]string{}
	for _, e := range entries {
		for _, x := range e.Experts {
			roles[e.Name+":"+x.ID] = x.Type + ":" + x.EntryAgent
		}
		if e.Workbench == nil {
			continue
		}
		count++
		if len(e.BrowseKinds) != 1 || e.BrowseKinds[0] != "workbench" {
			t.Fatal(e.Name, e.BrowseKinds)
		}
		for _, task := range e.Workbench.Tasks {
			total++
			if task.Invalid {
				t.Fatal(task)
			}
			targets[task.Title] = task.Target
		}
	}
	t.Logf("workbenches=%d tasks=%d expert entries=%d", count, total, len(roles))
	if count != 12 || total != 38 || roles[targets["排查回归"]] != "team:parallel-lead" || roles[targets["审查推广文案"]] != "agent:marketing-reviewer" {
		t.Fatal(targets, roles[targets["审查推广文案"]])
	}
	if target := targets["制作复盘图表"]; target != "data-analysis:data-analysis-expert" || !strings.HasPrefix(roles[target], "agent:") {
		t.Fatal(target, roles[target])
	}
}

func TestLegacyTeamsSourceWithExplicitEntries(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		".claude-plugin/marketplace.json": `{"name":"sample","plugins":[{"name":"pair","source":"./teams/pair"}]}`,
		"teams/pair/plugin.json": `{"name":"pair","extensions":{"ai.polarisagi":{"experts":[
 {"id":"single","type":"agent","entryAgent":"first","displayName":{"en":"First"},"description":{"en":"Test"}},
 {"id":"pair","type":"team","entryAgent":"lead","members":["lead","member"],"displayName":{"en":"Lead"},"description":{"en":"Test"}}]}}}`,
		"teams/pair/agents/first.md":  "---\nname: first\ndescription: First\n---\nFirst",
		"teams/pair/agents/lead.md":   "---\nname: lead\ndescription: Lead\n---\nLead",
		"teams/pair/agents/member.md": "---\nname: member\ndescription: Member\n---\nMember",
	})
	rows, err := pluginEntries(protocol.Marketplace{ID: "sample"}, root, false)
	if err != nil || len(rows) != 1 || len(rows[0].Experts) != 2 || rows[0].Experts[0].Type != "agent" || rows[0].Experts[1].Type != "team" {
		t.Fatalf("legacy entries: %+v %v", rows, err)
	}
}
