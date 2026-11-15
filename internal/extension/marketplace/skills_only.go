package marketplace

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// 先收窄落盘内容，避免来源插件的其他执行面进入依赖与生命周期处理。
func projectSkillsOnly(root string, entry protocol.RegistryEntry, rootLegalFiles map[string][]byte) error {
	if err := pruneSkillsOnlyRoot(root); err != nil {
		return err
	}
	if err := preserveRootLegalFiles(root, rootLegalFiles); err != nil {
		return err
	}
	if err := validateSkillsDir(root); err != nil {
		return err
	}
	if err := validateResourceTree(filepath.Join(root, "shared")); err != nil {
		return err
	}
	return writeSkillsOnlyManifest(root, entry)
}

func pruneSkillsOnlyRoot(root string) error {
	items, err := os.ReadDir(root)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "skills-only: list source", err)
	}
	for _, item := range items {
		name := item.Name()
		if keepSkillsOnlyRoot(name) {
			if item.Type()&os.ModeSymlink != 0 {
				return apperr.New(apperr.CodeForbidden, "skills-only: symlink at plugin root")
			}
			isDir := name == "skills" || name == "shared"
			if item.IsDir() != isDir {
				return apperr.New(apperr.CodeInvalidInput, "skills-only: unexpected resource type for "+name)
			}
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
			return apperr.Wrap(apperr.CodeInternal, "skills-only: prune component", err)
		}
	}
	return nil
}

func preserveRootLegalFiles(root string, rootLegalFiles map[string][]byte) error {
	for name, data := range rootLegalFiles {
		upper := strings.ToUpper(name)
		if !strings.HasPrefix(upper, "LICENSE") && !strings.HasPrefix(upper, "NOTICE") {
			return apperr.New(apperr.CodeForbidden, "skills-only: unexpected repository root file")
		}
		target := filepath.Join(root, name)
		if existing, err := os.ReadFile(target); err == nil {
			if bytes.Equal(existing, data) {
				continue
			}
			target = filepath.Join(root, "REPOSITORY-"+name)
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return apperr.Wrap(apperr.CodeInternal, "skills-only: preserve repository legal file", err)
		}
	}
	return nil
}

func validateSkillsDir(root string) error {
	skillsDir := filepath.Join(root, "skills")
	if st, err := os.Stat(skillsDir); err != nil || !st.IsDir() {
		return apperr.New(apperr.CodeInvalidInput, "skills-only: plugin has no skills directory")
	}
	found := false
	if err := filepath.WalkDir(skillsDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return apperr.New(apperr.CodeForbidden, "skills-only: symlink in skill assets")
		}
		if !d.IsDir() && d.Name() == "SKILL.md" {
			spec, diagnostics := pluginspec.ParseSkillDir(filepath.Dir(path))
			if spec == nil {
				return apperr.New(apperr.CodeInvalidInput, "skills-only: invalid skill "+filepath.Dir(path)+": "+formatSkillDiagnostics(diagnostics))
			}
			found = true
		}
		return nil
	}); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "skills-only: inspect skills", err)
	}
	if !found {
		return apperr.New(apperr.CodeInvalidInput, "skills-only: plugin has no valid SKILL.md files")
	}
	return nil
}

func writeSkillsOnlyManifest(root string, entry protocol.RegistryEntry) error {
	manifest := map[string]any{
		"name":        entry.Name,
		"version":     firstNonEmpty(entry.Version, "1.0.0"),
		"description": entry.Description,
		"repository":  "https://github.com/anthropics/knowledge-work-plugins",
		"extensions":  map[string]any{"ai.polarisagi": map[string]any{"skills": "./skills/"}},
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "skills-only: encode install manifest", err)
	}
	if err := os.WriteFile(filepath.Join(root, "plugin.json"), append(data, '\n'), 0o644); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "skills-only: write install manifest", err)
	}
	return nil
}

func formatSkillDiagnostics(diagnostics []pluginspec.Diagnostic) string {
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == pluginspec.SeverityError {
			return diagnostic.String()
		}
	}
	return "no valid skill was parsed"
}

func validateResourceTree(root string) error {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil
	}
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return apperr.New(apperr.CodeForbidden, "skills-only: symlink in shared resources")
		}
		return nil
	}); err != nil {
		return apperr.Wrap(apperr.CodeForbidden, "skills-only: invalid shared resource tree", err)
	}
	return nil
}

func keepSkillsOnlyRoot(name string) bool {
	if name == "skills" || name == "shared" || name == "CONNECTORS.md" {
		return true
	}
	upper := strings.ToUpper(name)
	return strings.HasPrefix(upper, "README") || strings.HasPrefix(upper, "LICENSE") || strings.HasPrefix(upper, "NOTICE")
}
