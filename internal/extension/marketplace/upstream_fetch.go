package marketplace

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/polarisagi/polaris/internal/downloader"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// 复用 SafeDialer；第三方发行源不接收会话 cookie 或跨站重定向。
func (f SourceFetcher) restricted() *SourceFetcher {
	client := *f.http.Client
	client.Jar = nil
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 4 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Host != via[0].URL.Host {
			return invalidSource("unsafe registry redirect")
		}
		return nil
	}
	f.http.Client = &client
	return &f
}

func (f *SourceFetcher) fetchRelease(ctx context.Context, s upstreamSource, dest string) error {
	tmp, sum, err := f.download(ctx, s.URL, nil, "release-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if sum != s.SHA256 {
		return invalidSource("archive sha256 mismatch")
	}
	if err := checkZip(tmp); err != nil {
		return err
	}
	if err := downloader.ExtractZip(tmp, dest, nil); err != nil {
		return apperr.Wrap(apperr.CodeInvalidInput, "extract release", err)
	}
	u, _ := url.Parse(s.URL)
	if u.Host == "clawhub.ai" {
		return f.verifyClaw(ctx, u.Query(), dest)
	}
	return verifySkillHub(u.Query(), dest)
}

func safeMember(name string) bool {
	return name != "." && fs.ValidPath(name) && filepath.IsLocal(name) && !strings.ContainsAny(name, "\\:\x00") && !strings.Contains(strings.ToLower("/"+name+"/"), "/.git/")
}

func checkZip(path string) error {
	r, err := zip.OpenReader(path)
	if err != nil {
		return invalidSource("bad zip")
	}
	defer r.Close()
	if len(r.File) > 4096 {
		return invalidSource("too many files")
	}
	seen := map[string]bool{}
	var total uint64
	for _, file := range r.File {
		name := strings.TrimSuffix(file.Name, "/")
		key := strings.ToLower(name)
		if !safeMember(name) || seen[key] || (!file.Mode().IsRegular() && !file.Mode().IsDir()) {
			return invalidSource("unsafe or duplicate archive path")
		}
		seen[key] = true
		if file.UncompressedSize64 > 32<<20 || file.UncompressedSize64 > 200*(file.CompressedSize64+1) {
			return invalidSource("archive expansion limit")
		}
		total += file.UncompressedSize64
		if total > 128<<20 {
			return invalidSource("archive too large")
		}
	}
	return nil
}

func verifySkillHub(q url.Values, root string) error {
	data, err := os.ReadFile(filepath.Join(root, "_meta.json"))
	var meta struct{ Slug, Version, Owner string }
	if err != nil || !uniqueJSON(data) || json.Unmarshal(data, &meta) != nil || meta.Version != q.Get("version") {
		return invalidSource("SkillHub release metadata mismatch")
	}
	id := meta.Slug
	if !strings.HasPrefix(id, "@") {
		id = "@" + strings.TrimPrefix(meta.Owner, "@") + "/" + id
	}
	if id != q.Get("slug") {
		return invalidSource("SkillHub publisher or slug mismatch")
	}
	return nil
}

func (f *SourceFetcher) registryJSON(ctx context.Context, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return invalidSource("invalid registry URL")
	}
	resp, err := f.http.Do(req)
	if err != nil {
		return invalidSource("registry unavailable")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || resp.StatusCode != 200 || !uniqueJSON(b) || json.Unmarshal(b, out) != nil {
		return invalidSource("registry evidence unavailable")
	}
	return nil
}

func (f *SourceFetcher) verifyClaw(ctx context.Context, q url.Values, root string) error {
	slug, owner, version := q.Get("slug"), q.Get("owner"), q.Get("version")
	base := "https://clawhub.ai/api/v1/skills/" + slug
	scope := "?ownerHandle=" + owner
	var identity struct {
		Skill struct{ Slug string }
		Owner struct{ Handle string }
	}
	if err := f.registryJSON(ctx, base+scope, &identity); err != nil {
		return err
	}
	if identity.Skill.Slug != slug || identity.Owner.Handle != owner {
		return invalidSource("ClawHub owner or slug mismatch")
	}
	var record struct {
		Version struct {
			Version string
			Files   []struct{ Path, SHA256 string }
		}
	}
	if err := f.registryJSON(ctx, base+"/versions/"+version+scope, &record); err != nil {
		return err
	}
	if record.Version.Version != version || len(record.Version.Files) == 0 {
		return invalidSource("missing ClawHub version or files")
	}
	files := map[string]string{}
	for _, item := range record.Version.Files {
		if !safeMember(item.Path) || files[item.Path] != "" || len(item.SHA256) != 64 {
			return invalidSource("invalid registry file list")
		}
		files[item.Path] = item.SHA256
	}
	return checkClawFiles(root, slug, version, files)
}
func checkClawFiles(root, slug, version string, files map[string]string) error {
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		key := filepath.ToSlash(rel)
		data, err := os.ReadFile(path)
		if err != nil {
			return upstreamError(err)
		}
		if key == "_meta.json" && files[key] == "" {
			// 注册表可在归档中附加生成的元数据，作者上传的同名文件仍须逐字节校验。
			var meta struct{ Slug, Version string }
			if uniqueJSON(data) && json.Unmarshal(data, &meta) == nil && meta.Slug == slug && meta.Version == version {
				return nil
			}
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != files[key] {
			return invalidSource("unexpected or modified ClawHub file")
		}
		delete(files, key)
		return nil
	})
	if err != nil || len(files) > 0 {
		return invalidSource("ClawHub file manifest mismatch")
	}
	return nil
}

func checkGitTree(root, sub string) error {
	if !fs.ValidPath(sub) || !resolvedPathWithinRoot(root, filepath.Join(root, sub)) {
		return invalidSource("invalid Git directory")
	}
	path := root
	for _, part := range strings.Split(sub, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || strings.EqualFold(part, ".git") {
			return invalidSource("Git path is not a literal directory")
		}
	}
	if _, err := os.Lstat(filepath.Join(root, ".gitmodules")); !os.IsNotExist(err) {
		return invalidSource("submodules unsupported")
	}
	return validateResourceTree(path)
}
