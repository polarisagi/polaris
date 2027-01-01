package marketplace

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

type upstreamReceipt struct {
	Entry    protocol.RegistryEntry `json:"upstream_entry"`
	Digest   string                 `json:"tree_digest"`
	Previous *upstreamReceipt       `json:"previous,omitempty"`
	Auto     bool                   `json:"auto_update,omitempty"`
}

func (c *CatalogInstaller) validateUpstream(ctx context.Context, entry protocol.RegistryEntry) (upstreamSource, error) {
	var item upstreamEntry
	mp, err := c.extRepo.GetMarketplace(ctx, officialID)
	if err != nil || !trustedOfficial(mp) || entry.MarketplaceID != officialID {
		return item.Source, apperr.New(apperr.CodeForbidden, "untrusted upstream catalog")
	}
	raw, _ := json.Marshal(map[string]any{"version": 2, "entries": map[string]any{entry.Name: entry.Upstream}})
	verified, _, err := parseUpstreams(raw)
	if err != nil || len(verified) != 1 || verified[0].ID != entry.ID || verified[0].SourcePin != entry.SourcePin || verified[0].Version != entry.Version || verified[0].Publisher != entry.Publisher || entry.TrustTier < 1 || entry.TrustTier > 2 || json.Unmarshal(entry.Upstream, &item) != nil || entry.Type != item.Kind {
		return item.Source, invalidSource("invalid stored source identity")
	}
	return item.Source, nil
}

func trustedOfficial(mp *protocol.Marketplace) bool {
	return mp != nil && mp.IsBuiltin == 1 && mp.Enabled == 1 && mp.RepoURL == officialURL && mp.Type == "plugin"
}
func upstreamRequest(req CatalogInstallRequest, e protocol.RegistryEntry) protocol.ExtensionInstallRequest {
	return protocol.ExtensionInstallRequest{Principal: req.Principal, ExtensionID: req.ExtensionID, CatalogID: e.ID, Name: e.Name, ExtType: "plugin", Publisher: e.Publisher, TrustTier: e.TrustTier, HasHooks: e.Type == "plugin", ComponentPolicy: "upstream", BypassAuth: req.BypassAuth}
}

func (c *CatalogInstaller) installUpstream(ctx context.Context, req CatalogInstallRequest, e protocol.RegistryEntry, upgrade bool) (string, error) {
	if c.mgr == nil || c.mgr.policyGate == nil || c.mgr.installFSM == nil {
		return "", apperr.New(apperr.CodeServiceUnavailable, "upstream installer unavailable")
	}
	if _, busy := c.pending.LoadOrStore(req.CatalogID, true); busy {
		return "", apperr.New(apperr.CodeConflict, "upstream installation in progress")
	}
	defer c.pending.Delete(req.CatalogID)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	id := InstanceID(e.Name, e.ID)
	if req.CatalogID != e.ID || req.ExtensionID != "" && req.ExtensionID != id || req.SourcePin != "" && req.SourcePin != e.SourcePin {
		return "", invalidSource("catalog changed, refresh before approval")
	}
	req.ExtensionID = id
	dest, err := InstallDir(c.extDir, e.ID)
	if err != nil {
		return "", err
	}
	prev, err := c.extRepo.GetInstance(ctx, id)
	if err != nil {
		return "", upstreamError(err)
	}
	if upgrade {
		return c.updateUpstream(ctx, req, e, dest, prev)
	}
	if err := c.checkFresh(ctx, prev, e.ID, id); err != nil {
		return "", err
	}
	return c.applyUpstream(ctx, req, e, dest, nil, upstreamReceipt{})
}
func (c *CatalogInstaller) checkFresh(ctx context.Context, prev *types.ExtInstanceRow, catalogID, id string) error {
	if prev != nil && prev.Status != "failed" && prev.Status != "error" {
		return apperr.New(apperr.CodeAlreadyExists, "already installed")
	}
	rows, err := c.extRepo.ListInstances(ctx)
	if err != nil {
		return upstreamError(err)
	}
	for _, row := range rows {
		if row.CatalogID == catalogID && row.ID != id {
			return invalidSource("已有同 ID 的旧安装，禁止继承授权")
		}
	}
	return nil
}
func readReceipt(prev *types.ExtInstanceRow, dest, id string) (upstreamReceipt, error) {
	var old upstreamReceipt
	if prev == nil || prev.CatalogID != id || prev.Status != "installed" || prev.InstallPath != dest || json.Unmarshal([]byte(prev.Config), &old) != nil || old.Entry.ID != id {
		return old, invalidSource("旧安装来源不同，需明确迁移，禁止继承授权")
	}
	digest, err := pluginspec.TreeDigest(dest)
	if err != nil || digest != old.Digest {
		return old, invalidSource("检测到本地修改，已保留安装")
	}
	return old, nil
}
func (c *CatalogInstaller) updateUpstream(ctx context.Context, req CatalogInstallRequest, e protocol.RegistryEntry, dest string, prev *types.ExtInstanceRow) (string, error) {
	old, err := readReceipt(prev, dest, e.ID)
	if err != nil {
		return "", err
	}
	id := req.ExtensionID
	if err := c.mgr.AuthorizeAction(ctx, req.Principal, "plugin:manage", id); err != nil {
		return "", err
	}
	if req.AutoUpdate != nil {
		if req.Rollback || old.Entry.Type != "skill" || req.SourcePin != old.Entry.SourcePin {
			return "", invalidSource("仅已核验且未变更的技能可订阅更新")
		}
		old.Auto = *req.AutoUpdate
		data, err := json.Marshal(old)
		if err != nil {
			return "", upstreamError(err)
		}
		prev.Config = string(data)
		return id, upstreamError(c.extRepo.UpsertInstance(ctx, *prev))
	}
	if req.Rollback {
		if old.Previous == nil {
			return "", invalidSource("no previous version")
		}
		e = old.Previous.Entry
	}
	if old.Entry.SourcePin == e.SourcePin {
		return id, nil
	}
	if !compatibleUpdate(old.Entry, e) {
		return "", invalidSource("来源、权限或同版本内容变化，需重新授权")
	}
	return c.applyUpstream(ctx, req, e, dest, prev, old)
}
func (c *CatalogInstaller) applyUpstream(ctx context.Context, req CatalogInstallRequest, e protocol.RegistryEntry, dest string, prev *types.ExtInstanceRow, old upstreamReceipt) (string, error) {
	id := req.ExtensionID
	src, err := c.validateUpstream(ctx, e)
	if err != nil {
		return "", err
	}
	install := upstreamRequest(req, e)
	if prev == nil {
		if _, err := os.Lstat(dest); !os.IsNotExist(err) {
			return "", invalidSource("existing installation directory protected")
		}
		if err := c.mgr.InstallExtension(ctx, install); err != nil {
			return "", err
		}
	}
	err = c.swapUpstream(ctx, install, dest, src, upstreamReceipt{Entry: e, Auto: old.Auto && !req.Rollback}, prev, old, req.Rollback)
	if err != nil {
		if prev == nil {
			c.fail(context.WithoutCancel(ctx), id, err)
		}
		return "", err
	}
	return id, nil
}

func automaticMode(mode types.PermissionMode) bool {
	return mode == types.ModeAutoReview || mode == types.ModeFullAccess
}
func compatibleUpdate(a, b protocol.RegistryEntry) bool {
	var x, y upstreamEntry
	if json.Unmarshal(a.Upstream, &x) != nil || json.Unmarshal(b.Upstream, &y) != nil || a.Type != b.Type || a.Publisher != b.Publisher || a.TrustTier != b.TrustTier || x.Availability != y.Availability || x.Source.Type != y.Source.Type || a.Version == b.Version {
		return false
	}
	switch x.Source.Type {
	case "git":
		return x.Source.URL == y.Source.URL && x.Source.Path == y.Source.Path
	case "archive":
		return strings.Split(x.Source.URL, "&version=")[0] == strings.Split(y.Source.URL, "&version=")[0]
	}
	return false
}

func (c *CatalogInstaller) swapUpstream(ctx context.Context, req protocol.ExtensionInstallRequest, dest string, src upstreamSource, next upstreamReceipt, prev *types.ExtInstanceRow, old upstreamReceipt, rollback bool) error {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return upstreamError(err)
	}
	work, err := os.MkdirTemp(parent, ".stage-")
	if err != nil {
		return upstreamError(err)
	}
	// 如果文件系统拒绝回滚，保留最后的可恢复副本。
	saved := filepath.Join(work, "outgoing")
	defer func() {
		if _, err := os.Lstat(saved); os.IsNotExist(err) {
			if cleanupErr := os.RemoveAll(work); cleanupErr != nil {
				slog.Warn("upstream staging cleanup failed", "err", cleanupErr)
			}
		}
	}()
	stage, backup := filepath.Join(work, "incoming"), filepath.Join(parent, ".previous-"+req.Name)
	if rollback {
		stage = backup
		digest, err := pluginspec.TreeDigest(stage)
		if err != nil || digest != old.Previous.Digest {
			return invalidSource("rollback files changed")
		}
	} else if err := c.fetcher.stageUpstream(ctx, src, stage); err != nil {
		return err
	}
	plug, err := upstreamPlugin(stage, next.Entry)
	if err != nil {
		return err
	}
	next.Digest = plug.UpstreamDigest
	if err := ctx.Err(); err != nil {
		return upstreamError(err)
	}

	return c.activateUpstream(ctx, req, swapPaths{dest, stage, saved, backup}, next, old, prev)
}

type swapPaths struct{ dest, stage, saved, backup string }

func (c *CatalogInstaller) activateUpstream(ctx context.Context, req protocol.ExtensionInstallRequest, paths swapPaths, next, old upstreamReceipt, prev *types.ExtInstanceRow) error {
	dest, stage, saved, backup := paths.dest, paths.stage, paths.saved, paths.backup
	if old.Digest != "" {
		digest, checkErr := pluginspec.TreeDigest(dest)
		if checkErr != nil || digest != old.Digest {
			return invalidSource("安装在下载期间被修改")
		}
		old.Previous = nil
		next.Previous = &old
		if err := os.Rename(dest, saved); err != nil {
			return upstreamError(err)
		}
	}
	if err := os.Rename(stage, dest); err != nil {
		if next.Previous != nil {
			return upstreamError(errors.Join(err, os.Rename(saved, dest)))
		}
		return upstreamError(err)
	}
	if err := c.bindUpstream(ctx, req, dest, next); err != nil {
		if next.Previous == nil {
			err = errors.Join(err, c.mgr.installFSM.UninstallRuntime(context.WithoutCancel(ctx), "plugin", req.ExtensionID, ""))
		}
		restore := os.Rename(dest, stage)
		if next.Previous != nil && restore == nil {
			restore = os.Rename(saved, dest)
			if restore == nil {
				cleanup := context.WithoutCancel(ctx)
				restore = errors.Join(c.bindUpstream(cleanup, req, dest, old), c.extRepo.UpsertInstance(cleanup, *prev))
			}
		}
		return upstreamError(errors.Join(err, restore))
	}
	if next.Previous != nil {
		if err := os.RemoveAll(backup); err != nil {
			return upstreamError(err)
		}
		if err := os.Rename(saved, backup); err != nil {
			return upstreamError(err)
		}
	}
	return nil
}

func (c *CatalogInstaller) bindUpstream(ctx context.Context, req protocol.ExtensionInstallRequest, dest string, r upstreamReceipt) error {
	plug, err := upstreamPlugin(dest, r.Entry)
	if err != nil || plug.UpstreamDigest != r.Digest {
		return invalidSource("staged contents changed")
	}
	req.Target = plug
	if err := c.mgr.CompleteInstall(ctx, req, dest); err != nil {
		return err
	}
	row, err := c.extRepo.GetInstance(ctx, req.ExtensionID)
	if err != nil || row == nil || row.Status != "installed" {
		return invalidSource("instance no longer available")
	}
	data, err := json.Marshal(r)
	if err != nil {
		return upstreamError(err)
	}
	row.Config, row.InstalledVersion = string(data), r.Entry.Version
	return upstreamError(c.extRepo.UpsertInstance(ctx, *row))
}

// 定时任务只处理明确订阅的技能。更新后默认停用，待重新审阅新版正文。
func (c *CatalogInstaller) UpdateSubscriptions(ctx context.Context) error {
	if c.mgr == nil || c.mgr.prefsRepo == nil {
		return apperr.New(apperr.CodeServiceUnavailable, "permission policy unavailable")
	}
	mode, err := c.mgr.prefsRepo.GetPermissionMode(ctx)
	if err != nil {
		return upstreamError(err)
	}
	if !automaticMode(mode) {
		return nil
	}
	rows, err := c.extRepo.ListInstances(ctx)
	if err != nil {
		return upstreamError(err)
	}
	var failures []error
	for _, row := range rows {
		var old upstreamReceipt
		if row.Status != "installed" || json.Unmarshal([]byte(row.Config), &old) != nil || !old.Auto || old.Entry.Type != "skill" || old.Entry.ID != row.CatalogID {
			continue
		}
		_, entry, err := c.catalogEntryDirect(ctx, row.CatalogID)
		if err != nil || !compatibleUpdate(old.Entry, entry) {
			continue
		}
		if err := c.Upgrade(ctx, CatalogInstallRequest{Principal: "system", CatalogID: row.CatalogID, ExtensionID: row.ID, SourcePin: entry.SourcePin}); err != nil {
			failures = append(failures, err)
		}
	}
	return upstreamError(errors.Join(failures...))
}
