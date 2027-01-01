package pluginspec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOriginalPackages(t *testing.T) {
	root := os.Getenv("POLARIS_RAW_ROOT")
	if root == "" {
		t.Skip("optional original packages")
	}
	var report strings.Builder
	fmt.Fprintln(&report, "package\tagents\tskills\texperts\tstatus\tdiagnostics")
	for _, group := range []string{"experts", "teams"} {
		entries, err := os.ReadDir(filepath.Join(root, group))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range entries {
			if !d.IsDir() {
				continue
			}
			key := filepath.Join(group, d.Name())
			p, err := Load(filepath.Join(root, key), LoadOptions{})
			status := "parsed"
			if err != nil {
				status = "rejected"
				t.Log(key, err)
			}
			if p == nil {
				p = &Plugin{}
			}
			rules := make([]string, 0, len(p.Diagnostics))
			for _, diag := range p.Diagnostics {
				rules = append(rules, string(diag.Severity)+"/"+diag.Rule)
				if diag.Severity == SeverityError {
					t.Log(key, diag.Message)
				}
			}
			fmt.Fprintf(&report, "%s\t%d\t%d\t%d\t%s\t%s\n", key, len(p.Agents), len(p.Skills), len(p.Experts), status, strings.Join(rules, ","))
			switch key {
			case "experts/arxiv-watcher", "experts/chuangye-manor", "experts/llm-wiki":
				if len(p.Experts) != 1 || p.Experts[0].Type != "agent" {
					t.Error(key)
				}
			case "experts/a-share-analysis", "experts/software-company":
				if len(p.Experts) != 1 || p.Experts[0].Type != "team" || len(p.Experts[0].Members) < 3 {
					t.Error(key)
				}
			case "experts/engineering-tools-experts":
				if len(p.Experts) < 2 {
					t.Error(key)
				}
			case "teams/a-share-analysis", "teams/deep-research":
				if err != nil || len(p.Experts) != 0 {
					t.Error(key)
				}
			}
		}
	}
	if path := os.Getenv("POLARIS_SCAN_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativeLayouts(t *testing.T) {
	root := t.TempDir()
	put := func(rel, raw string) {
		file := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(".codebuddy-plugin/plugin.json", `{"name":"ordinary"}`)
	put("agents/AGENTS.md", "instructions")
	put("agents/helper.md", "---\nname: helper\ndescription: help\n---\nHelp")
	put("hooks/hooks.json", `{"hooks":{}}`)
	p, err := Load(root, LoadOptions{})
	if err != nil || len(p.Agents) != 1 || len(p.Experts) != 0 || len(p.Hooks) != 0 {
		t.Fatal(p, err)
	}
	put(".codebuddy-plugin/plugin.json", "{")
	if _, err := Load(root, LoadOptions{}); err == nil {
		t.Fatal("malformed native manifest accepted")
	}
	put("plugin.json", `{"name":"sample","version":"1.0.0","extensions":{"com.doubao":{"displayName":"我的工作台"}}}`)
	put(deskDir+"assets/home.png", "\x89PNG\r\n\x1a\n")
	put(deskDir+"preinstall-resources.json", `{"preinstallResources":[{"type":"skill","source":"store","id":"reference"}]}`)
	put(deskDir+"manifest.json", `{"schemaVersion":"1.0","additionalContext":"short","reconfig":{"home":{"mode":"overlay","welcome":{"title":"Welcome","icon":"assets/home.png"}},"recommendations":{"homeOnly":[{"id":"a","text":"Start","action":{"type":"select-resource","target":{"type":"skill","id":"reference"}},"items":[{"text":"Run","action":{"type":"prefill"}}]},{"id":"b","text":"Unknown","action":{"type":"select-resource","target":{"type":"skill","id":"unknown"}}}]}}}`)
	put("mcp.json", `{"mcpServers":{"blocked":{"type":"stdio","command":"untrusted"},"ok":{"type":"streamable-http","url":"https://example.org/mcp"}}}`)
	p, err = Load(root, LoadOptions{})
	if err != nil || p.Workbench.Name != "我的工作台" || !strings.HasPrefix(p.Workbench.Icon, "data:image/png;base64,") || p.Workbench.Greeting != "Welcome" || p.Workbench.Tasks[0].Questions[0].Prompt != "Run" || !p.Workbench.Tasks[1].Invalid || len(p.MCPServers) != 1 || p.DefaultEnabled {
		t.Fatal(p, err)
	}
	page := `{"schemaVersion":"1.0","reconfig":{"home":{"mode":"takeover","entrypoint":{"type":"global","target":{"type":"html","html":{"path":"web/index.html"}}}}}}`
	put(deskDir+"manifest.json", page)
	put(deskDir+"web/index.html", `<script src="init.js"></script>`)
	put(deskDir+"web/init.js", `parent.postMessage({jsonrpc:'2.0',id:1,method:'ui/initialize',params:{protocolVersion:'2026-01-26'}},'*')`)
	p, err = Load(root, LoadOptions{})
	if err != nil || !strings.Contains(p.Workbench.HomeHTML, "data:text/javascript;base64,") {
		t.Fatal(p, err)
	}
	put(deskDir+"manifest.json", strings.Replace(page, "web/index", "web/../index", 1))
	if _, err := Load(root, LoadOptions{}); err == nil {
		t.Fatal("unsafe home path accepted")
	}
}
