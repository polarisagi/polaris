package pluginspec

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/polarisagi/polaris/pkg/apperr"
)

// 运行与替换前重新比对安装树，避免覆盖用户编辑或启动被替换的 npm 入口。
func TreeDigest(root string) (string, error) {
	h := sha256.New()
	count := 0
	var size int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return upstreamFileError(err)
		}
		if d.IsDir() {
			return nil
		}
		count++
		info, err := d.Info()
		if err != nil {
			return upstreamFileError(err)
		}
		size += info.Size()
		if !info.Mode().IsRegular() || count > 10000 || size > 512<<20 {
			return apperr.New(apperr.CodeInvalidInput, "invalid upstream file or size")
		}
		rel, _ := filepath.Rel(root, path)
		fmt.Fprintf(h, "%q %d %d\n", filepath.ToSlash(rel), info.Mode(), info.Size())
		f, err := os.Open(path)
		if err != nil {
			return upstreamFileError(err)
		}
		defer f.Close()
		_, err = io.Copy(h, f)
		return upstreamFileError(err)
	})
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInvalidInput, "check installed tree", err)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// 技能集合只发现明确的入口，不把参考资料里的命令、钩子或 MCP 装入运行时。
func UpstreamSkills(root string) ([]*Skill, error) {
	var skills []*Skill
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return upstreamFileError(err)
		}
		if !strings.EqualFold(d.Name(), "SKILL.md") {
			return nil
		}
		if d.Name() != "SKILL.md" {
			return apperr.New(apperr.CodeInvalidInput, "unsupported skill.md casing")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return upstreamFileError(err)
		}
		fields, _, err := splitFrontmatter(data)
		if err != nil || len(fields) == 0 || fields["name"] == nil {
			return apperr.New(apperr.CodeInvalidInput, "missing skill YAML frontmatter or name")
		}
		skill, _ := ParseSkillDir(filepath.Dir(path))
		if skill == nil || seen[strings.ToLower(skill.Name)] {
			return apperr.New(apperr.CodeConflict, "invalid or duplicate child skill")
		}
		seen[strings.ToLower(skill.Name)] = true
		skills = append(skills, skill)
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, "skill collection", err)
	}
	if len(skills) == 0 {
		return nil, apperr.New(apperr.CodeInvalidInput, "no SKILL.md in pinned path")
	}
	return skills, nil
}

func upstreamFileError(err error) error {
	if err == nil {
		return nil
	}
	return apperr.Wrap(apperr.CodeInvalidInput, "read upstream file", err)
}
