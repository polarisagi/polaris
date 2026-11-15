package lifecycle

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

func TestAgentDefinitionProvider_SourcesAndResolve(t *testing.T) {
	extRepo := newTestExtRepo(t)
	dataDir, project := t.TempDir(), t.TempDir()
	root := filepath.Join(t.TempDir(), "review")
	writeTestFile(t, filepath.Join(root, ".claude-plugin", "plugin.json"), `{"name":"review"}`)
	writeTestFile(t, filepath.Join(root, "agents", "security.md"),
		"---\ndescription: Security reviewer\ntools: Read, Grep\nskills: checklist\nhooks: {}\n---\nFind vulnerabilities.")
	inst := NewPluginInstaller(extRepo, &recordingConnector{}, &recordingSkillRegistry{}).WithPolicyGate(allowAllGate{})
	if _, err := inst.Install(context.Background(), InstallReq{InstID: "ext_r", LocalPath: root}); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(UserAgentsDir(dataDir), "explorer.toml"),
		"name = \"explorer\"\ndescription = \"user explorer\"\ndeveloper_instructions = \"Explore.\"\nsandbox_mode = \"read-only\"\n")
	writeTestFile(t, filepath.Join(project, ".polaris", "agents", "explorer.md"), "---\ndescription: project explorer\n---\nProject rules.")

	var loaded []string
	provider := NewAgentDefinitionProvider(extRepo, dataDir, func() []string { return []string{project} },
		func(_ context.Context, name string) (string, error) {
			loaded = append(loaded, name)
			if name == PluginSkillName("review", "checklist") {
				return "CHECKLIST", nil
			}
			return "", apperr.New(apperr.CodeNotFound, name)
		})
	defs, _, err := provider.ListAgentDefinitions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]AgentDefinition{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	if len(defs) != 2+len(builtinAgents())-1 || byName["explorer"].Source != "project" || byName["Explore"].Source != "builtin" ||
		byName["review:security"].Source != "plugin:pl_r" || len(byName["review:security"].NotApplied) != 1 {
		t.Fatalf("project must shadow user and builtin explorer; plugin agent namespaced: %+v", defs)
	}
	if spec, err := provider.ResolveAgentProfile(context.Background(), "Explore"); err != nil || !spec.ReadOnly || spec.InstructionTaint != types.TaintLow {
		t.Fatalf("builtin Explore: %+v %v", spec, err)
	}

	spec, err := provider.ResolveAgentProfile(context.Background(), "review:security")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(spec.Instructions, "Find vulnerabilities.") || !strings.Contains(spec.Instructions, "CHECKLIST") ||
		spec.InstructionTaint != types.TaintMedium || len(spec.Tools) != 2 || spec.AllowDelegation {
		t.Fatalf("plugin agent spec: %+v", spec)
	}
	if len(loaded) != 1 || loaded[0] != PluginSkillName("review", "checklist") {
		t.Fatalf("plugin agent skills resolve in plugin namespace first: %v", loaded)
	}
	if _, err := provider.ResolveAgentProfile(context.Background(), "nope"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Fatalf("unknown agent must be NotFound, got %v", err)
	}
}

func TestAgentDefinitionProvider_MissingPreloadSkillFails(t *testing.T) {
	dataDir := t.TempDir()
	writeTestFile(t, filepath.Join(UserAgentsDir(dataDir), "a.md"), "---\ndescription: d\nskills: [missing]\n---\nbody")
	provider := NewAgentDefinitionProvider(newTestExtRepo(t), dataDir, nil, func(_ context.Context, name string) (string, error) {
		return "", apperr.New(apperr.CodeNotFound, name)
	})
	spec, err := provider.ResolveAgentProfile(context.Background(), "a")
	if err == nil || spec != nil {
		t.Fatalf("missing preload skill must fail instead of running without it: %v", err)
	}
	if spec, err := NewAgentDefinitionProvider(newTestExtRepo(t), t.TempDir(), nil, nil).ResolveAgentProfile(context.Background(), "a"); err == nil || spec != nil {
		t.Fatal("agent from another data dir must not resolve")
	}
}

func TestAgentDefinitionProvider_ListExperts(t *testing.T) {
	extRepo := newTestExtRepo(t)
	root := t.TempDir()
	agentPath := filepath.Join(root, "agents", "researcher.md")
	writeTestFile(t, agentPath, "---\ndescription: Lead researcher\ntools: Read\n---\nResearch.")

	escapeDir := t.TempDir()
	escapeAgentPath := filepath.Join(escapeDir, "escaped.md")
	writeTestFile(t, escapeAgentPath, "---\ndescription: Escaped\n---\nEscaped.")

	validManifest := `{
		"name": "research-pkg",
		"agents": [
			{"name": "researcher", "file": "` + agentPath + `"}
		],
		"experts": [
			{
				"id": "expert-researcher",
				"type": "agent",
				"entryAgent": "researcher",
				"displayName": {"zh": "研究员", "en": "Researcher"},
				"description": {"zh": "研究描述", "en": "Research desc"}
			}
		]
	}`

	escapedManifest := `{
		"name": "escape-pkg",
		"agents": [
			{"name": "escaped", "file": "` + escapeAgentPath + `"}
		],
		"experts": [
			{
				"id": "expert-escaped",
				"type": "agent",
				"entryAgent": "escaped",
				"displayName": {"zh": "逃逸", "en": "Escape"},
				"description": {"zh": "逃逸描述", "en": "Escape desc"}
			}
		]
	}`

	missingAgentManifest := `{
		"name": "missing-pkg",
		"agents": [],
		"experts": [
			{
				"id": "expert-missing",
				"type": "agent",
				"entryAgent": "missing-agent",
				"displayName": {"zh": "缺失", "en": "Missing"},
				"description": {"zh": "缺失描述", "en": "Missing desc"}
			}
		]
	}`

	ctx := context.Background()

	// 1. 正常启用插件
	if err := extRepo.UpsertPlugin(ctx, types.PluginRow{
		ID:          "pl_research",
		Name:        "research-pkg",
		InstallPath: root,
		Enabled:     true,
		Manifest:    validManifest,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 停用插件（Enabled = false，必须被忽略）
	if err := extRepo.UpsertPlugin(ctx, types.PluginRow{
		ID:          "pl_disabled",
		Name:        "disabled-pkg",
		InstallPath: root,
		Enabled:     false,
		Manifest:    validManifest,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. 损坏 Manifest 插件（必须记录诊断并跳过，不能 panic 或让整体失败）
	if err := extRepo.UpsertPlugin(ctx, types.PluginRow{
		ID:          "pl_corrupt",
		Name:        "corrupt-pkg",
		InstallPath: root,
		Enabled:     true,
		Manifest:    `{invalid json`,
	}); err != nil {
		t.Fatal(err)
	}

	// 4. 越界文件逃逸插件（必须记录诊断并拒绝入口）
	if err := extRepo.UpsertPlugin(ctx, types.PluginRow{
		ID:          "pl_escape",
		Name:        "escape-pkg",
		InstallPath: root,
		Enabled:     true,
		Manifest:    escapedManifest,
	}); err != nil {
		t.Fatal(err)
	}

	// 5. 缺失 EntryAgent 声明插件（必须记录诊断并拒绝入口）
	if err := extRepo.UpsertPlugin(ctx, types.PluginRow{
		ID:          "pl_missing",
		Name:        "missing-pkg",
		InstallPath: root,
		Enabled:     true,
		Manifest:    missingAgentManifest,
	}); err != nil {
		t.Fatal(err)
	}

	provider := NewAgentDefinitionProvider(extRepo, t.TempDir(), nil, nil)
	experts, diags, err := provider.ListExperts(ctx)
	if err != nil {
		t.Fatalf("ListExperts failed: %v", err)
	}

	// 仅 pl_research 的 expert-researcher 应该成功解析为可运行专家
	if len(experts) != 1 {
		t.Fatalf("expected 1 valid expert, got %d: %+v", len(experts), experts)
	}
	if experts[0].ID != "expert-researcher" || experts[0].PluginID != "pl_research" {
		t.Fatalf("unexpected expert: %+v", experts[0])
	}

	// 验证诊断信息：corrupt manifest, escape, missing agent 均产生了诊断
	if len(diags) < 3 {
		t.Fatalf("expected at least 3 diagnostics for corrupt, escape, missing, got %d: %+v", len(diags), diags)
	}

	// 验证 ResolveNamedExpert
	profile, ed, err := provider.ResolveNamedExpert(ctx, "research-pkg:researcher")
	if err != nil || profile == nil || ed == nil {
		t.Fatalf("ResolveNamedExpert failed: %v", err)
	}
	if profile.Name != "research-pkg:researcher" {
		t.Fatalf("resolved unexpected profile: %+v", profile)
	}

	// 未知专家应返回 NotFound
	if _, _, err := provider.ResolveNamedExpert(ctx, "nonexistent:agent"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Fatalf("expected NotFound for unknown expert, got %v", err)
	}
}
