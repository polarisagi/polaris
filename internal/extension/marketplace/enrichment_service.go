package marketplace

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

const (
	// EnrichmentGlobalPolicyKey 全局功能开关在 extension_enrichment_policies 中的 source_key。
	EnrichmentGlobalPolicyKey = "__global__"
	enrichmentInferTimeout    = 90 * time.Second

	// consentScopeSanitized 持久授权允许发送的数据范围；授权记录为 "<范围>@<来源指纹>"。
	consentScopeSanitized = "sanitized_public_metadata_and_readme_excerpt"
)

func joinConsentScope(scope, sourceFP string) string { return scope + "@" + sourceFP }

func splitConsentScope(raw string) (scope, sourceFP string) {
	scope, sourceFP, _ = strings.Cut(raw, "@")
	return scope, sourceFP
}

// MarketplaceFingerprint 由市场 ID、类型与规范化仓库地址派生：同 ID 换源即变，授权与采用结果随之失效。
func MarketplaceFingerprint(mp *protocol.Marketplace) string {
	return shortHash(mp.ID, mp.Type, strings.ToLower(strings.TrimSuffix(strings.TrimSpace(mp.RepoURL), "/")))
}

// sourceFingerprint 返回来源稳定指纹：自建来源固定为 "user"，未登记的市场返回空串（无法核验，授权不成立）。
func (s *CustomEnrichmentService) sourceFingerprint(ctx context.Context, sourceKey string) (string, error) {
	if sourceKey == "user" {
		return "user", nil
	}
	mp, err := s.repo.GetMarketplace(ctx, sourceKey)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "enrichment: get marketplace", err)
	}
	if mp == nil {
		return "", nil
	}
	return MarketplaceFingerprint(mp), nil
}

// EnrichmentPolicyDisclosure 返回给前端的透明披露信息（模型、发送字段、费用与关闭方式）。
type EnrichmentPolicyDisclosure struct {
	GlobalEnabled        bool     `json:"global_enabled"`
	SourceKey            string   `json:"source_key"`
	AutoDraftEnabled     bool     `json:"auto_draft_enabled"`
	AllowPrivateOutbound bool     `json:"allow_private_outbound"`
	ModelID              string   `json:"model_id"`
	ProviderAvailable    bool     `json:"provider_available"`
	WillSendFields       []string `json:"will_send_fields"`
	NeverSentFields      []string `json:"never_sent_fields"`
	CostNotice           string   `json:"cost_notice"`
	DisableHint          string   `json:"disable_hint"`
	ConsentAt            string   `json:"consent_at,omitempty"`
	ConsentModel         string   `json:"consent_model,omitempty"`
	// ConsentValid 持久授权是否对当前模型、当前来源与数据范围仍然成立；不成立时 ConsentIssue 给出原因码。
	ConsentValid bool   `json:"consent_valid"`
	ConsentIssue string `json:"consent_issue,omitempty"`
}

// EnrichmentPolicyUpdate 更新全局开关或指定来源的自动草稿与私有外发授权。
type EnrichmentPolicyUpdate struct {
	SourceKey            string `json:"source_key"`
	GlobalEnabled        *bool  `json:"global_enabled,omitempty"`
	AutoDraftEnabled     *bool  `json:"auto_draft_enabled,omitempty"`
	AllowPrivateOutbound *bool  `json:"allow_private_outbound,omitempty"`
}

// ManualClassificationRequest 用户手动保存（或主动清空）扩展分类与短摘要的请求。
type ManualClassificationRequest struct {
	CatalogID   string   `json:"catalog_id"`
	Topics      []string `json:"topics"`
	Departments []string `json:"departments"`
	Industries  []string `json:"industries"`
	Life        []string `json:"life"`
	Cleared     bool     `json:"cleared"`
	NameZh      string   `json:"name_zh,omitempty"`
	SummaryZh   string   `json:"summary_zh,omitempty"`
	SummaryEn   string   `json:"summary_en,omitempty"`
}

// EnrichmentDraftRequest 显式发起“建议分类 / 生成中文说明”预览任务的请求。
type EnrichmentDraftRequest struct {
	CatalogID       string `json:"catalog_id"`
	ConsentOutbound bool   `json:"consent_outbound,omitempty"` // 私有来源外发显式确认
	ForceRefresh    bool   `json:"force_refresh,omitempty"`
}

// AdoptDraftRequest 用户采用（或编辑后采用）草稿的请求。
type AdoptDraftRequest struct {
	Topics          []string `json:"topics,omitempty"`
	Departments     []string `json:"departments,omitempty"`
	Industries      []string `json:"industries,omitempty"`
	Life            []string `json:"life,omitempty"`
	NameZh          *string  `json:"name_zh,omitempty"`
	SummaryZh       *string  `json:"summary_zh,omitempty"`
	DocZh           *string  `json:"doc_zh,omitempty"`
	OverwriteManual bool     `json:"overwrite_manual,omitempty"`
}

// EnrichmentDraftView 对前端暴露的草稿视图（结构化数组而非原始 JSON 串）。
type EnrichmentDraftView struct {
	DraftID              string   `json:"draft_id"`
	CatalogID            string   `json:"catalog_id"`
	SourceKey            string   `json:"source_key"`
	SourceRevision       string   `json:"source_revision"`
	ContentHash          string   `json:"content_hash"`
	TaxonomyVersion      int      `json:"taxonomy_version"`
	PromptVersion        string   `json:"prompt_version"`
	Mode                 string   `json:"mode"`
	Status               string   `json:"status"`
	SourceKind           string   `json:"source_kind"`
	ModelID              string   `json:"model_id,omitempty"`
	SuggestedTopics      []string `json:"suggested_topics"`
	SuggestedDepartments []string `json:"suggested_departments"`
	SuggestedIndustries  []string `json:"suggested_industries"`
	SuggestedLife        []string `json:"suggested_life"`
	SuggestedPurposes    []string `json:"suggested_purposes"`
	SuggestedNameZh      string   `json:"suggested_name_zh,omitempty"`
	SuggestedSummaryZh   string   `json:"suggested_summary_zh,omitempty"`
	SuggestedDocZh       string   `json:"suggested_doc_zh,omitempty"`
	Rationale            string   `json:"rationale,omitempty"`
	Confidence           string   `json:"confidence,omitempty"`
	ErrorCode            string   `json:"error_code,omitempty"`
	UpdatedAt            string   `json:"updated_at,omitempty"`
}

// CustomEnrichmentService 自建/用户添加扩展的可选智能补全服务（默认关闭自动调用、独立可关闭）。
type CustomEnrichmentService struct {
	repo     protocol.ExtensionRepository
	locator  *DocLocator
	provider protocol.Provider

	enabled atomic.Bool // 进程级独立总开关，默认 true（自动调用仍默认关闭）

	beforeExecuteHook func(draftID string) // 仅测试使用，生产恒为 nil

	mu           sync.Mutex
	activeCancel map[string]context.CancelFunc // draftID -> cancel
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
}

func NewCustomEnrichmentService(repo protocol.ExtensionRepository, locator *DocLocator, provider protocol.Provider) *CustomEnrichmentService {
	s := &CustomEnrichmentService{
		repo:         repo,
		locator:      locator,
		provider:     provider,
		activeCancel: make(map[string]context.CancelFunc),
	}
	s.enabled.Store(true)
	return s
}

func (s *CustomEnrichmentService) SetProvider(p protocol.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.provider = p
}

func (s *CustomEnrichmentService) getProvider() protocol.Provider {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.provider
}

// SetEnabled 独立启用或关闭整个智能补全功能（不影响安装、筛选与手动分类）。
func (s *CustomEnrichmentService) SetEnabled(enabled bool) {
	s.enabled.Store(enabled)
}

// Start 启动服务并收敛上次进程遗留的 queued/running 任务：置为 failed(interrupted)，
// 由用户显式重试，启动时绝不自动重发（避免未经许可的外发与重复计费）。
func (s *CustomEnrichmentService) Start(parentCtx context.Context) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	s.ctx, s.cancel = context.WithCancel(parentCtx)
	s.mu.Unlock()
	if s.repo == nil {
		return
	}
	if n, err := s.repo.FailInterruptedEnrichmentDrafts(parentCtx); err != nil {
		slog.Warn("custom_enrichment: recover interrupted drafts failed", "err", err)
	} else if n > 0 {
		slog.Info("custom_enrichment: interrupted drafts marked failed", "count", n)
	}
}

func (s *CustomEnrichmentService) Stop() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	for id, fn := range s.activeCancel {
		fn()
		delete(s.activeCancel, id)
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *CustomEnrichmentService) baseContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

func normalizePrincipal(principalID string) string {
	p := strings.TrimSpace(principalID)
	if p == "" {
		return "anonymous"
	}
	return p
}

func (s *CustomEnrichmentService) isGlobalEnabled(ctx context.Context, principalID string) (bool, error) {
	if !s.enabled.Load() {
		return false, nil
	}
	if s.repo == nil {
		return true, nil
	}
	pol, err := s.repo.GetEnrichmentPolicy(ctx, normalizePrincipal(principalID), EnrichmentGlobalPolicyKey)
	if err != nil {
		return false, apperr.Wrap(apperr.CodeInternal, "enrichment: get global policy", err)
	}
	if pol != nil && pol.Enabled == 0 {
		return false, nil
	}
	return true, nil
}

// GetPolicy 返回指定来源的自动草稿策略与模型/内容/费用透明披露。
func (s *CustomEnrichmentService) GetPolicy(ctx context.Context, principalID, sourceKey string) (*EnrichmentPolicyDisclosure, error) {
	p := normalizePrincipal(principalID)
	globalOn, err := s.isGlobalEnabled(ctx, p)
	if err != nil {
		return nil, err
	}
	if sourceKey == "" {
		sourceKey = "user"
	}
	var autoDraft, allowPrivate bool
	consentAt, consentModel, consentIssue := "", "", ""
	consentValid := false
	prov := s.getProvider()
	modelID := ""
	if prov != nil {
		modelID = prov.ModelID()
	}
	if s.repo != nil && sourceKey != EnrichmentGlobalPolicyKey {
		pol, err := s.repo.GetEnrichmentPolicy(ctx, p, sourceKey)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeServiceUnavailable, errPolicyUnavailable, err)
		}
		if pol != nil {
			autoDraft = pol.AutoDraftEnabled == 1
			allowPrivate = pol.AllowPrivateOutbound == 1
			consentAt, consentModel = pol.ConsentAt, pol.ConsentModel
			if allowPrivate {
				fp, fpErr := s.sourceFingerprint(ctx, sourceKey)
				consentValid, consentIssue = evaluateConsent(pol, modelID, fp, fpErr)
			}
		}
	}
	return &EnrichmentPolicyDisclosure{
		GlobalEnabled:        globalOn,
		SourceKey:            sourceKey,
		AutoDraftEnabled:     autoDraft,
		AllowPrivateOutbound: allowPrivate,
		ModelID:              modelID,
		ProviderAvailable:    prov != nil,
		WillSendFields:       []string{"extension_name", "extension_type", "public_description", "public_tags", "sanitized_readme_excerpt"},
		NeverSentFields:      []string{"env_vars", "local_file_paths", "credentials_tokens", "mcp_command_args_headers", "source_code", "directory_listing"},
		CostNotice:           "仅在显式触发或开启自动草稿且内容指纹变化时按所选模型产生少量 token 消耗；关闭或无模型不影响安装与使用。",
		DisableHint:          "可随时在来源设置关闭自动生成草稿，或通过全局开关彻底关闭智能补全功能。",
		ConsentAt:            consentAt,
		ConsentModel:         consentModel,
		ConsentValid:         consentValid,
		ConsentIssue:         consentIssue,
	}, nil
}

// UpdatePolicy 更新全局或指定来源的策略（禁止对内置市场开启自动补全）。
func (s *CustomEnrichmentService) UpdatePolicy(ctx context.Context, principalID string, req EnrichmentPolicyUpdate) (*EnrichmentPolicyDisclosure, error) {
	if s.repo == nil {
		return nil, apperr.New(apperr.CodeServiceUnavailable, "enrichment repository unavailable")
	}
	p := normalizePrincipal(principalID)
	if err := s.saveGlobalPolicyFlag(ctx, p, req.GlobalEnabled); err != nil {
		return nil, err
	}

	sourceKey := strings.TrimSpace(req.SourceKey)
	if sourceKey == "" || sourceKey == EnrichmentGlobalPolicyKey {
		return s.GetPolicy(ctx, p, EnrichmentGlobalPolicyKey)
	}
	if err := s.rejectBuiltinPolicySource(ctx, sourceKey); err != nil {
		return nil, err
	}

	row, err := s.buildUpdatedSourcePolicy(ctx, p, sourceKey, req)
	if err != nil {
		return nil, err
	}
	if err := s.repo.UpsertEnrichmentPolicy(ctx, row); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "enrichment: upsert source policy", err)
	}
	return s.GetPolicy(ctx, p, sourceKey)
}

func (s *CustomEnrichmentService) saveGlobalPolicyFlag(ctx context.Context, principalID string, globalEnabled *bool) error {
	if globalEnabled == nil {
		return nil
	}
	en := 0
	if *globalEnabled {
		en = 1
	}
	if err := s.repo.UpsertEnrichmentPolicy(ctx, types.ExtEnrichmentPolicyRow{
		PrincipalID: principalID,
		SourceKey:   EnrichmentGlobalPolicyKey,
		Enabled:     en,
	}); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "enrichment: upsert global policy", err)
	}
	return nil
}

func (s *CustomEnrichmentService) rejectBuiltinPolicySource(ctx context.Context, sourceKey string) error {
	if sourceKey == officialID || strings.HasPrefix(sourceKey, "builtin/") {
		return apperr.New(apperr.CodeForbidden, "builtin_translation_managed")
	}
	if mp, err := s.repo.GetMarketplace(ctx, sourceKey); err == nil && mp != nil && mp.IsBuiltin == 1 {
		return apperr.New(apperr.CodeForbidden, "builtin_translation_managed")
	}
	return nil
}

func (s *CustomEnrichmentService) buildUpdatedSourcePolicy(ctx context.Context, principalID, sourceKey string, req EnrichmentPolicyUpdate) (types.ExtEnrichmentPolicyRow, error) {
	existing, err := s.repo.GetEnrichmentPolicy(ctx, principalID, sourceKey)
	if err != nil {
		return types.ExtEnrichmentPolicyRow{}, apperr.Wrap(apperr.CodeInternal, "enrichment: get source policy", err)
	}
	row := types.ExtEnrichmentPolicyRow{PrincipalID: principalID, SourceKey: sourceKey, Enabled: 1}
	if existing != nil {
		row = *existing
	}
	if req.AutoDraftEnabled != nil {
		row.AutoDraftEnabled = boolToInt(*req.AutoDraftEnabled)
	}
	if err := s.applyOutboundConsentUpdate(ctx, &row, sourceKey, req.AllowPrivateOutbound); err != nil {
		return types.ExtEnrichmentPolicyRow{}, err
	}
	return row, nil
}

func (s *CustomEnrichmentService) applyOutboundConsentUpdate(ctx context.Context, row *types.ExtEnrichmentPolicyRow, sourceKey string, allow *bool) error {
	if allow == nil {
		return nil
	}
	row.AllowPrivateOutbound = boolToInt(*allow)
	if row.AllowPrivateOutbound == 0 {
		row.ConsentModel, row.ConsentScope, row.ConsentAt = "", "", "" // 撤销：清空授权绑定
		return nil
	}
	// 持久授权绑定主体（行键）+ 稳定来源指纹 + 此刻实际模型 + 数据范围；仅在用户明确授权时写入。
	prov := s.getProvider()
	if prov == nil {
		return apperr.New(apperr.CodeServiceUnavailable, "provider_unavailable")
	}
	fp, err := s.sourceFingerprint(ctx, sourceKey)
	if err != nil {
		return err
	}
	if fp == "" {
		return apperr.New(apperr.CodeNotFound, "source not found: "+sourceKey)
	}
	row.ConsentModel = prov.ModelID()
	row.ConsentScope = joinConsentScope(consentScopeSanitized, fp)
	row.ConsentAt = time.Now().UTC().Format(time.RFC3339)
	return nil
}

// evaluateConsent 复用与发送前相同的判定口径，用于向前端披露授权是否仍然有效。
func evaluateConsent(pol *types.ExtEnrichmentPolicyRow, modelID, sourceFP string, fpErr error) (bool, string) {
	switch {
	case fpErr != nil:
		return false, errPolicyUnavailable
	case modelID == "":
		return false, "provider_unavailable"
	case pol.ConsentModel != modelID:
		return false, errConsentModelChanged
	}
	scope, fp := splitConsentScope(pol.ConsentScope)
	switch {
	case scope != consentScopeSanitized:
		return false, errConsentScopeMismatch
	case sourceFP == "" || fp != sourceFP:
		return false, errConsentSourceChanged
	}
	return true, ""
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

type resolvedCustomTarget struct {
	CatalogID   string
	SourceKey   string
	InstanceKey string
	SourceFP    string // 稳定来源指纹，持久授权与采用结果都绑定它
	Revision    string // 有效版本/修订，升级即变
	Digest      string // 完整原文摘要
	Input       SanitizedEnrichmentInput
}

// resolveCustomTarget 严格校验目标属于非内置且来源可核验的自定义/用户添加扩展，并构造脱敏输入。
func (s *CustomEnrichmentService) resolveCustomTarget(ctx context.Context, catalogID string) (*resolvedCustomTarget, error) {
	catalogID = strings.TrimSpace(catalogID)
	if catalogID == "" {
		return nil, apperr.New(apperr.CodeInvalidInput, "catalog_id is required")
	}
	if s.locator == nil || s.repo == nil {
		return nil, apperr.New(apperr.CodeServiceUnavailable, "enrichment locator unavailable")
	}
	isBuiltin, err := s.locator.IsBuiltin(ctx, catalogID)
	if err != nil {
		return nil, err
	}
	if isBuiltin {
		return nil, apperr.New(apperr.CodeForbidden, "builtin_translation_managed")
	}

	target := &resolvedCustomTarget{CatalogID: catalogID}
	raw := RawEnrichmentMetadata{CatalogID: catalogID}
	foundCat, err := s.populateFromCatalogEntry(ctx, catalogID, target, &raw)
	if err != nil {
		return nil, err
	}
	foundInst, err := s.populateFromInstance(ctx, catalogID, target, &raw)
	if err != nil {
		return nil, err
	}
	if !foundCat && !foundInst {
		return nil, apperr.New(apperr.CodeNotFound, "extension not found: "+catalogID)
	}

	src, err := s.locator.LocateSource(ctx, catalogID)
	if err != nil {
		return nil, err
	}
	if src != nil && src.Content != "" {
		raw.ReadmeMarkdown = src.Content
		raw.SourceKind = src.Info.Kind
	} else {
		raw.SourceKind = "reference"
	}

	id, err := s.locator.ResolveSourceIdentity(ctx, catalogID, src)
	if err != nil {
		return nil, err
	}
	if id.SourceKey != "" {
		target.SourceKey = id.SourceKey
	}
	target.InstanceKey, target.SourceFP, target.Revision, target.Digest = id.InstanceKey, id.SourceFP, id.Revision, id.Digest
	raw.SourceRevision = id.Revision

	target.Input = SanitizeEnrichmentInput(raw)
	// 内容哈希纳入完整原文摘要、来源指纹与有效修订：原文后半段变化、升级、换源都会使旧草稿与授权失效，
	// 而不再只比较发给模型的脱敏片段。
	target.Input.ContentHash = shortHash(target.Input.ContentHash, id.Digest, id.SourceFP, id.Revision)
	return target, nil
}

func (s *CustomEnrichmentService) populateFromCatalogEntry(ctx context.Context, catalogID string, target *resolvedCustomTarget, raw *RawEnrichmentMetadata) (bool, error) {
	catRow, err := s.repo.GetCatalogEntry(ctx, catalogID)
	if err != nil {
		return false, apperr.Wrap(apperr.CodeInternal, "enrichment: get catalog entry", err)
	}
	if catRow == nil {
		return false, nil
	}
	target.SourceKey = catRow.MarketplaceID
	raw.Name = catRow.Name
	raw.Type = catRow.Type
	raw.Description = catRow.Description
	raw.SourceRevision = catRow.Version
	var regEntry protocol.RegistryEntry
	if json.Unmarshal([]byte(catRow.Payload), &regEntry) == nil {
		raw.Tags = regEntry.Tags
	}
	if mp, mpErr := s.repo.GetMarketplace(ctx, catRow.MarketplaceID); mpErr == nil && mp != nil {
		if mp.IsBuiltin == 1 {
			return false, apperr.New(apperr.CodeForbidden, "builtin_translation_managed")
		}
	}
	return true, nil
}

func (s *CustomEnrichmentService) populateFromInstance(ctx context.Context, catalogID string, target *resolvedCustomTarget, raw *RawEnrichmentMetadata) (bool, error) {
	instances, err := s.repo.ListInstances(ctx)
	if err != nil {
		return false, apperr.Wrap(apperr.CodeInternal, "enrichment: list instances", err)
	}
	for _, inst := range instances {
		if inst.CatalogID != catalogID && inst.ID != catalogID {
			continue
		}
		if inst.Origin == "builtin" {
			return false, apperr.New(apperr.CodeForbidden, "builtin_translation_managed")
		}
		target.InstanceKey = inst.ID
		if target.SourceKey == "" {
			target.SourceKey = "user"
		}
		raw.Name = firstNonEmptyStr(raw.Name, inst.Name)
		raw.Type = firstNonEmptyStr(raw.Type, inst.ExtType)
		raw.SourceRevision = firstNonEmptyStr(raw.SourceRevision, inst.InstalledVersion, inst.UpdatedAt)
		return true, nil
	}
	return false, nil
}

// SuggestLocalRules 为自定义扩展运行零模型成本的本地确定性分类规则。
func (s *CustomEnrichmentService) SuggestLocalRules(ctx context.Context, catalogID string) (*LocalRuleSuggestion, error) {
	target, err := s.resolveCustomTarget(ctx, catalogID)
	if err != nil {
		return nil, err
	}
	tax, err := GetBuiltinTaxonomy()
	if err != nil {
		return nil, err
	}
	res := SuggestByLocalRules(tax, target.Input)
	return &res, nil
}

// SaveManualClassification 保存用户手动分类（含主动清空 cleared=true）或手动摘要，保留上一版快照以支持撤销。
// 绝不改写原包、不改授权和安装状态。
func (s *CustomEnrichmentService) SaveManualClassification(ctx context.Context, principalID string, req ManualClassificationRequest) (*types.ExtUserClassificationRow, error) {
	if s.repo == nil {
		return nil, apperr.New(apperr.CodeServiceUnavailable, "enrichment repository unavailable")
	}
	catalogID := strings.TrimSpace(req.CatalogID)
	if catalogID == "" {
		return nil, apperr.New(apperr.CodeInvalidInput, "catalog_id is required")
	}
	tax, err := GetBuiltinTaxonomy()
	if err != nil {
		return nil, err
	}
	p := normalizePrincipal(principalID)
	prev, err := s.repo.GetUserClassification(ctx, p, catalogID)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "enrichment: get user classification", err)
	}
	prevJSON := ""
	if prev != nil {
		cp := *prev
		cp.PreviousJSON = ""
		if b, mErr := json.Marshal(cp); mErr == nil {
			prevJSON = string(b)
		}
	}

	var topics, depts, inds, life []string
	cleared := 0
	if req.Cleared {
		cleared = 1
	} else {
		topics = tax.FilterFacet("topic", req.Topics)
		depts = tax.FilterFacet("department", req.Departments)
		inds = tax.FilterFacet("industry", req.Industries)
		life = tax.FilterFacet("life", req.Life)
	}

	sourceKey := "user"
	sourceFP := "user"
	if catRow, err := s.repo.GetCatalogEntry(ctx, catalogID); err == nil && catRow != nil && catRow.MarketplaceID != "" {
		sourceKey = catRow.MarketplaceID
		if fp, fpErr := s.sourceFingerprint(ctx, sourceKey); fpErr == nil {
			sourceFP = fp
		} else {
			sourceFP = ""
		}
	}

	row := types.ExtUserClassificationRow{
		PrincipalID:  p,
		SourceKey:    sourceKey,
		SourceFP:     sourceFP,
		CatalogID:    catalogID,
		Topics:       mustMarshalStringSlice(topics),
		Departments:  mustMarshalStringSlice(depts),
		Industries:   mustMarshalStringSlice(inds),
		Life:         mustMarshalStringSlice(life),
		Cleared:      cleared,
		NameZh:       cleanText(req.NameZh, overlayMaxNameRunes),
		SummaryZh:    cleanText(req.SummaryZh, overlayMaxSummaryRunes),
		SummaryEn:    cleanText(req.SummaryEn, overlayMaxSummaryRunes),
		Origin:       "manual",
		PreviousJSON: prevJSON,
	}
	if err := s.repo.UpsertUserClassification(ctx, row); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "enrichment: upsert user classification", err)
	}
	return &row, nil
}

// UndoClassification 撤销该条目最近一次手动或采用的分类/摘要修改；
// 撤销采用时同事务删除私有中文正文（并恢复采用前的正文快照），详情回退到原有文档解析链。
func (s *CustomEnrichmentService) UndoClassification(ctx context.Context, principalID, catalogID string) (*types.ExtUserClassificationRow, error) {
	if s.repo == nil {
		return nil, apperr.New(apperr.CodeServiceUnavailable, "enrichment repository unavailable")
	}
	p := normalizePrincipal(principalID)
	cur, err := s.repo.GetUserClassification(ctx, p, catalogID)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "enrichment: get classification for undo", err)
	}
	if cur == nil {
		return nil, apperr.New(apperr.CodeNotFound, "no classification override to undo")
	}
	var restore *types.ExtUserClassificationRow
	var restoreDoc *types.ExtUserDocRow
	if strings.TrimSpace(cur.PreviousJSON) != "" {
		var snap classificationSnapshot
		if json.Unmarshal([]byte(cur.PreviousJSON), &snap) == nil && snap.CatalogID != "" {
			prev := snap.ExtUserClassificationRow
			prev.PrincipalID, prev.CatalogID, prev.PreviousJSON = p, catalogID, ""
			restore = &prev
			restoreDoc = snap.Doc
		}
	}
	if err := s.repo.ApplyClassificationUndo(ctx, p, catalogID, restore, cur.Origin == "ai_adopted", restoreDoc); err != nil {
		return nil, apperr.Wrap(apperr.CodeOf(err), "enrichment: apply undo", err)
	}
	return restore, nil
}
