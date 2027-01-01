package marketplace

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// SourceInstallRequest 用户直接给出来源（不经市场目录）的插件/技能安装。
// ExtensionID 由 InstanceID 和 ImportIdentity 派生，安装目录同样按该身份派生（ADR-0124）。
type SourceInstallRequest struct {
	ExtensionID   string
	Name          string
	ExtType       string // plugin / skill
	Principal     string
	TrustTier     int
	BypassAuth    bool
	Source        pluginspec.PluginSource
	PreviewDigest string
}

// ImportIdentity 本地包及归档按来源分开，避免同名工作台或专家团复用安装目录。
func ImportIdentity(name, kind string, src pluginspec.PluginSource) string {
	if kind != "plugin" || (src.Type != pluginspec.SourceRelative && src.Type != pluginspec.SourceArchive) {
		return SourceIdentity(name)
	}
	return SourceIdentity(fmt.Sprintf("%s-%x", name, sha256.Sum256([]byte(src.Type+"|"+src.Path+"|"+src.URL))))
}

// InstallFromSource 取回来源并安装。直接来源不属于任何市场：插件依赖只能匹配已安装插件，缺失时
// 按加载期检查停用（Claude：--plugin-dir 等非市场插件的依赖须先行安装）。
func (c *CatalogInstaller) InstallFromSource(ctx context.Context, req SourceInstallRequest) error {
	if req.ExtType != "plugin" && req.ExtType != "skill" {
		return apperr.New(apperr.CodeInvalidInput, "InstallFromSource: unsupported type "+req.ExtType)
	}
	dest, err := InstallDir(c.extDir, ImportIdentity(req.Name, req.ExtType, req.Source))
	if err != nil {
		return err
	}
	installReq := protocol.ExtensionInstallRequest{Principal: req.Principal, ExtensionID: req.ExtensionID, Name: req.Name,
		ExtType: req.ExtType, TrustTier: req.TrustTier, Publisher: "user", Config: "{}", BypassAuth: req.BypassAuth}
	if err := c.mgr.InstallExtension(ctx, installReq); err != nil {
		return apperr.Wrap(apperr.CodeOf(err), "InstallFromSource", err)
	}
	// 同 CatalogInstaller.install：按身份复用的路径先清残留（ADR-0124 决策三）。
	if err := os.RemoveAll(dest); err != nil {
		c.fail(ctx, req.ExtensionID, err)
		return apperr.Wrap(apperr.CodeInternal, "InstallFromSource: clean "+dest, err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		c.fail(ctx, req.ExtensionID, err)
		return apperr.Wrap(apperr.CodeInternal, "InstallFromSource: mkdir", err)
	}
	if _, err := c.fetcher.Fetch(ctx, req.Source, "", dest); err != nil {
		c.fail(ctx, req.ExtensionID, err)
		return apperr.Wrap(apperr.CodeOf(err), "InstallFromSource: fetch", err)
	}
	if req.PreviewDigest != "" {
		digest, err := pluginspec.TreeDigest(dest)
		if err != nil || digest != req.PreviewDigest {
			conflict := apperr.New(apperr.CodeConflict, "source changed after preview")
			c.fail(ctx, req.ExtensionID, conflict)
			return conflict
		}
	}
	if err := c.mgr.CompleteInstall(ctx, installReq, dest); err != nil {
		return apperr.Wrap(apperr.CodeOf(err), "InstallFromSource: complete "+req.Name, err)
	}
	return nil
}
