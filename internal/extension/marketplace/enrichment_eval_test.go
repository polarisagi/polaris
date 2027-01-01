package marketplace

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/protocol/schema"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/internal/store/repo"
	"github.com/polarisagi/polaris/pkg/types"
)

// testEnrichmentRepo 把扩展/市场/实例读取交给内存桩，把分类、策略与草稿全部交给真实临时 SQLite
// （并发认领、条件更新与事务行为必须由真实数据库验证，而不是由桩模拟）。
type testEnrichmentRepo struct {
	*testDocRepo
	real     *repo.SQLiteExtensionRepository
	db       *sql.DB
	catalogs map[string]types.ExtCatalogRow
}

func newTestEnrichmentRepo(t testing.TB) *testEnrichmentRepo {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "enrich.db")+"?_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ddl, err := schema.FS.ReadFile("019_extension_catalog.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	return &testEnrichmentRepo{
		testDocRepo: newTestDocRepo(),
		real:        repo.NewSQLiteExtensionRepository(db),
		db:          db,
		catalogs:    map[string]types.ExtCatalogRow{},
	}
}

func (r *testEnrichmentRepo) GetCatalogEntry(_ context.Context, id string) (*types.ExtCatalogRow, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if c, ok := r.catalogs[id]; ok {
		return &c, nil
	}
	return nil, nil
}

func (r *testEnrichmentRepo) UpsertUserClassification(ctx context.Context, row types.ExtUserClassificationRow) error {
	return r.real.UpsertUserClassification(ctx, row)
}

func (r *testEnrichmentRepo) GetUserClassification(ctx context.Context, p, c string) (*types.ExtUserClassificationRow, error) {
	return r.real.GetUserClassification(ctx, p, c)
}

func (r *testEnrichmentRepo) ListUserClassifications(ctx context.Context, p string) (map[string]types.ExtUserClassificationRow, error) {
	return r.real.ListUserClassifications(ctx, p)
}

func (r *testEnrichmentRepo) DeleteUserClassification(ctx context.Context, p, c string) error {
	return r.real.DeleteUserClassification(ctx, p, c)
}

func (r *testEnrichmentRepo) UpsertEnrichmentPolicy(ctx context.Context, row types.ExtEnrichmentPolicyRow) error {
	return r.real.UpsertEnrichmentPolicy(ctx, row)
}

func (r *testEnrichmentRepo) GetEnrichmentPolicy(ctx context.Context, p, s string) (*types.ExtEnrichmentPolicyRow, error) {
	return r.real.GetEnrichmentPolicy(ctx, p, s)
}

func (r *testEnrichmentRepo) ClaimEnrichmentDraft(ctx context.Context, row types.ExtEnrichmentDraftRow, force bool) (*types.ExtEnrichmentDraftRow, bool, error) {
	return r.real.ClaimEnrichmentDraft(ctx, row, force)
}

func (r *testEnrichmentRepo) GetEnrichmentDraft(ctx context.Context, id string) (*types.ExtEnrichmentDraftRow, error) {
	return r.real.GetEnrichmentDraft(ctx, id)
}

func (r *testEnrichmentRepo) ListEnrichmentDraftsByCatalog(ctx context.Context, p, c string, limit int) ([]types.ExtEnrichmentDraftRow, error) {
	return r.real.ListEnrichmentDraftsByCatalog(ctx, p, c, limit)
}

func (r *testEnrichmentRepo) TransitionEnrichmentDraft(ctx context.Context, row types.ExtEnrichmentDraftRow, from ...string) (bool, error) {
	return r.real.TransitionEnrichmentDraft(ctx, row, from...)
}

func (r *testEnrichmentRepo) ExpireStaleEnrichmentDrafts(ctx context.Context, p, c, keep string) ([]string, error) {
	return r.real.ExpireStaleEnrichmentDrafts(ctx, p, c, keep)
}

func (r *testEnrichmentRepo) FailInterruptedEnrichmentDrafts(ctx context.Context) (int, error) {
	return r.real.FailInterruptedEnrichmentDrafts(ctx)
}

func (r *testEnrichmentRepo) AdoptEnrichmentDraft(ctx context.Context, id string, cls types.ExtUserClassificationRow, doc *types.ExtUserDocRow) error {
	return r.real.AdoptEnrichmentDraft(ctx, id, cls, doc)
}

func (r *testEnrichmentRepo) ApplyClassificationUndo(ctx context.Context, p, c string, restore *types.ExtUserClassificationRow, touchDoc bool, restoreDoc *types.ExtUserDocRow) error {
	return r.real.ApplyClassificationUndo(ctx, p, c, restore, touchDoc, restoreDoc)
}

func (r *testEnrichmentRepo) GetUserDoc(ctx context.Context, p, c string) (*types.ExtUserDocRow, error) {
	return r.real.GetUserDoc(ctx, p, c)
}

type recordingFakeProvider struct {
	mu           sync.Mutex
	calls        atomic.Int32
	capturedMsgs [][]types.Message
	respondFn    func(ctx context.Context, msgs []types.Message) (*types.ProviderResponse, error)
}

func (f *recordingFakeProvider) ID() string      { return "fake-enrich" }
func (f *recordingFakeProvider) ModelID() string { return "fake-enrich-model-v1" }
func (f *recordingFakeProvider) Capabilities() types.ProviderCapabilities {
	return types.ProviderCapabilities{}
}
func (f *recordingFakeProvider) Tokenizer() protocol.TokenizerAdapter { return nil }
func (f *recordingFakeProvider) StreamInfer(_ context.Context, _ []types.Message, _ ...types.InferOption) (<-chan types.StreamEvent, error) {
	ch := make(chan types.StreamEvent)
	close(ch)
	return ch, nil
}
func (f *recordingFakeProvider) Infer(ctx context.Context, msgs []types.Message, _ ...types.InferOption) (*types.ProviderResponse, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.capturedMsgs = append(f.capturedMsgs, msgs)
	f.mu.Unlock()
	if f.respondFn != nil {
		return f.respondFn(ctx, msgs)
	}
	return &types.ProviderResponse{
		Content: `{"name_zh":"测试工具","summary_zh":"用于查询数据库表结构。","topic":["databases","hallucinated-id"],"department":["data"],"industry":[],"life":[],"rationale":"元数据提及 SQL 数据库","confidence":"high","doc_zh":"# 测试工具\n\n支持只读 SQL 查询。"}`,
	}, nil
}

func waitForDraftTerminal(t *testing.T, svc *CustomEnrichmentService, principalID, draftID string) *EnrichmentDraftView {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		v, err := svc.GetDraft(context.Background(), principalID, draftID)
		if err == nil && v != nil && v.Status != "queued" && v.Status != "running" {
			return v
		}
		time.Sleep(15 * time.Millisecond)
	}
	v, _ := svc.GetDraft(context.Background(), principalID, draftID)
	t.Fatalf("draft %s did not reach terminal state in time; last=%+v", draftID, v)
	return nil
}

func TestEnrichmentSanitize_StripsSecretsPathsEnvAndMCPConfig(t *testing.T) {
	raw := RawEnrichmentMetadata{
		CatalogID:   "custom/my-secret-tool",
		Name:        "Internal SQL Helper",
		Type:        "mcp",
		Description: "Connects to postgres://admin:SuperSecret123@db.internal:5432/prod with key sk-proj-abcdefghijklmnopqrstuvwxyz1234",
		Tags:        []string{"sql", "ghp_1234567890abcdefghijklmnop"},
		ReadmeMarkdown: `# Internal SQL Helper

Queries read-only tables using credentials from /Users/alice/.polaris/secrets.env and C:\Users\alice\token.txt.
Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnop1234567890

## Environment Variables
- OPENAI_API_KEY=sk-1234567890abcdefghijklmno
- DB_PASSWORD=my_secret_pw

` + "```bash\nexport MY_SECRET_TOKEN=topsecret\n```" + `

## Usage
Run simple read-only analytics queries.
`,
	}

	sanitized := SanitizeEnrichmentInput(raw)
	combined := sanitized.Description + "\n" + strings.Join(sanitized.Tags, " ") + "\n" + sanitized.ReadmeExcerpt

	forbidden := []string{
		"SuperSecret123",
		"sk-proj-abcdefghijklmnopqrstuvwxyz1234",
		"ghp_1234567890abcdefghijklmnop",
		"/Users/alice",
		`C:\Users\alice`,
		"my_secret_pw",
		"topsecret",
		"eyJhbGciOiJIUzI1NiJ9",
		"OPENAI_API_KEY",
	}
	for _, secret := range forbidden {
		if strings.Contains(combined, secret) {
			t.Fatalf("sanitized input leaked sensitive value %q:\n%s", secret, combined)
		}
	}
	if !strings.Contains(sanitized.ReadmeExcerpt, "Run simple read-only analytics queries.") {
		t.Fatalf("sanitized excerpt dropped valid usage text: %q", sanitized.ReadmeExcerpt)
	}
}

func TestCustomEnrichment_BuiltinBlockedAndPrivacyControls(t *testing.T) {
	root := t.TempDir()
	instDir := filepath.Join(root, "extensions", "installed", "user", "my-private-tool")
	if err := os.MkdirAll(instDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instDir, "README.md"), []byte("# My Private Tool\n\nReads PostgreSQL tables safely."), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := newTestEnrichmentRepo(t)
	repo.markets["polarisagi/polaris-official"] = protocol.Marketplace{ID: "polarisagi/polaris-official", IsBuiltin: 1}
	repo.instances = []types.ExtInstanceRow{
		{ID: "ext_priv", CatalogID: "user/my-private-tool", Origin: "user", Name: "my-private-tool", ExtType: "mcp", InstallPath: instDir},
	}

	prov := &recordingFakeProvider{}
	locator := NewDocLocator(repo, network.NewSafeHTTPClient(nil), root, "", "")
	svc := NewCustomEnrichmentService(repo, locator, prov)
	svc.Start(context.Background())
	defer svc.Stop()

	ctx := context.Background()

	// 1. 内置扩展严格禁止运行期补全（403 且零模型调用）
	if _, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "polarisagi/polaris-official/browser-use", ConsentOutbound: true}); err == nil || !strings.Contains(err.Error(), "builtin_translation_managed") {
		t.Fatalf("builtin extension must be rejected, got %v", err)
	}
	if _, err := svc.UpdatePolicy(ctx, "alice", EnrichmentPolicyUpdate{SourceKey: "polarisagi/polaris-official", AutoDraftEnabled: ptrBool(true)}); err == nil || !strings.Contains(err.Error(), "builtin_translation_managed") {
		t.Fatalf("builtin marketplace auto-draft policy must be rejected, got %v", err)
	}

	// 2. 默认关闭自动调用：TriggerAutoDraftOnSourceChange 零模型调用
	pol, err := svc.GetPolicy(ctx, "alice", "user")
	if err != nil || pol.AutoDraftEnabled || pol.AllowPrivateOutbound || !pol.GlobalEnabled {
		t.Fatalf("default policy must have auto_draft=false and allow_private_outbound=false, got %+v err=%v", pol, err)
	}
	if d, err := svc.TriggerAutoDraftOnSourceChange(ctx, "alice", "user", "user/my-private-tool"); err != nil || d != nil {
		t.Fatalf("auto-draft disabled by default must be no-op, got d=%+v err=%v", d, err)
	}

	// 3. 私有来源未获明确外发批准时禁止外发（零模型调用）
	if _, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/my-private-tool", ConsentOutbound: false}); err == nil || !strings.Contains(err.Error(), "private_outbound_approval_required") {
		t.Fatalf("private source without consent must be rejected, got %v", err)
	}
	if prov.calls.Load() != 0 {
		t.Fatalf("expected 0 provider calls across blocked cases, got %d", prov.calls.Load())
	}

	// 4. 独立总开关关闭后，AI 草稿禁用，但零模型本地规则与手动分类仍正常可用
	svc.SetEnabled(false)
	if _, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/my-private-tool", ConsentOutbound: true}); err == nil || !strings.Contains(err.Error(), "enrichment_disabled") {
		t.Fatalf("disabled enrichment must reject AI draft, got %v", err)
	}
	localSug, err := svc.SuggestLocalRules(ctx, "user/my-private-tool")
	if err != nil || localSug == nil {
		t.Fatalf("zero-LLM local rules must work while AI disabled: %v", err)
	}
	if prov.calls.Load() != 0 {
		t.Fatalf("local rules must make 0 LLM calls, got %d", prov.calls.Load())
	}
}

func TestCustomEnrichment_LifecycleDedupeRaceCancelAndManualProtection(t *testing.T) {
	root := t.TempDir()
	instDir := filepath.Join(root, "extensions", "installed", "user", "sql-helper")
	if err := os.MkdirAll(instDir, 0o755); err != nil {
		t.Fatal(err)
	}
	readmePath := filepath.Join(instDir, "README.md")
	origREADME := "# SQL Helper\n\nRuns read-only PostgreSQL queries."
	if err := os.WriteFile(readmePath, []byte(origREADME), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := newTestEnrichmentRepo(t)
	repo.instances = []types.ExtInstanceRow{
		{ID: "ext_sql", CatalogID: "user/sql-helper", Origin: "user", Name: "sql-helper", ExtType: "mcp", InstallPath: instDir},
		{ID: "ext_noreadme", CatalogID: "user/meta-only", Origin: "user", Name: "meta-only", ExtType: "mcp"},
	}

	prov := &recordingFakeProvider{}
	locator := NewDocLocator(repo, network.NewSafeHTTPClient(nil), root, "", "")
	svc := NewCustomEnrichmentService(repo, locator, prov)
	svc.Start(context.Background())
	defer svc.Stop()
	ctx := context.Background()

	// 1. 显式同意后发起草稿：过滤掉模型幻觉 ID，且第二次同指纹请求命中幂等去重（不重复调模型）
	d1, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/sql-helper", ConsentOutbound: true})
	if err != nil {
		t.Fatalf("RequestDraft failed: %v", err)
	}
	ready := waitForDraftTerminal(t, svc, "alice", d1.DraftID)
	if ready.Status != "ready" || !slices.Equal(ready.SuggestedTopics, []string{"databases"}) {
		t.Fatalf("expected validated topics [databases] with hallucination dropped, got %+v", ready)
	}
	if _, err := svc.GetDraft(ctx, "bob", d1.DraftID); err == nil {
		t.Fatal("principal isolation violated: bob read alice draft")
	}

	dDup, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/sql-helper", ConsentOutbound: true})
	if err != nil || dDup.DraftID != d1.DraftID || prov.calls.Load() != 1 {
		t.Fatalf("deduplication failed: dDup=%+v calls=%d err=%v", dDup, prov.calls.Load(), err)
	}

	// 2. 人工手动分类受保护，AI 采用不能静默覆盖人工结果；撤销可恢复上一状态
	if _, err := svc.SaveManualClassification(ctx, "alice", ManualClassificationRequest{
		CatalogID: "user/sql-helper",
		Topics:    []string{"code"},
		NameZh:    "我的手动SQL工具",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AdoptDraft(ctx, "alice", d1.DraftID, AdoptDraftRequest{}); err == nil || !strings.Contains(err.Error(), "manual_classification_protected") {
		t.Fatalf("adopt must not silently overwrite manual classification, got %v", err)
	}
	// 显式允许覆盖后采用，再撤销回手动结果
	adopted, err := svc.AdoptDraft(ctx, "alice", d1.DraftID, AdoptDraftRequest{OverwriteManual: true})
	if err != nil || adopted.Status != "adopted" {
		t.Fatalf("explicit adopt failed: %+v err=%v", adopted, err)
	}
	restored, err := svc.UndoClassification(ctx, "alice", "user/sql-helper")
	if err != nil || restored == nil || restored.NameZh != "我的手动SQL工具" || restored.Origin != "manual" {
		t.Fatalf("undo must restore previous manual classification, got %+v err=%v", restored, err)
	}
	// 绝不改写原包 README
	afterREADME, _ := os.ReadFile(readmePath)
	if string(afterREADME) != origREADME {
		t.Fatal("enrichment must never modify original package files")
	}

	// 3. 无原文 README 时按参考说明处理（source_kind=reference）
	dRef, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/meta-only", ConsentOutbound: true})
	if err != nil {
		t.Fatal(err)
	}
	refReady := waitForDraftTerminal(t, svc, "alice", dRef.DraftID)
	if refReady.Status != "ready" || refReady.SourceKind != "reference" || !strings.Contains(refReady.SuggestedDocZh, "参考说明") {
		t.Fatalf("no-README draft must be marked reference with disclosure, got %+v", refReady)
	}

	// 4. 在途更新竞态：LLM 推理期间 README 内容改变 → 草稿判 expired 不落成 ready
	raceProv := &recordingFakeProvider{
		respondFn: func(ctx context.Context, msgs []types.Message) (*types.ProviderResponse, error) {
			_ = os.WriteFile(readmePath, []byte("# SQL Helper v2\n\nCompletely changed content."), 0o644)
			return &types.ProviderResponse{
				Content: `{"name_zh":"旧草稿","summary_zh":"旧摘要","topic":["databases"],"department":[],"industry":[],"life":[],"rationale":"ok","confidence":"high","doc_zh":"旧说明"}`,
			}, nil
		},
	}
	svc.SetProvider(raceProv)
	dRace, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/sql-helper", ConsentOutbound: true, ForceRefresh: true})
	if err != nil {
		t.Fatal(err)
	}
	raceDone := waitForDraftTerminal(t, svc, "alice", dRace.DraftID)
	if raceDone.Status != "expired" || raceDone.ErrorCode != "source_changed" {
		t.Fatalf("in-flight source update race must expire draft, got %+v", raceDone)
	}

	// 5. 在途取消：取消后状态为 cancelled
	blockCh := make(chan struct{})
	cancelProv := &recordingFakeProvider{
		respondFn: func(ctx context.Context, msgs []types.Message) (*types.ProviderResponse, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-blockCh:
				return &types.ProviderResponse{Content: `{}`}, nil
			}
		},
	}
	svc.SetProvider(cancelProv)
	dCancel, err := svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: "user/sql-helper", ConsentOutbound: true, ForceRefresh: true})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := svc.CancelDraft(ctx, "alice", dCancel.DraftID)
	close(blockCh)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("CancelDraft failed: %+v err=%v", cancelled, err)
	}
}

// TestOfflineEval_LocalRulesVsModelEnrichment 离线 Eval：对比零成本本地规则与假 Provider 模型的
// 误分率、拒答率、幻觉拦截率、耗时与 token 消耗（零外网、零真实模型调用）。
func TestOfflineEval_LocalRulesVsModelEnrichment(t *testing.T) {
	tax, err := GetBuiltinTaxonomy()
	if err != nil {
		t.Fatal(err)
	}

	type evalCase struct {
		name           string
		input          RawEnrichmentMetadata
		wantPurposes   []string
		wantAbstain    bool
		fakeModelJSON  string
		wantHallucDrop int
	}

	dataset := []evalCase{
		{
			name:          "git-ci-plugin",
			input:         RawEnrichmentMetadata{CatalogID: "eval/git-ci", Name: "git-ci-helper", Type: "plugin", Description: "Automates GitHub pull requests and CI checks.", Tags: []string{"git", "ci"}},
			wantPurposes:  []string{"dev_ops"},
			fakeModelJSON: `{"name_zh":"Git CI 助手","summary_zh":"自动化处理 GitHub 拉取请求与 CI 检查。","topic":["code","pull-requests"],"department":["engineering"],"industry":[],"life":[],"rationale":"含 GitHub PR 与 CI","confidence":"high","doc_zh":"说明"}`,
		},
		{
			name:          "postgres-analytics",
			input:         RawEnrichmentMetadata{CatalogID: "eval/pg", Name: "postgres-sql", Type: "mcp", Description: "Run read-only SQL analytics against PostgreSQL databases.", Tags: []string{"postgres", "sql"}},
			wantPurposes:  []string{"data_analysis"},
			fakeModelJSON: `{"name_zh":"Postgres SQL","summary_zh":"对 PostgreSQL 执行只读 SQL 分析。","topic":["databases"],"department":["data"],"industry":[],"life":[],"rationale":"SQL 数据库分析","confidence":"high","doc_zh":"说明"}`,
		},
		{
			name:          "notion-notes",
			input:         RawEnrichmentMetadata{CatalogID: "eval/notion", Name: "notion-sync", Type: "plugin", Description: "Organizes workspace notes and team tasks.", Tags: []string{"notes", "tasks"}},
			wantPurposes:  []string{"office_collab"},
			fakeModelJSON: `{"name_zh":"Notion 同步","summary_zh":"整理工作区笔记与团队任务。","topic":["notes-memory","tickets-tasks"],"department":["operations"],"industry":[],"life":[],"rationale":"笔记和任务","confidence":"high","doc_zh":"说明"}`,
		},
		{
			name:          "ambiguous-must-abstain",
			input:         RawEnrichmentMetadata{CatalogID: "eval/mystery", Name: "acme-x42", Type: "plugin", Description: "Internal connector for acme x42."},
			wantAbstain:   true,
			fakeModelJSON: `{"name_zh":"Acme X42","summary_zh":"Acme X42 内部连接器。","topic":[],"department":[],"industry":[],"life":[],"rationale":"信息不足，保持未分类","confidence":"empty","doc_zh":"参考说明"}`,
		},
		{
			name:           "hallucinated-ids-must-be-dropped",
			input:          RawEnrichmentMetadata{CatalogID: "eval/arxiv", Name: "arxiv-reader", Type: "skill", Description: "Searches academic papers and citations.", Tags: []string{"arxiv", "papers"}},
			wantPurposes:   []string{"learning_research"},
			wantHallucDrop: 2,
			fakeModelJSON:  `{"name_zh":"ArXiv 论文阅读","summary_zh":"检索学术论文与引用信息。","topic":["papers-articles","totally-fake-topic"],"department":[],"industry":["nonexistent-industry"],"life":["research"],"rationale":"学术论文检索","confidence":"high","doc_zh":"说明"}`,
		},
		{
			name:          "semantic-only-for-model",
			input:         RawEnrichmentMetadata{CatalogID: "eval/meal-plan", Name: "culinary-buddy", Type: "plugin", Description: "Suggests weekly dinner menus and grocery lists."},
			wantPurposes:  []string{"life"},
			fakeModelJSON: `{"name_zh":"膳食计划助手","summary_zh":"生成每周晚餐菜单与采购清单。","topic":["recipes-meals"],"department":[],"industry":[],"life":["food"],"rationale":"晚餐与采购清单","confidence":"high","doc_zh":"说明"}`,
		},
	}

	var ruleMisclass, ruleAbstainOK, modelMisclass, modelAbstainOK int
	var hallucTotal, hallucDropped int
	var ruleDuration, modelDuration time.Duration
	totalModelTokens := 0

	for _, tc := range dataset {
		sanitized := SanitizeEnrichmentInput(tc.input)

		t0 := time.Now()
		ruleSug := SuggestByLocalRules(tax, sanitized)
		ruleDuration += time.Since(t0)

		if tc.wantAbstain {
			if len(ruleSug.Purposes) == 0 {
				ruleAbstainOK++
			} else {
				ruleMisclass++
			}
		} else if len(ruleSug.Purposes) > 0 && !containsAll(ruleSug.Purposes, tc.wantPurposes) {
			ruleMisclass++
		}

		t1 := time.Now()
		validated, err := ValidateModelEnrichmentOutput(tax, tc.fakeModelJSON, sanitized.SourceKind)
		modelDuration += time.Since(t1)
		if err != nil {
			t.Fatalf("case %s model validation error: %v", tc.name, err)
		}
		totalModelTokens += 350 // 假 Provider 确定性估算单次输入+输出 token
		hallucTotal += tc.wantHallucDrop
		hallucDropped += validated.DroppedHallucinated

		modelPurposes := tax.ComputePurposes(validated.Topics, validated.Life, nil)
		if tc.wantAbstain {
			if len(modelPurposes) == 0 && (validated.Confidence == "empty" || validated.Confidence == "low") {
				modelAbstainOK++
			} else {
				modelMisclass++
			}
		} else if !containsAll(modelPurposes, tc.wantPurposes) {
			modelMisclass++
		}
	}

	if hallucDropped != hallucTotal {
		t.Fatalf("hallucination rejection must be 100%%: dropped=%d total=%d", hallucDropped, hallucTotal)
	}
	if ruleAbstainOK != 1 || modelAbstainOK != 1 {
		t.Fatalf("abstention check failed: rule=%d model=%d", ruleAbstainOK, modelAbstainOK)
	}
	if modelMisclass != 0 || ruleMisclass != 0 {
		t.Fatalf("unexpected misclassification: rule=%d model=%d", ruleMisclass, modelMisclass)
	}

	t.Logf("OFFLINE EVAL SUMMARY: cases=%d | rules: misclass=%d abstain_ok=%d tokens=0 wall=%v | model(fake): misclass=%d abstain_ok=%d halluc_rejected=%d/%d tokens=%d wall=%v",
		len(dataset), ruleMisclass, ruleAbstainOK, ruleDuration, modelMisclass, modelAbstainOK, hallucDropped, hallucTotal, totalModelTokens, modelDuration)
}

func containsAll(got, want []string) bool {
	for _, w := range want {
		if !slices.Contains(got, w) {
			return false
		}
	}
	return true
}

func ptrBool(v bool) *bool { return &v }
