package marketplace

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	semver "github.com/Masterminds/semver/v3"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// CatalogInstaller 从市场目录安装技能与插件（ADR-0103 决策七）。插件的依赖先于插件本身安装：
// 依赖在同一市场按名称解析；跨市场依赖受根市场 allowCrossMarketplaceDependenciesOn 约束；带版本
// 范围的依赖按 "<name>--v<version>" git 标签取满足范围的最高版本（Claude plugin dependencies）。
type CatalogInstaller struct {
	pending sync.Map
	mgr     *Manager
	extRepo protocol.ExtensionRepository
	fetcher *SourceFetcher
	sync    *CatalogSync
	extDir  string
}

func NewCatalogInstaller(mgr *Manager, extRepo protocol.ExtensionRepository, fetcher *SourceFetcher, sync *CatalogSync, extDir string) *CatalogInstaller {
	return &CatalogInstaller{mgr: mgr, extRepo: extRepo, fetcher: fetcher, sync: sync, extDir: extDir}
}

// CatalogInstallRequest 一次目录安装。ExtensionID 为空时生成。
type CatalogInstallRequest struct {
	AutoUpdate  *bool
	SourcePin   string
	Rollback    bool
	CatalogID   string
	ExtensionID string
	Principal   string
	BypassAuth  bool
}

// installCtx 一次安装（含依赖链）的共享上下文。
type installCtx struct {
	principal       string
	bypassAuth      bool
	rootAllow       map[string]bool // 根插件所在市场的跨市场白名单（Claude：只有根市场的白名单生效）
	rootMkt         string
	chain           []string
	componentPolicy string
	skillNamespace  string
}

// Install 同步执行安装（调用方自行放入后台）。返回扩展实例 ID。
func (c *CatalogInstaller) Install(ctx context.Context, req CatalogInstallRequest) (string, error) {
	row, payload, namespace, err := c.catalogEntry(ctx, req.CatalogID)
	if err != nil {
		return "", err
	}
	ic, err := c.installContext(ctx, req, row, payload, namespace)
	if err != nil {
		return "", err
	}
	if err := c.rejectDuplicateAliasInstall(ctx, row.ID, req.ExtensionID); err != nil {
		return "", err
	}
	if len(payload.Upstream) > 0 {
		return c.installUpstream(ctx, req, payload, false)
	}
	if req.SourcePin != "" {
		return "", invalidSource("catalog source changed")
	}
	return c.install(ctx, ic, row, payload, "", req.ExtensionID)
}

func (c *CatalogInstaller) catalogEntry(ctx context.Context, id string) (*types.ExtCatalogRow, protocol.RegistryEntry, string, error) {
	source, target, ok := c.sync.legacyCatalogTarget(id)
	if !ok {
		row, payload, err := c.catalogEntryDirect(ctx, id)
		return row, payload, "", err
	}
	return c.legacyCatalogEntry(ctx, source, target, id)
}

func (c *CatalogInstaller) legacyCatalogEntry(ctx context.Context, source protocol.Marketplace, target, id string) (*types.ExtCatalogRow, protocol.RegistryEntry, string, error) {
	if _, err := c.sync.trustedMarketplace(ctx, source.ID); err != nil {
		return nil, protocol.RegistryEntry{}, "", err
	}
	row, payload, err := c.catalogEntryDirect(ctx, target)
	if err != nil {
		if _, syncErr := c.sync.Sync(ctx, source, false); syncErr != nil {
			return nil, protocol.RegistryEntry{}, "", syncErr
		}
		row, payload, err = c.catalogEntryDirect(ctx, target)
	}
	if err != nil {
		return nil, protocol.RegistryEntry{}, "", err
	}
	row.ID = id
	return row, payload, skillNamespaceFromLegacyID(id), nil
}

func (c *CatalogInstaller) catalogEntryDirect(ctx context.Context, id string) (*types.ExtCatalogRow, protocol.RegistryEntry, error) {
	row, err := c.extRepo.GetCatalogEntry(ctx, id)
	if err != nil || row == nil {
		return nil, protocol.RegistryEntry{}, apperr.New(apperr.CodeNotFound, "catalog entry not found: "+id)
	}
	var payload protocol.RegistryEntry
	if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
		return nil, protocol.RegistryEntry{}, apperr.Wrap(apperr.CodeInvalidInput, "catalog entry "+id, err)
	}
	return row, payload, nil
}

// 升级入口按可信来源映射解析已退役的目录身份。
func (c *CatalogInstaller) ResolveVersion(ctx context.Context, id string) (string, error) {
	if source, target, ok := c.sync.legacyCatalogTarget(id); ok {
		if _, err := c.sync.trustedMarketplace(ctx, source.ID); err != nil {
			return "", err
		}
		rows, err := c.sync.Sync(ctx, source, false)
		if err != nil {
			return "", err
		}
		for _, row := range rows {
			if row.ID == target {
				return row.Version, nil
			}
		}
		return "", apperr.New(apperr.CodeNotFound, "CatalogInstaller: replacement package not found: "+target)
	}
	row, _, err := c.catalogEntryDirect(ctx, id)
	if err != nil {
		return "", err
	}
	return row.Version, nil
}

func (c *CatalogInstaller) installContext(ctx context.Context, req CatalogInstallRequest, row *types.ExtCatalogRow, payload protocol.RegistryEntry, namespace string) (*installCtx, error) {
	ic := &installCtx{principal: req.Principal, bypassAuth: req.BypassAuth, rootAllow: map[string]bool{}, rootMkt: payload.MarketplaceName, skillNamespace: namespace}
	for _, m := range payload.AllowCrossDeps {
		ic.rootAllow[m] = true
	}
	configured, ok := c.sync.trusted[row.MarketplaceID]
	if row.MarketplaceID == "anthropic/knowledge-work-plugins" && !ok {
		return nil, apperr.New(apperr.CodeForbidden, "CatalogInstaller: required built-in skills-only policy is unavailable")
	}
	if ok && trustedEntryPolicy(configured, canonicalCatalogID(configured, row.ID)) {
		if _, err := c.sync.trustedMarketplace(ctx, row.MarketplaceID); err != nil {
			return nil, err
		}
		ic.componentPolicy = ComponentPolicySkillsOnly
	}
	return ic, nil
}

func (c *CatalogInstaller) rejectDuplicateAliasInstall(ctx context.Context, catalogID, sameInstance string) error {
	for _, source := range c.sync.trusted {
		canonicalID := canonicalCatalogID(source, catalogID)
		if canonicalID == catalogID && !c.sync.isAliasFor(source, catalogID) {
			continue
		}
		instances, err := c.extRepo.ListInstances(ctx)
		if err != nil {
			return apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: list alias instances", err)
		}
		for _, inst := range instances {
			if inst.ID != sameInstance && canonicalCatalogID(source, inst.CatalogID) == canonicalID {
				return apperr.New(apperr.CodeAlreadyExists, "CatalogInstaller: equivalent knowledge-work package already installed: "+inst.ID)
			}
		}
	}
	return nil
}

func (c *CatalogInstaller) install(ctx context.Context, ic *installCtx, row *types.ExtCatalogRow, payload protocol.RegistryEntry,
	constraint, extID string,
) (string, error) {
	if len(payload.Upstream) > 0 {
		return "", invalidSource("upstream dependencies require separate approval")
	}
	identity := CatalogIdentity(row.ID)
	if extID == "" {
		extID = InstanceID(payload.Name, identity)
	}
	dir, err := InstallDir(c.extDir, identity)
	if err != nil {
		return "", err
	}
	config := "{}"
	if constraint != "" || len(ic.chain) > 0 {
		config = autoDependencyConfig // 作为依赖自动安装：无人依赖后可被 prune
	}
	req := protocol.ExtensionInstallRequest{Principal: ic.principal, ExtensionID: extID, CatalogID: row.ID, Name: payload.Name,
		ExtType: row.Type, TrustTier: row.TrustTier, Publisher: row.Publisher, Config: config, BypassAuth: ic.bypassAuth,
		MarketplaceEntry: payload.Entry}
	req.ComponentPolicy, req.SkillNamespace = ic.componentPolicy, ic.skillNamespace
	if err := c.mgr.InstallExtension(ctx, req); err != nil {
		return "", apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller", err)
	}
	// 路径按身份复用（ADR-0124 决策三）：上一代卸载失败或安装中断的残留不得混入本次安装。
	if err := os.RemoveAll(dir); err != nil {
		c.fail(ctx, extID, err)
		return "", apperr.Wrap(apperr.CodeInternal, "CatalogInstaller: clean "+dir, err)
	}
	version, err := c.materialize(ctx, ic, row, payload, constraint, dir)
	if err != nil {
		c.fail(ctx, extID, err)
		return "", err
	}
	if err := c.mgr.CompleteInstall(ctx, req, dir); err != nil {
		return "", apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: complete "+payload.Name, err)
	}
	if err := c.recordVersion(ctx, extID, version); err != nil {
		return "", err
	}
	return extID, nil
}

// materialize 把扩展文件取回到 dest；插件在取回后、落运行时之前先装依赖（依赖方启用判定需要依赖已就位）。
// 返回实际落盘的版本：依赖版本解析选中的标签优先，否则为目录条目版本（无版本时是市场仓库提交号）。
func (c *CatalogInstaller) materialize(ctx context.Context, ic *installCtx, row *types.ExtCatalogRow, payload protocol.RegistryEntry,
	constraint, dest string,
) (string, error) {
	version := firstNonEmpty(row.Version, payload.Version)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "CatalogInstaller: mkdir", err)
	}
	if row.Type == "skill" {
		return version, copyTree(payload.SourceDir, dest)
	}
	var entry pluginspec.MarketplaceEntry
	if err := json.Unmarshal(payload.Entry, &entry); err != nil {
		return "", apperr.Wrap(apperr.CodeInvalidInput, "CatalogInstaller: entry "+payload.Name, err)
	}
	src, ref, err := c.resolveVersion(ctx, row.MarketplaceID, entry, constraint)
	if err != nil {
		return "", err
	}
	var fetched Fetched
	if ic.componentPolicy == ComponentPolicySkillsOnly && src.Type == pluginspec.SourceRelative {
		fetched, err = c.fetcher.GetTrustedRelative(src, c.sync.MarketplaceDir(row.MarketplaceID), dest)
	} else {
		fetched, err = c.fetcher.Fetch(ctx, src, ref, dest)
	}
	if err != nil {
		return "", apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: fetch "+payload.Name, err)
	}
	if ic.componentPolicy == ComponentPolicySkillsOnly {
		if err := projectSkillsOnly(dest, payload, fetched.RootLegalFiles); err != nil {
			return "", err
		}
		return firstNonEmpty(fetched.Revision, fetched.Version, version), nil
	}
	return firstNonEmpty(fetched.Version, version, fetched.Revision), c.installDependencies(ctx, ic, dest, &entry, payload.MarketplaceName)
}

// Upgrade 按目录条目当前版本原地升级已安装实例：先取回到暂存目录（含新增依赖），成功后再替换
// 安装目录——取回失败时原安装保持不动。
func (c *CatalogInstaller) Upgrade(ctx context.Context, req CatalogInstallRequest) error {
	row, payload, namespace, err := c.catalogEntry(ctx, req.CatalogID)
	if err != nil {
		return err
	}
	ic, err := c.installContext(ctx, req, row, payload, namespace)
	if err != nil {
		return err
	}
	if err := c.rejectDuplicateAliasInstall(ctx, row.ID, req.ExtensionID); err != nil {
		return err
	}
	if len(payload.Upstream) > 0 {
		_, err := c.installUpstream(ctx, req, payload, true)
		return err
	}
	if req.Rollback || req.SourcePin != "" {
		return invalidSource("catalog source changed")
	}
	if row.MarketplaceID == officialID {
		inst, err := c.extRepo.GetInstance(ctx, req.ExtensionID)
		if err != nil {
			return upstreamError(err)
		}
		if inst != nil && strings.Contains(inst.Config, `"upstream_entry":`) {
			return invalidSource("upstream changed to local package")
		}
	}
	return c.upgradeTo(ctx, ic, row, payload, "", req.ExtensionID)
}

// upgradeTo 把已安装实例替换为满足 constraint 的版本（空 = 目录当前版本）。
func (c *CatalogInstaller) upgradeTo(ctx context.Context, ic *installCtx, row *types.ExtCatalogRow, payload protocol.RegistryEntry,
	constraint, extID string,
) error {
	dest, err := c.upgradeDest(ctx, extID, row.ID)
	if err != nil {
		return err
	}
	stage, old := dest+".upgrade", dest+".previous"
	for _, d := range []string{stage, old} {
		if err := os.RemoveAll(d); err != nil {
			return apperr.Wrap(apperr.CodeInternal, "CatalogInstaller: clean "+d, err)
		}
	}
	version, err := c.materialize(ctx, ic, row, payload, constraint, stage)
	if err != nil {
		os.RemoveAll(stage) //nolint:errcheck
		return err
	}
	if err := os.Rename(dest, old); err != nil && !os.IsNotExist(err) {
		return apperr.Wrap(apperr.CodeInternal, "CatalogInstaller: swap", err)
	}
	if err := os.Rename(stage, dest); err != nil {
		os.Rename(old, dest) //nolint:errcheck // 回滚到原安装
		return apperr.Wrap(apperr.CodeInternal, "CatalogInstaller: swap", err)
	}
	os.RemoveAll(old) //nolint:errcheck
	installReq := protocol.ExtensionInstallRequest{Principal: ic.principal, ExtensionID: extID, CatalogID: row.ID,
		Name: payload.Name, ExtType: row.Type, TrustTier: row.TrustTier, Publisher: row.Publisher, Config: "{}",
		MarketplaceEntry: payload.Entry, ComponentPolicy: ic.componentPolicy, SkillNamespace: ic.skillNamespace}
	if err := c.mgr.CompleteInstall(ctx, installReq, dest); err != nil {
		return apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: upgrade "+payload.Name, err)
	}
	return c.recordVersion(ctx, extID, version)
}

// recordVersion 回写实际落盘的版本。此前安装从不写 installed_version，插件页拿不到已装版本，
// 「升级」入口永远不出现；依赖重解析走 upgradeTo 时同样需要回写。
func (c *CatalogInstaller) recordVersion(ctx context.Context, extID, version string) error {
	if version == "" {
		return nil
	}
	if err := c.extRepo.UpdateInstanceInstalledVersion(ctx, extID, version); err != nil {
		return apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: record version "+extID, err)
	}
	return nil
}

// upgradeDest 以实例行的 install_path 为准：ADR-0124 之前的存量安装仍在旧的随机目录，原地升级不搬家。
func (c *CatalogInstaller) upgradeDest(ctx context.Context, extID, catalogID string) (string, error) {
	inst, err := c.extRepo.GetInstance(ctx, extID)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: upgrade "+extID, err)
	}
	if inst != nil && inst.InstallPath != "" {
		return inst.InstallPath, nil
	}
	return InstallDir(c.extDir, CatalogIdentity(catalogID))
}

func (c *CatalogInstaller) installDependencies(ctx context.Context, ic *installCtx, dir string, entry *pluginspec.MarketplaceEntry, mkt string) error {
	spec, err := pluginspec.Load(dir, pluginspec.LoadOptions{Entry: entry, FallbackName: entry.Name})
	if err != nil {
		return nil //nolint:nilerr // 清单错误由 CompleteInstall 统一报告并置实例失败
	}
	ic.chain = append(ic.chain, mkt+"/"+entry.Name)
	defer func() { ic.chain = ic.chain[:len(ic.chain)-1] }()
	for _, dep := range spec.Dependencies {
		if err := c.installDependency(ctx, ic, dep, mkt, entry.Name); err != nil {
			return err
		}
	}
	return nil
}

func (c *CatalogInstaller) installDependency(ctx context.Context, ic *installCtx, dep pluginspec.Dependency, mkt, requiredBy string) error {
	target := firstNonEmpty(dep.Marketplace, mkt)
	key := target + "/" + dep.Name
	for _, k := range ic.chain {
		if k == key {
			return apperr.New(apperr.CodeConflict, fmt.Sprintf("circular plugin dependency: %s -> %s", strings.Join(ic.chain, " -> "), key))
		}
	}
	installed, ok, err := c.installedPlugin(ctx, dep.Name)
	if err != nil {
		return err
	}
	if ok && installed.Enabled && satisfies(dep.Version, installed.Version) {
		return nil
	}
	if target != mkt && target != ic.rootMkt && !ic.rootAllow[target] {
		// 声明在 plugin.json 中：安装继续但不装该依赖，依赖方随后按加载期检查停用（Claude 规则）。
		slog.Warn("marketplace: cross-marketplace dependency not in allowlist", "dependency", key, "required_by", requiredBy)
		return nil
	}
	row, err := c.extRepo.FindCatalogPluginByMarketplace(ctx, target, dep.Name)
	if err != nil {
		return apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: resolve dependency "+key, err)
	}
	if row == nil {
		slog.Warn("marketplace: dependency not found in marketplace", "dependency", key, "required_by", requiredBy)
		return nil
	}
	_, payload, _, err := c.catalogEntry(ctx, row.ID)
	if err != nil {
		return err
	}
	if ok {
		// 已安装但版本不满足：取所有已安装依赖方的范围与本次范围的交集重新解析（Claude：解析到同时
		// 满足全部范围的最高版本）；无交集或无满足的标签即冲突，原安装保持不动。
		return c.reresolveDependency(ctx, ic, row, payload, installed, dep, key, requiredBy)
	}
	if _, err := c.install(ctx, ic, row, payload, dep.Version, ""); err != nil {
		return apperr.Wrap(apperr.CodeOf(err), fmt.Sprintf("Dependency %q (required by %s)", key, requiredBy), err)
	}
	return nil
}

func (c *CatalogInstaller) installedPlugin(ctx context.Context, name string) (types.PluginRow, bool, error) {
	rows, err := c.extRepo.ListPlugins(ctx)
	if err != nil {
		return types.PluginRow{}, false, apperr.Wrap(apperr.CodeOf(err), "CatalogInstaller: plugins", err)
	}
	for _, r := range rows {
		if r.Name == name {
			return r, true, nil
		}
	}
	return types.PluginRow{}, false, nil
}

func satisfies(constraint, version string) bool {
	if constraint == "" {
		return true
	}
	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return false
	}
	v, err := semver.NewVersion(version)
	return err == nil && c.Check(v)
}

func (c *CatalogInstaller) fail(ctx context.Context, extID string, cause error) {
	if err := c.mgr.UpdateInstance(ctx, extID, InstanceUpdate{Status: "failed", ErrorMsg: cause.Error()}); err != nil {
		slog.Warn("marketplace: record install failure failed", "ext", extID, "err", err)
	}
}
