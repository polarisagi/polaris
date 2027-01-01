package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// ExtSourceIdentity 是扩展「当前」的来源身份快照：采用草稿与详情展示都以它为准，
// 不信任浏览器传入的主体或来源声明，也不依赖可复用的实例 ID 或脱敏片段。
type ExtSourceIdentity struct {
	SourceKey   string // 市场 ID；无目录条目的自建实例为 "user"
	SourceFP    string // 来源指纹：换源（同 ID 指向不同仓库）即变
	InstanceKey string // 实例 ID + 安装代次（created_at）；卸载重装即变，未安装为空
	Revision    string // 有效版本/修订：安装版本、目录版本或仓库提交，升级即变
	Digest      string // 完整原文摘要；原文任何位置变化即变
	Found       bool
}

// ResolveSourceIdentity 解析 catalogID 当前的来源身份。src 为已定位的原文（可为 nil：仅元数据的参考说明）。
func (l *DocLocator) ResolveSourceIdentity(ctx context.Context, catalogID string, src *LocatedSource) (ExtSourceIdentity, error) {
	var id ExtSourceIdentity
	if l.repo == nil {
		return id, apperr.New(apperr.CodeServiceUnavailable, "source identity: repo unavailable")
	}
	catRow, err := l.repo.GetCatalogEntry(ctx, catalogID)
	if err != nil {
		return id, apperr.Wrap(apperr.CodeInternal, "source identity: get catalog entry", err)
	}
	var name, desc, catVer string
	if catRow != nil {
		id.Found, id.SourceKey = true, catRow.MarketplaceID
		name, desc, catVer = catRow.Name, catRow.Description, strings.TrimSpace(catRow.Version)
	}
	inst, err := l.findMatchingInstance(ctx, catalogID)
	if err != nil {
		return id, err
	}
	if inst != nil {
		id.Found = true
		id.InstanceKey = inst.ID + "@" + inst.CreatedAt
		if id.SourceKey == "" {
			id.SourceKey = "user"
		}
		if name == "" {
			name = inst.Name
		}
	}
	if !id.Found {
		return id, nil
	}
	fp, err := l.resolveSourceFP(ctx, id.SourceKey)
	if err != nil {
		return id, err
	}
	id.SourceFP = fp
	id.Revision = resolveSourceRevision(src, inst, catVer)
	if src != nil {
		id.Digest = src.SHA256
	} else {
		id.Digest = shortHash("ref", name, desc, id.Revision)
	}
	return id, nil
}

func (l *DocLocator) findMatchingInstance(ctx context.Context, catalogID string) (*types.ExtInstanceRow, error) {
	instances, err := l.repo.ListInstances(ctx)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "source identity: list instances", err)
	}
	for i := range instances {
		if instances[i].CatalogID == catalogID || instances[i].ID == catalogID {
			return &instances[i], nil
		}
	}
	return nil, nil
}

func (l *DocLocator) resolveSourceFP(ctx context.Context, sourceKey string) (string, error) {
	if sourceKey == "user" {
		return "user", nil
	}
	mp, err := l.repo.GetMarketplace(ctx, sourceKey)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "source identity: get marketplace", err)
	}
	if mp == nil {
		return "", nil
	}
	return MarketplaceFingerprint(mp), nil
}

func resolveSourceRevision(src *LocatedSource, inst *types.ExtInstanceRow, catVer string) string {
	srcRev := ""
	if src != nil && src.Info.Revision != "" && src.Info.Revision != "installed-package" {
		srcRev = strings.TrimSpace(src.Info.Revision)
	}
	if inst != nil {
		// 已安装实例以 installed_version 优先，避免常驻字符串 "installed-package" 掩盖版本升级。
		return firstNonEmptyStr(strings.TrimSpace(inst.InstalledVersion), srcRev, catVer, strings.TrimSpace(inst.UpdatedAt))
	}
	return firstNonEmptyStr(srcRev, catVer)
}

func shortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:32]
}

// resolveUserAdoptedZh 返回当前主体明确采用的私有中文说明；仅当来源、来源指纹、安装代次与完整原文摘要
// 均与采用时一致才展示，任何一项变化都视为过期并回退到原有文档解析链（行本身保留，不跨用户复用）。
func (l *DocLocator) resolveUserAdoptedZh(ctx context.Context, catalogID, requestedLocale, principalID string, src *LocatedSource) *DocumentationResponse {
	if l.repo == nil || requestedLocale != "zh-CN" {
		return nil
	}
	principalID = normalizePrincipal(principalID)
	row, err := l.repo.GetUserDoc(ctx, principalID, catalogID)
	if err != nil || row == nil || strings.TrimSpace(row.DocZh) == "" {
		return nil
	}
	cur, err := l.ResolveSourceIdentity(ctx, catalogID, src)
	if err != nil || !cur.Found || cur.SourceKey != row.SourceKey || cur.SourceFP != row.SourceFP ||
		cur.InstanceKey != row.InstanceKey || cur.Revision != row.SourceRevision || cur.Digest != row.SourceSHA256 {
		return nil
	}
	resLocale := "zh-CN"
	resp := &DocumentationResponse{
		CatalogID:       catalogID,
		RequestedLocale: requestedLocale,
		ResolvedLocale:  &resLocale,
		Status:          "ready",
		Markdown:        row.DocZh,
		Translation: &DocTranslationInfo{
			Origin:           "user_adopted",
			Review:           "user_confirmed",
			SourceSHA256:     row.SourceSHA256,
			GeneratorVersion: "user",
		},
	}
	if src != nil {
		info := src.Info
		resp.Source = &info
	}
	return resp
}
