package marketplace

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/polarisagi/polaris/internal/downloader"
	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// CatalogSync 市场目录同步（ADR-0103 决策七），只经标准格式：
//   - plugin 市场：`.claude-plugin/marketplace.json` / `.agents/plugins/marketplace.json`（pluginspec 解析）；
//   - skill 市场：agentskills.io 仓库（SKILL.md 目录，pluginspec 解析）；
//   - mcp 市场：MCP Registry（server.json）。
//
// 删除了此前的启发式爬取与私有 catalog.json——两家与 MCP 生态都已有标准目录格式。
type CatalogSync struct {
	extRepo  protocol.ExtensionRepository
	registry *MCPMarketplaceClient
	http     network.SafeHTTPClient
	cacheDir string
	trusted  map[string]protocol.Marketplace
}

func NewCatalogSync(extRepo protocol.ExtensionRepository, registry *MCPMarketplaceClient, httpClient network.SafeHTTPClient, cacheDir string) *CatalogSync {
	return &CatalogSync{extRepo: extRepo, registry: registry, http: httpClient, cacheDir: cacheDir}
}

// MarketplaceDir 市场缓存目录（市场 ID 可含 "/"）。
func (s *CatalogSync) MarketplaceDir(mpID string) string {
	return filepath.Join(s.cacheDir, strings.ReplaceAll(mpID, "/", "_"))
}

// Sync 同步单个市场并整体替换其目录条目；返回写入的行（供调用方做检索索引）。
func (s *CatalogSync) Sync(ctx context.Context, mp protocol.Marketplace, localOnly bool) ([]types.ExtCatalogRow, error) {
	entries, err := s.entries(ctx, mp, localOnly)
	if err != nil {
		return nil, err
	}
	rows := make([]types.ExtCatalogRow, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		if e.MarketplaceID == "" {
			e.MarketplaceID = mp.ID
		}
		e.Publisher = firstNonEmpty(e.Publisher, mp.Publisher)
		e.TrustTier = mp.TrustTier
		if len(e.Upstream) > 0 {
			e.TrustTier = min(mp.TrustTier, int(types.TrustCommunity))
		}
		payload, err := json.Marshal(e)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "CatalogSync: marshal "+e.ID, err)
		}
		rows = append(rows, types.ExtCatalogRow{ID: e.ID, MarketplaceID: mp.ID, Type: e.Type, Name: e.Name,
			Description: e.Description, Publisher: e.Publisher, TrustTier: e.TrustTier, URL: e.URL, Version: e.Version,
			Payload: string(payload)})
	}
	if _, err := s.extRepo.ReplaceMarketplaceCatalog(ctx, mp.ID, rows); err != nil {
		return nil, apperr.Wrap(apperr.CodeOf(err), "CatalogSync: replace catalog "+mp.ID, err)
	}
	return rows, nil
}

func (s *CatalogSync) entries(ctx context.Context, mp protocol.Marketplace, localOnly bool) ([]protocol.RegistryEntry, error) {
	if err := s.validateTrustedIdentity(mp); err != nil {
		return nil, err
	}
	if mp.Type == "mcp" {
		return s.mcpEntries(ctx, mp, localOnly)
	}
	root, fromURL, err := s.materialize(ctx, mp, localOnly)
	if err != nil {
		return nil, err
	}
	var entries []protocol.RegistryEntry
	if mp.Type == "skill" {
		entries = skillEntries(mp, root)
	} else if entries, err = pluginEntries(mp, root, fromURL); err != nil && (mp.ID != officialID || !noLocalManifest(root)) {
		return nil, err
	}
	if mp.ID == officialID {
		entries, err = s.officialEntries(ctx, root, entries)
		if err != nil {
			return nil, err
		}

	}
	if err := s.applyTrustedPolicy(entries, mp); err != nil {
		return nil, err
	}
	// 条目无版本时以市场仓库提交作为版本（升级检测用）。
	if hash := downloader.GitHeadHash(root); hash != "" {
		for i := range entries {
			entries[i].Version = firstNonEmpty(entries[i].Version, hash)
		}
	}
	return entries, nil
}

func (s *CatalogSync) validateTrustedIdentity(mp protocol.Marketplace) error {
	if mp.ID == officialID && (mp.Type != "plugin" || mp.RepoURL != officialURL) {
		return apperr.New(apperr.CodeForbidden, "invalid official marketplace identity")
	}
	if mp.ID == BuiltinMCPRegistryID && (mp.Type != "mcp" || normalizeRegistryBaseURL(mp.RepoURL) != BuiltinMCPRegistryURL) {
		return apperr.New(apperr.CodeForbidden, "invalid builtin MCP Registry identity")
	}
	configured, ok := s.trusted[mp.ID]
	if !ok {
		if mp.ID == KnowledgeWorkPluginsMarketplaceID {
			return apperr.New(apperr.CodeForbidden, "CatalogSync: required trusted source policy is unavailable")
		}
		return nil
	}
	if mp.RepoURL != configured.RepoURL || mp.Type != configured.Type {
		return apperr.New(apperr.CodeForbidden, "CatalogSync: trusted marketplace identity mismatch for "+mp.ID)
	}
	return nil
}

func (s *CatalogSync) mcpEntries(ctx context.Context, mp protocol.Marketplace, localOnly bool) ([]protocol.RegistryEntry, error) {
	// 内置官方 MCP Registry 改为按需联网搜索，禁止任何同步路径拉取全量列表。
	if IsBuiltinMCPRegistry(mp) {
		return nil, ErrBuiltinRegistrySearchOnly
	}
	if localOnly || s.registry == nil {
		return nil, apperr.New(apperr.CodeUnimplemented, "CatalogSync: MCP registry unavailable")
	}
	entries, err := s.registry.ListRegistry(ctx, mp.RepoURL)
	for i := range entries {
		entries[i].ID = mp.ID + "/" + entries[i].Name
		entries[i].MarketplaceID = mp.ID
		entries[i].BrowseKinds = []string{"connector"}
	}
	return entries, err
}

// SearchPage 向内置官方 MCP Registry 发起按需单页搜索（只读，不落库）。
func (s *CatalogSync) SearchPage(ctx context.Context, query, cursor string, limit int) (RegistrySearchPage, error) {
	if s.registry == nil {
		return RegistrySearchPage{}, apperr.New(apperr.CodeServiceUnavailable, "CatalogSync: MCP registry client unavailable")
	}
	return s.registry.SearchPage(ctx, query, cursor, limit)
}

// ResolveServerVersion 向内置官方 MCP Registry 精确复核单个服务器版本（安装前复核）。
func (s *CatalogSync) ResolveServerVersion(ctx context.Context, serverName, version string) (protocol.RegistryEntry, error) {
	if s.registry == nil {
		return protocol.RegistryEntry{}, apperr.New(apperr.CodeServiceUnavailable, "CatalogSync: MCP registry client unavailable")
	}
	return s.registry.ResolveServerVersion(ctx, serverName, version)
}

func (s *CatalogSync) applyTrustedPolicy(entries []protocol.RegistryEntry, mp protocol.Marketplace) error {
	configured, ok := s.trusted[mp.ID]
	if !ok {
		if mp.ID == KnowledgeWorkPluginsMarketplaceID {
			return apperr.New(apperr.CodeForbidden, "CatalogSync: required built-in skills-only policy is unavailable")
		}
		return nil
	}
	if configured.RepoURL != mp.RepoURL {
		return apperr.New(apperr.CodeForbidden, "CatalogSync: trusted marketplace URL mismatch for "+mp.ID)
	}
	if configured.ComponentPolicy != "" && configured.ComponentPolicy != ComponentPolicySkillsOnly {
		return apperr.New(apperr.CodeForbidden, "CatalogSync: unsupported component policy for "+mp.ID)
	}
	if err := validateCatalogAliases(configured); err != nil {
		return err
	}
	for i := range entries {
		if trustedEntryPolicy(configured, entries[i].ID) {
			entries[i].ComponentPolicy = configured.ComponentPolicy
			if configured.ComponentPolicy == ComponentPolicySkillsOnly {
				entries[i].Workbench, entries[i].Experts = nil, nil
				entries[i].BrowseKinds = []string{"skill"}
			}
		}
		for oldID, targetID := range configured.CatalogAliases {
			if targetID == entries[i].ID {
				entries[i].LegacyCatalogIDs = append(entries[i].LegacyCatalogIDs, oldID)
			}
		}
	}
	return nil
}

func validateCatalogAliases(source protocol.Marketplace) error {
	seen := map[string]bool{}
	for oldID, targetID := range source.CatalogAliases {
		if !strings.HasPrefix(oldID, "polarisagi/polaris-official/polaris-knowledge-work-") ||
			!strings.HasPrefix(targetID, source.ID+"/") || seen[targetID] {
			return apperr.New(apperr.CodeInvalidInput, "CatalogSync: invalid legacy catalog mapping in "+source.ID)
		}
		legacy := strings.TrimPrefix(oldID, "polarisagi/polaris-official/polaris-knowledge-work-")
		target := strings.TrimPrefix(targetID, source.ID+"/")
		if legacy == "" || legacy != target {
			return apperr.New(apperr.CodeInvalidInput, "CatalogSync: legacy mapping does not match source package")
		}
		seen[targetID] = true
	}
	return nil
}

// materialize 取得市场根目录：git 仓库（clone / pull）、本地目录，或直链 marketplace.json。
func (s *CatalogSync) materialize(ctx context.Context, mp protocol.Marketplace, localOnly bool) (string, bool, error) {
	u := mp.RepoURL
	if filepath.IsAbs(u) {
		return u, false, nil
	}
	dir := s.MarketplaceDir(mp.ID)
	if strings.HasSuffix(strings.ToLower(u), ".json") {
		return dir, true, s.fetchMarketplaceJSON(ctx, u, dir, localOnly)
	}
	if localOnly {
		if _, err := os.Stat(dir); err != nil {
			return "", false, apperr.New(apperr.CodeNotFound, "CatalogSync: no local copy of "+mp.ID)
		}
		return dir, false, nil
	}
	validator := func(url string) error { return network.ValidateGitURL(ctx, url) }
	if repo, ref := splitRef(u); ref != "" {
		// 固定 ref 的市场每次按该 ref 重新浅拉取（分支会前进，标签可被移动）。
		if err := os.RemoveAll(dir); err != nil {
			return "", false, apperr.Wrap(apperr.CodeInternal, "CatalogSync: reset "+dir, err)
		}
		if err := downloader.GitFetchRevision(ctx, validator, repo, ref, "", dir); err != nil {
			return "", false, apperr.Wrap(apperr.CodeOf(err), "CatalogSync: fetch "+u, err)
		}
		return dir, false, nil
	}
	available, _ := downloader.GitCloneOrPull(ctx, nil, validator, u, dir)
	if !available {
		return "", false, apperr.New(apperr.CodeNetworkUnavailable, "CatalogSync: fetch "+u)
	}
	return dir, false, nil
}

func (s *CatalogSync) fetchMarketplaceJSON(ctx context.Context, u, dir string, localOnly bool) error {
	dest := filepath.Join(dir, ".claude-plugin", "marketplace.json")
	if localOnly {
		return nil
	}
	fetcher := NewSourceFetcher(s.http, s.cacheDir)
	tmp, _, err := fetcher.download(ctx, u, nil, "marketplace-*.json")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "CatalogSync: mkdir", err)
	}
	return os.Rename(tmp, dest) //nolint:wrapcheck
}

// safePackagePath 验证并返回包目录的绝对路径与清洗后的相对路径，确保不逃逸。
func safePackagePath(root, subPath string) (string, string, bool) {
	if subPath == "" {
		return "", "", false
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", "", false
	}
	pkgDir, rel, ok := absolutePackagePath(rootAbs, subPath)
	if !ok || !resolvedPathWithinRoot(rootAbs, pkgDir) {
		return "", "", false
	}
	return pkgDir, filepath.ToSlash(rel), true
}

func absolutePackagePath(root, subPath string) (string, string, bool) {
	pkgDir := subPath
	if !filepath.IsAbs(pkgDir) {
		cleanRel := filepath.Clean(pkgDir)
		if pathEscapesRoot(cleanRel) {
			return "", "", false
		}
		pkgDir = filepath.Join(root, cleanRel)
	}
	var err error
	pkgDir, err = filepath.Abs(pkgDir)
	if err != nil {
		return "", "", false
	}
	rel, err := filepath.Rel(root, pkgDir)
	if err != nil || filepath.IsAbs(rel) || pathEscapesRoot(rel) {
		return "", "", false
	}
	return pkgDir, rel, true
}

func pathEscapesRoot(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolvedPathWithinRoot(root, path string) bool {
	resolvedRoot, rootErr := filepath.EvalSymlinks(root)
	if rootErr == nil {
		root = resolvedRoot
	}
	resolvedPath, pathErr := filepath.EvalSymlinks(path)
	if pathErr == nil {
		path = resolvedPath
	}
	evalRel, err := filepath.Rel(root, path)
	return err == nil && !filepath.IsAbs(evalRel) && !pathEscapesRoot(evalRel)
}

func packageBrowseKinds(root string, e pluginspec.MarketplaceEntry, preview *protocol.RegistryEntry) []string {
	pkgDir, rel, ok := safePackagePath(root, e.Source.Path)
	if !ok {
		return []string{"plugin"}
	}
	dir, _, _ := strings.Cut(rel, "/")
	p, err := pluginspec.Load(pkgDir, pluginspec.LoadOptions{Entry: &e, FallbackName: e.Name})
	special := dir == "agents" || dir == "experts" || dir == "teams" || dir == "workbenches"
	if err != nil {
		if special {
			return nil
		}
		slog.Warn("marketplace: failed to classify package", "package", e.Name, "err", err)
		if dir == "mcp" {
			return []string{"connector"}
		}
		return []string{"plugin"}
	}
	preview.Workbench, preview.Experts = p.Workbench, p.Experts
	return manifestBrowseKinds(p, dir, special)
}

func manifestBrowseKinds(p *pluginspec.Plugin, dir string, special bool) []string {
	var kinds []string
	if p.Workbench != nil {
		kinds = append(kinds, "workbench")
	}
	if len(p.Experts) > 0 {
		kinds = append(kinds, "expert")
	}
	if special || p.Workbench != nil {
		return kinds
	}
	if dir == "mcp" || (len(p.MCPServers) > 0 && len(p.Skills) == 0 && len(p.Channels) == 0) {
		kinds = append(kinds, "connector")
	}
	if len(p.Skills) > 0 {
		kinds = append(kinds, "skill")
	}
	if dir == "plugins" || len(kinds) == 0 {
		kinds = append(kinds, "plugin")
	}
	return kinds
}

// pluginEntries 市场清单 → 目录条目。NOT_AVAILABLE（Codex）不列出；直链市场无法解析相对路径来源
// （只有 marketplace.json 本身，Claude 规则），此类条目跳过；保留名市场整体拒绝。
func pluginEntries(mp protocol.Marketplace, root string, fromURL bool) ([]protocol.RegistryEntry, error) {
	m, err := pluginspec.GetMarketplace(root)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeOf(err), "CatalogSync: "+mp.ID, err)
	}
	if pluginspec.ReservedMarketplaceName(m.Name, strings.HasPrefix(mp.RepoURL, "https://github.com/anthropics/")) {
		return nil, apperr.New(apperr.CodeForbidden, "CatalogSync: marketplace name "+m.Name+" is reserved")
	}
	for _, d := range m.Diagnostics {
		slog.Warn("marketplace: catalog diagnostic", "marketplace", mp.ID, "diag", d.String())
	}
	out := make([]protocol.RegistryEntry, 0, len(m.Plugins))
	for _, e := range m.Plugins {
		if (e.Policy != nil && e.Policy.Installation == "NOT_AVAILABLE") || (fromURL && e.Source.Type == pluginspec.SourceRelative) {
			continue
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "CatalogSync: marshal entry", err)
		}
		var preview protocol.RegistryEntry
		browseKinds := []string{"plugin"}
		if !fromURL && (e.Source.Type == pluginspec.SourceGitSubdir || e.Source.Type == pluginspec.SourceRelative) {
			browseKinds = packageBrowseKinds(root, e, &preview)
			if len(browseKinds) == 0 {
				continue
			}
		}
		out = append(out, protocol.RegistryEntry{
			ID:              mp.ID + "/" + e.Name,
			MarketplaceID:   mp.ID,
			Type:            "plugin",
			Name:            e.Name,
			DisplayName:     e.DisplayName,
			Description:     e.Description,
			Version:         e.Version,
			Tags:            append(e.Tags, e.Keywords...),
			Homepage:        e.Homepage,
			MarketplaceName: m.Name,
			Entry:           raw,
			AllowCrossDeps:  m.AllowCrossMarketplaceDeps,
			BrowseKinds:     browseKinds,
			Workbench:       preview.Workbench,
			Experts:         preview.Experts,
		})
	}
	return out, nil
}

// skillEntries agentskills 仓库：每个含 SKILL.md 的目录一个条目（Codex skill-installer 同一粒度）。
func skillEntries(mp protocol.Marketplace, root string) []protocol.RegistryEntry {
	var out []protocol.RegistryEntry
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // 单个不可读目录不影响其余技能
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "SKILL.md" {
			return nil
		}
		dir := filepath.Dir(path)
		sk, _ := pluginspec.ParseSkillDir(dir)
		if sk == nil {
			return nil
		}
		rel, _ := filepath.Rel(root, dir)
		out = append(out, protocol.RegistryEntry{
			ID:            mp.ID + "/" + filepath.ToSlash(rel),
			MarketplaceID: mp.ID,
			Type:          "skill",
			BrowseKinds:   []string{"skill"},
			Name:          sk.Name,
			Description:   sk.Description,
			SourceDir:     dir,
		})
		return nil
	})
	if walkErr != nil {
		slog.Warn("marketplace: skill scan failed", "marketplace", mp.ID, "err", walkErr)
	}
	return out
}

func (s *CatalogSync) officialEntries(ctx context.Context, root string, entries []protocol.RegistryEntry) ([]protocol.RegistryEntry, error) {
	combined, loadErr := s.mergeUpstreams(root, entries)
	if loadErr == nil {
		entries = combined
	} else {
		// 尚未发布 V2 时允许首次同步本地市场；已有 V2 快照时阻止整表替换。
		if !errors.Is(loadErr, os.ErrNotExist) || len(entries) == 0 {
			return nil, loadErr
		}
		prior, readErr := s.extRepo.SearchCatalog(ctx, "", -1)
		if readErr != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "read previous catalog", readErr)
		}
		for _, r := range prior {
			if r.MarketplaceID == officialID && strings.Contains(r.Payload, `"upstream":`) {
				return nil, loadErr
			}
		}
	}
	return entries, nil
}
