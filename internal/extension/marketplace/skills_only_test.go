package marketplace

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/security/network"
)

func TestProjectSkillsOnlyKeepsSkillAssetsAndRemovesOtherComponents(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"plugin.json":                               `{"name":"finance","version":"1.0.0","hooks":"./hooks/hooks.json","mcpServers":"./.mcp.json"}`,
		".claude-plugin/plugin.json":                `{"name":"finance","hooks":"./hooks/hooks.json"}`,
		".mcp.json":                                 `{"mcpServers":{"data":{"type":"http","url":"https://example.com"}}}`,
		"hooks/hooks.json":                          `{"hooks":{"SessionStart":[]}}`,
		"commands/close.md":                         "command body",
		"agents/analyst.md":                         "agent body",
		"skills/reconciliation/SKILL.md":            "---\nname: reconciliation\ndescription: Reconciliation\n---\nSee [reference](references/rules.md) and [connectors](../../CONNECTORS.md).",
		"skills/reconciliation/references/rules.md": "rule data",
		"shared/common.md":                          "shared data",
		"CONNECTORS.md":                             "connector reference",
		"README.md":                                 "upstream readme bytes",
	})
	legal := map[string][]byte{"LICENSE": []byte("upstream root license"), "NOTICE": []byte("source notice")}
	if err := projectSkillsOnly(root, protocol.RegistryEntry{Name: "finance", Version: "2.0.0", Description: "Finance"}, legal); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".claude-plugin", ".mcp.json", "hooks", "commands", "agents"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("component path %s remained: %v", path, err)
		}
	}
	for path, want := range map[string]string{"README.md": "upstream readme bytes", "LICENSE": "upstream root license", "NOTICE": "source notice", "skills/reconciliation/references/rules.md": "rule data", "shared/common.md": "shared data", "CONNECTORS.md": "connector reference"} {
		got, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("missing resource %s: %v", path, err)
		}
		if string(got) != want {
			t.Fatalf("resource %s changed: %q", path, got)
		}
	}
	plug, err := pluginspec.Load(root, pluginspec.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plug.Skills) != 1 || len(plug.MCPServers)+len(plug.Hooks)+len(plug.Agents)+len(plug.Dependencies) != 0 {
		t.Fatalf("skills-only parse exposed non-skill components: skills=%d mcp=%d hooks=%d agents=%d deps=%d", len(plug.Skills), len(plug.MCPServers), len(plug.Hooks), len(plug.Agents), len(plug.Dependencies))
	}
}

func TestTrustedEntryPolicyOnlyTargetsRetiredMirrorPackages(t *testing.T) {
	root := protocol.Marketplace{ID: KnowledgeWorkPluginsMarketplaceID, ComponentPolicy: ComponentPolicySkillsOnly, CatalogAliases: map[string]string{
		"old/a": "anthropic/knowledge-work-plugins/finance",
	}}
	if !trustedEntryPolicy(root, "anthropic/knowledge-work-plugins/finance") {
		t.Fatal("aliased KWP package should use skills-only")
	}
	if trustedEntryPolicy(root, "anthropic/knowledge-work-plugins/community-partner") {
		t.Fatal("unmapped marketplace package must retain its declared component behavior")
	}
}

func TestKnowledgeWorkTrustedMarketplaceCannotChangeType(t *testing.T) {
	configured := protocol.Marketplace{ID: KnowledgeWorkPluginsMarketplaceID, Type: "plugin", RepoURL: knowledgeWorkPluginsRepoURL, ComponentPolicy: ComponentPolicySkillsOnly}
	sync := NewCatalogSync(nil, nil, network.NewSafeHTTPClient(nil), t.TempDir())
	if err := sync.WithTrustedMarketplaces([]protocol.Marketplace{configured}); err != nil {
		t.Fatal(err)
	}
	if _, err := sync.entries(t.Context(), protocol.Marketplace{ID: configured.ID, Type: "mcp", RepoURL: configured.RepoURL}, false); err == nil {
		t.Fatal("trusted plugin source must not enter MCP registry path")
	}
	if err := sync.WithTrustedMarketplaces([]protocol.Marketplace{{ID: configured.ID, Type: "mcp", RepoURL: configured.RepoURL, ComponentPolicy: ComponentPolicySkillsOnly}}); err == nil {
		t.Fatal("non-plugin trusted policy must be rejected")
	}
}

// Set POLARIS_TEST_KWP_ROOT to the detached 877a617 upstream checkout to run
// the source-accurate fixture used during policy verification.
func TestRealKnowledgeWorkPackagesProjectSkillsOnly(t *testing.T) {
	root := os.Getenv("POLARIS_TEST_KWP_ROOT")
	if root == "" {
		t.Skip("POLARIS_TEST_KWP_ROOT not set")
	}
	configPath := filepath.Join("..", "..", "..", "configs", "extensions", "marketplaces.yaml")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var configured []protocol.Marketplace
	if err := yaml.Unmarshal(configData, &configured); err != nil {
		t.Fatal(err)
	}
	var source protocol.Marketplace
	for _, row := range configured {
		if row.ID == KnowledgeWorkPluginsMarketplaceID {
			source = row
		}
	}
	if len(source.CatalogAliases) != 14 {
		t.Fatalf("expected 14 trusted legacy mappings, got %d", len(source.CatalogAliases))
	}
	market, err := pluginspec.GetMarketplace(root)
	if err != nil {
		t.Fatal(err)
	}
	fetcher := testFetcher(t, nil)
	seen := map[string]bool{}
	projectedSkills := 0
	for legacyID, targetID := range source.CatalogAliases {
		name := strings.TrimPrefix(targetID, source.ID+"/")
		var entry *pluginspec.MarketplaceEntry
		for i := range market.Plugins {
			if market.Plugins[i].Name == name {
				entry = &market.Plugins[i]
				break
			}
		}
		if entry == nil {
			t.Fatalf("trusted package %s missing from upstream marketplace", name)
		}
		if entry.Source.Type != pluginspec.SourceRelative {
			t.Fatalf("%s source changed unexpectedly: %s", name, entry.Source.Type)
		}
		dest := filepath.Join(t.TempDir(), "projected")
		fetched, err := fetcher.GetTrustedRelative(entry.Source, root, dest)
		if err != nil {
			t.Fatalf("%s (legacy %s): %v", name, legacyID, err)
		}
		before := preservedResourceDigests(t, dest)
		regEntry := protocol.RegistryEntry{Name: entry.Name, Version: entry.Version, Description: entry.Description}
		if err := projectSkillsOnly(dest, regEntry, fetched.RootLegalFiles); err != nil {
			t.Fatalf("project %s: %v", name, err)
		}
		for path, digest := range before {
			got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(path)))
			if err != nil {
				t.Fatalf("%s lost source resource %s: %v", name, path, err)
			}
			sum := sha256.Sum256(got)
			if hex.EncodeToString(sum[:]) != digest {
				t.Fatalf("%s changed source resource %s", name, path)
			}
		}
		parsed, err := pluginspec.Load(dest, pluginspec.LoadOptions{})
		if err != nil || len(parsed.Skills) == 0 {
			t.Fatalf("%s projected skills not loadable: skills=%d err=%v", name, len(parsed.Skills), err)
		}
		if len(parsed.MCPServers)+len(parsed.Hooks)+len(parsed.Agents)+len(parsed.Dependencies) != 0 {
			t.Fatalf("%s projected other components", name)
		}
		projectedSkills += len(parsed.Skills)
		seen[name] = true
	}
	if len(seen) != 14 || projectedSkills != 172 {
		t.Fatalf("source baseline changed: packages=%d skills=%d", len(seen), projectedSkills)
	}
}

func preservedResourceDigests(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, base := range []string{"skills", "shared"} {
		basePath := filepath.Join(root, base)
		if _, err := os.Stat(basePath); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(basePath, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				t.Fatalf("source resource symlink: %s", path)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		upper := strings.ToUpper(entry.Name())
		if entry.IsDir() || (!strings.HasPrefix(upper, "README") && !strings.HasPrefix(upper, "LICENSE") && !strings.HasPrefix(upper, "NOTICE") && entry.Name() != "CONNECTORS.md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		out[entry.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

func TestProjectSkillsOnlyRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: d\n---\nbody"})
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "skills/a/outside.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := projectSkillsOnly(root, protocol.RegistryEntry{Name: "sample"}, nil); err == nil {
		t.Fatal("expected skill symlink to be rejected")
	}
}

func TestTrustedCatalogMetadataExportWithoutDatabase(t *testing.T) {
	root := t.TempDir()
	mp := protocol.Marketplace{ID: KnowledgeWorkPluginsMarketplaceID, Type: "plugin", RepoURL: knowledgeWorkPluginsRepoURL, ComponentPolicy: ComponentPolicySkillsOnly, CatalogAliases: map[string]string{"polarisagi/polaris-official/polaris-knowledge-work-finance": KnowledgeWorkPluginsMarketplaceID + "/finance"}}
	syncer := NewCatalogSync(nil, nil, network.NewSafeHTTPClient(nil), root)
	if err := syncer.WithTrustedMarketplaces([]protocol.Marketplace{mp}); err != nil {
		t.Fatal(err)
	}
	marketRoot := syncer.MarketplaceDir(mp.ID)
	if err := os.MkdirAll(filepath.Join(marketRoot, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"fixture","owner":{"name":"Fixture"},"plugins":[{"name":"finance","description":"Finance","source":"./finance"}]}`
	if err := os.WriteFile(filepath.Join(marketRoot, ".claude-plugin", "marketplace.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := syncer.entries(t.Context(), mp, true)
	if err != nil || len(entries) != 1 || entries[0].ComponentPolicy != ComponentPolicySkillsOnly {
		t.Fatalf("offline metadata export failed: entries=%+v err=%v", entries, err)
	}
	if _, err := syncer.trustedMarketplace(t.Context(), mp.ID); err == nil {
		t.Fatal("installation without a repository must fail closed")
	}
}
