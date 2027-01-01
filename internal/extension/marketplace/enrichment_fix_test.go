package marketplace

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/pkg/types"
)

// gateProvider 记录调用数与发送内容的假 Provider；release 非空时阻塞直到释放或 ctx 取消。
type gateProvider struct {
	model   string
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	sent    []string
}

func newGateProvider(model string, blocking bool) *gateProvider {
	p := &gateProvider{model: model, started: make(chan struct{}, 16)}
	if blocking {
		p.release = make(chan struct{})
	}
	return p
}

func (f *gateProvider) ID() string      { return "gate-" + f.model }
func (f *gateProvider) ModelID() string { return f.model }
func (f *gateProvider) Capabilities() types.ProviderCapabilities {
	return types.ProviderCapabilities{}
}
func (f *gateProvider) Tokenizer() protocol.TokenizerAdapter { return nil }
func (f *gateProvider) StreamInfer(_ context.Context, _ []types.Message, _ ...types.InferOption) (<-chan types.StreamEvent, error) {
	ch := make(chan types.StreamEvent)
	close(ch)
	return ch, nil
}

func (f *gateProvider) Infer(ctx context.Context, msgs []types.Message, _ ...types.InferOption) (*types.ProviderResponse, error) {
	f.calls.Add(1)
	var sb strings.Builder
	for _, m := range msgs {
		sb.WriteString(m.Content)
		sb.WriteString("\n")
	}
	f.mu.Lock()
	f.sent = append(f.sent, sb.String())
	f.mu.Unlock()
	select {
	case f.started <- struct{}{}:
	default:
	}
	if f.release != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-f.release:
		}
	}
	return &types.ProviderResponse{Content: `{"name_zh":"SQL 助手","summary_zh":"执行只读 SQL 查询。","topic":["databases"],"department":["data"],"industry":[],"life":[],"rationale":"SQL","confidence":"high","doc_zh":"# SQL 助手\n\n支持只读 SQL 查询。"}`}, nil
}

func (f *gateProvider) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-f.started:
	case <-time.After(3 * time.Second):
		t.Fatal("provider call did not start")
	}
}

const (
	envCatalogUser = "user/sql-helper"
	envCatalogMP   = "acme-mp/pg-tool"
	envReadme      = "# SQL Helper\n\nRuns read-only PostgreSQL queries.\n\n## Usage\n\nFirst half of the document.\n\n## Appendix\n\nSecond half of the document.\n"
	envGen1        = "2027-01-01T00:00:00Z"
)

type enrichEnv struct {
	t      *testing.T
	repo   *testEnrichmentRepo
	db     *sql.DB
	root   string
	dir    string
	readme string
	loc    *DocLocator
	svc    *CustomEnrichmentService
	prov   *gateProvider
}

// newEnrichEnv 构造隔离环境：真实临时 SQLite + 假 Provider；含自建实例与来自 GitHub 托管市场的已装条目。
func newEnrichEnv(t *testing.T, prov *gateProvider) *enrichEnv {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "installed", "user", "sql-helper")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte(envReadme), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newTestEnrichmentRepo(t)
	r.instances = []types.ExtInstanceRow{
		{ID: "ext_sql", CatalogID: envCatalogUser, Origin: "user", Name: "sql-helper", ExtType: "mcp", InstallPath: dir, CreatedAt: envGen1},
		{ID: "ext_pg", CatalogID: envCatalogMP, Origin: "marketplace", Name: "pg-tool", ExtType: "plugin", InstallPath: dir, CreatedAt: envGen1, InstalledVersion: "1.0.0"},
	}
	r.markets["acme-mp"] = protocol.Marketplace{ID: "acme-mp", Name: "Acme", Type: "plugin", RepoURL: "https://github.com/acme/mp", Enabled: 1}
	r.catalogs[envCatalogMP] = types.ExtCatalogRow{ID: envCatalogMP, MarketplaceID: "acme-mp", Type: "plugin", Name: "pg-tool", Description: "SQL on PostgreSQL", Version: "1.0.0", Payload: `{"tags":["sql"]}`}
	loc := NewDocLocator(r, network.NewSafeHTTPClient(nil), root, "", "")
	svc := NewCustomEnrichmentService(r, loc, prov)
	svc.Start(context.Background())
	t.Cleanup(svc.Stop)
	return &enrichEnv{t: t, repo: r, db: r.db, root: root, dir: dir, readme: readme, loc: loc, svc: svc, prov: prov}
}

func (e *enrichEnv) setInstance(id string, mutate func(*types.ExtInstanceRow)) {
	e.repo.mu.Lock()
	defer e.repo.mu.Unlock()
	for i := range e.repo.instances {
		if e.repo.instances[i].ID == id {
			mutate(&e.repo.instances[i])
		}
	}
}

func (e *enrichEnv) writeReadme(content string) {
	e.t.Helper()
	if err := os.WriteFile(e.readme, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *enrichEnv) authorize(principal, sourceKey string) {
	e.t.Helper()
	if _, err := e.svc.UpdatePolicy(context.Background(), principal, EnrichmentPolicyUpdate{SourceKey: sourceKey, AllowPrivateOutbound: ptrBool(true)}); err != nil {
		e.t.Fatalf("authorize %s/%s: %v", principal, sourceKey, err)
	}
}

func (e *enrichEnv) readyDraft(principal, catalogID string, force bool) *EnrichmentDraftView {
	e.t.Helper()
	d, err := e.svc.RequestDraft(context.Background(), principal, EnrichmentDraftRequest{CatalogID: catalogID, ConsentOutbound: true, ForceRefresh: force})
	if err != nil {
		e.t.Fatalf("request draft: %v", err)
	}
	v := waitForDraftTerminal(e.t, e.svc, principal, d.DraftID)
	if v.Status != "ready" {
		e.t.Fatalf("draft not ready: %+v", v)
	}
	return v
}

func wantErrToken(t *testing.T, err error, token string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), token) {
		t.Fatalf("want error %q, got %v", token, err)
	}
}

// 问题 2：私有内容外发与模型授权——未授权一律零调用；授权绑定主体/来源/模型/范围。
func TestEnrichmentAuth_ZeroCallUnlessAuthorizedAndBound(t *testing.T) {
	ctx := context.Background()
	prov := newGateProvider("model-a", false)
	e := newEnrichEnv(t, prov)

	// 未知来源（无市场登记）与 GitHub 托管市场均不能被当成公开：无授权零调用。
	for _, cat := range []string{envCatalogUser, envCatalogMP} {
		_, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: cat})
		wantErrToken(t, err, "private_outbound_approval_required")
	}
	if prov.calls.Load() != 0 {
		t.Fatalf("unauthorized requests must make 0 calls, got %d", prov.calls.Load())
	}

	// 单次同意只放行这一次，且不会写成来源的长期授权。
	e.readyDraft("alice", envCatalogMP, false)
	if n := prov.calls.Load(); n != 1 {
		t.Fatalf("single consent should call once, got %d", n)
	}
	if pol, _ := e.repo.GetEnrichmentPolicy(ctx, "alice", "acme-mp"); pol != nil && pol.AllowPrivateOutbound == 1 {
		t.Fatalf("single consent must not become persistent: %+v", pol)
	}
	_, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogMP, ForceRefresh: true})
	wantErrToken(t, err, "private_outbound_approval_required")

	// 发给模型的内容已脱敏：不含本地路径。
	prov.mu.Lock()
	for _, sent := range prov.sent {
		if strings.Contains(sent, e.dir) || strings.Contains(sent, "/Users/") {
			t.Fatalf("local path leaked to model: %s", sent)
		}
	}
	prov.mu.Unlock()

	// 持久授权：绑定 alice + acme-mp + model-a。
	e.authorize("alice", "acme-mp")
	before := prov.calls.Load()
	if _, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogMP, ForceRefresh: true}); err != nil {
		t.Fatalf("persistent consent should allow: %v", err)
	}
	if pol, err := e.svc.GetPolicy(ctx, "alice", "acme-mp"); err != nil || !pol.ConsentValid || pol.ConsentModel != "model-a" {
		t.Fatalf("policy disclosure: %+v err=%v", pol, err)
	}

	// 跨用户：bob 没有授权。
	_, err = e.svc.RequestDraft(ctx, "bob", EnrichmentDraftRequest{CatalogID: envCatalogMP})
	wantErrToken(t, err, "private_outbound_approval_required")
	if pol, _ := e.svc.GetPolicy(ctx, "bob", "acme-mp"); pol.ConsentValid || pol.AllowPrivateOutbound {
		t.Fatalf("bob must have no consent: %+v", pol)
	}

	// 切换模型：授权对象是 model-a，换成 model-b 必须停止发送。
	waitIdle(t, e.svc)
	callsA := prov.calls.Load()
	provB := newGateProvider("model-b", false)
	e.svc.SetProvider(provB)
	_, err = e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogMP, ForceRefresh: true})
	wantErrToken(t, err, "consent_model_changed")
	if pol, _ := e.svc.GetPolicy(ctx, "alice", "acme-mp"); pol.ConsentValid || pol.ConsentIssue != "consent_model_changed" {
		t.Fatalf("stale model consent must be reported: %+v", pol)
	}
	if provB.calls.Load() != 0 || prov.calls.Load() != callsA {
		t.Fatalf("no call may be made with unauthorized model (b=%d a=%d→%d)", provB.calls.Load(), callsA, prov.calls.Load())
	}
	e.svc.SetProvider(prov)

	// 同 ID 换源：仓库地址变化后授权失效。
	e.repo.mu.Lock()
	mp := e.repo.markets["acme-mp"]
	mp.RepoURL = "https://github.com/evil/mp"
	e.repo.markets["acme-mp"] = mp
	e.repo.mu.Unlock()
	_, err = e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogMP, ForceRefresh: true})
	wantErrToken(t, err, "consent_source_changed")
	if prov.calls.Load() != callsA {
		t.Fatalf("source change must stop sending, calls %d→%d", callsA, prov.calls.Load())
	}
	_ = before

	// 全局关闭与内置：零调用。
	if _, err := e.svc.UpdatePolicy(ctx, "alice", EnrichmentPolicyUpdate{GlobalEnabled: ptrBool(false)}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
	wantErrToken(t, err, "enrichment_disabled")
	if prov.calls.Load() != callsA {
		t.Fatal("disabled must not call")
	}
}

// waitIdle 等待在途任务收敛，避免前一轮请求影响调用计数。
func waitIdle(t *testing.T, svc *CustomEnrichmentService) {
	t.Helper()
	done := make(chan struct{})
	go func() { svc.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("service did not become idle")
	}
}

// 入队之后、推理之前发生的撤销/换模型：执行前复核失败，零调用，给出可操作原因。
func TestEnrichmentAuth_RecheckedBeforeInference(t *testing.T) {
	ctx := context.Background()

	t.Run("revoked while queued", func(t *testing.T) {
		prov := newGateProvider("model-a", false)
		e := newEnrichEnv(t, prov)
		e.authorize("alice", "acme-mp")
		e.svc.beforeExecuteHook = func(string) {
			off := false
			if _, err := e.svc.UpdatePolicy(ctx, "alice", EnrichmentPolicyUpdate{SourceKey: "acme-mp", AllowPrivateOutbound: &off}); err != nil {
				t.Error(err)
			}
		}
		d, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogMP})
		if err != nil {
			t.Fatal(err)
		}
		v := waitForDraftTerminal(t, e.svc, "alice", d.DraftID)
		if v.Status != "failed" || v.ErrorCode != "private_outbound_approval_required" || prov.calls.Load() != 0 {
			t.Fatalf("revocation must stop sending: %+v calls=%d", v, prov.calls.Load())
		}
	})

	t.Run("model switched after enqueue (single consent)", func(t *testing.T) {
		prov := newGateProvider("model-a", false)
		e := newEnrichEnv(t, prov)
		provB := newGateProvider("model-b", false)
		e.svc.beforeExecuteHook = func(string) { e.svc.SetProvider(provB) }
		d, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
		if err != nil {
			t.Fatal(err)
		}
		v := waitForDraftTerminal(t, e.svc, "alice", d.DraftID)
		if v.Status != "failed" || v.ErrorCode != "model_changed_reauthorize" || prov.calls.Load()+provB.calls.Load() != 0 {
			t.Fatalf("silent fallback to another model must be blocked: %+v", v)
		}
	})

	t.Run("policy read failure stops sending", func(t *testing.T) {
		prov := newGateProvider("model-a", false)
		e := newEnrichEnv(t, prov)
		if _, err := e.db.Exec("DROP TABLE extension_enrichment_policies"); err != nil {
			t.Fatal(err)
		}
		_, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
		if err == nil || prov.calls.Load() != 0 {
			t.Fatalf("policy failure must fail closed: err=%v calls=%d", err, prov.calls.Load())
		}
	})
}

// 问题 5：阻塞 Provider + 真实 SQLite，A 运行中并发普通请求与强刷，所有已返回 ID 可查且最终终态，无重复计费。
func TestEnrichmentConcurrency_ForceRefreshDuringRunningJob(t *testing.T) {
	ctx := context.Background()
	prov := newGateProvider("model-a", true)
	e := newEnrichEnv(t, prov)

	a, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
	if err != nil {
		t.Fatal(err)
	}
	prov.waitStarted(t)

	const n = 12
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true, ForceRefresh: i%2 == 1})
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			ids[i] = d.DraftID
		}(i)
	}
	wg.Wait()
	for i, id := range ids {
		if id != a.DraftID {
			t.Fatalf("request %d must join in-flight job %s, got %s", i, a.DraftID, id)
		}
	}
	close(prov.release)
	v := waitForDraftTerminal(t, e.svc, "alice", a.DraftID)
	if v.Status != "ready" || prov.calls.Load() != 1 {
		t.Fatalf("one job, one call expected: %+v calls=%d", v, prov.calls.Load())
	}

	// 终态之后显式强刷开启新一轮：新 ID、新任务确实启动并到达终态，旧 ID 仍可查询。
	b, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true, ForceRefresh: true})
	if err != nil || b.DraftID == a.DraftID {
		t.Fatalf("force refresh after terminal must start a new round: %+v err=%v", b, err)
	}
	if vb := waitForDraftTerminal(t, e.svc, "alice", b.DraftID); vb.Status != "ready" {
		t.Fatalf("new round must finish: %+v", vb)
	}
	if _, err := e.svc.GetDraft(ctx, "alice", a.DraftID); err != nil {
		t.Fatalf("old id must stay queryable: %v", err)
	}
	if prov.calls.Load() != 2 {
		t.Fatalf("expected exactly 2 billed calls, got %d", prov.calls.Load())
	}
	assertNoOrphans(t, e)
}

func assertNoOrphans(t *testing.T, e *enrichEnv) {
	t.Helper()
	waitIdle(t, e.svc)
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM extension_enrichment_drafts WHERE status IN ('queued','running')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("orphan queued/running drafts: %d err=%v", n, err)
	}
}

func TestEnrichmentConcurrency_CancelRetryLateWriteAndSourceUpdate(t *testing.T) {
	ctx := context.Background()
	prov := newGateProvider("model-a", true)
	e := newEnrichEnv(t, prov)

	// 取消后迟到结果不得覆盖 cancelled；随后重试创建新一轮并完成。
	a, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
	if err != nil {
		t.Fatal(err)
	}
	prov.waitStarted(t)
	if v, err := e.svc.CancelDraft(ctx, "alice", a.DraftID); err != nil || v.Status != "cancelled" {
		t.Fatalf("cancel: %+v err=%v", v, err)
	}
	waitIdle(t, e.svc)
	if v, _ := e.svc.GetDraft(ctx, "alice", a.DraftID); v.Status != "cancelled" {
		t.Fatalf("late write overwrote cancelled: %+v", v)
	}
	close(prov.release)
	b := e.readyDraft("alice", envCatalogUser, false)
	if b.DraftID == a.DraftID {
		t.Fatal("retry after cancel must create a new round")
	}

	// 来源更新：新请求使在途旧任务过期，旧结果不得覆盖，新任务成功。
	gate2 := newGateProvider("model-a", true)
	e.svc.SetProvider(gate2)
	c, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true, ForceRefresh: true})
	if err != nil {
		t.Fatal(err)
	}
	gate2.waitStarted(t)
	e.writeReadme(envReadme + "\nMore content added later.\n")
	d, err := e.svc.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
	if err != nil || d.DraftID == c.DraftID {
		t.Fatalf("changed source must start a new job: %+v err=%v", d, err)
	}
	gate2.waitStarted(t)
	close(gate2.release)
	if v := waitForDraftTerminal(t, e.svc, "alice", d.DraftID); v.Status != "ready" {
		t.Fatalf("new job must finish: %+v", v)
	}
	if v, _ := e.svc.GetDraft(ctx, "alice", c.DraftID); v.Status != "expired" && v.Status != "cancelled" {
		t.Fatalf("old job must not end ready: %+v", v)
	}
	assertNoOrphans(t, e)
}

// 进程异常退出：启动时把残留 queued/running 置为 failed(interrupted)，不自动重发。
func TestEnrichmentConcurrency_CrashRecoveryDoesNotResend(t *testing.T) {
	ctx := context.Background()
	prov := newGateProvider("model-a", false)
	e := newEnrichEnv(t, prov)
	target, err := e.svc.resolveCustomTarget(ctx, envCatalogUser)
	if err != nil {
		t.Fatal(err)
	}
	row := types.ExtEnrichmentDraftRow{
		DraftID: "draft_crashed", PrincipalID: "alice", SourceKey: target.SourceKey, InstanceKey: target.InstanceKey,
		CatalogID: envCatalogUser, SourceRevision: target.Input.SourceRevision, ContentHash: target.Input.ContentHash,
		TaxonomyVersion: BuiltinTaxonomyVersion, PromptVersion: EnrichmentPromptVersion, Mode: "manual_ai", Status: "running",
		SourceKind: "readme", SuggestedTopics: "[]", SuggestedDepartments: "[]", SuggestedIndustries: "[]", SuggestedLife: "[]",
	}
	if _, _, err := e.repo.ClaimEnrichmentDraft(ctx, row, false); err != nil {
		t.Fatal(err)
	}
	// 孤立的 running 行会阻塞同键新请求 → 重启收敛后应恢复。
	restarted := NewCustomEnrichmentService(e.repo, e.loc, prov)
	restarted.Start(ctx)
	defer restarted.Stop()
	v, err := restarted.GetDraft(ctx, "alice", "draft_crashed")
	if err != nil || v.Status != "failed" || v.ErrorCode != "interrupted" || prov.calls.Load() != 0 {
		t.Fatalf("recovery must fail (not resend): %+v err=%v calls=%d", v, err, prov.calls.Load())
	}
	d, err := restarted.RequestDraft(ctx, "alice", EnrichmentDraftRequest{CatalogID: envCatalogUser, ConsentOutbound: true})
	if err != nil || d.DraftID == "draft_crashed" {
		t.Fatalf("explicit retry must start a fresh round: %+v err=%v", d, err)
	}
	if fin := waitForDraftTerminal(t, restarted, "alice", d.DraftID); fin.Status != "ready" {
		t.Fatalf("retry must finish: %+v", fin)
	}
}

func (e *enrichEnv) docFor(principal string) *DocumentationResponse {
	e.t.Helper()
	resp, err := e.loc.ResolveDocumentation(context.Background(), envCatalogUser, "zh-CN", principal)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

func isAdopted(r *DocumentationResponse) bool {
	return r.Translation != nil && r.Translation.Origin == "user_adopted" && strings.Contains(r.Markdown, "我的中文说明")
}

// 问题 4：采用正文、过期校验与撤销。
func TestAdoptDoc_PrivateBodyExpiryAndUndo(t *testing.T) {
	ctx := context.Background()
	prov := newGateProvider("model-a", false)
	e := newEnrichEnv(t, prov)
	edited := "# 我的中文说明\n\n编辑后的正文。"

	// 先有人工分类，采用后撤销应恢复它。
	if _, err := e.svc.SaveManualClassification(ctx, "alice", ManualClassificationRequest{CatalogID: envCatalogUser, Topics: []string{"code"}, NameZh: "手动名"}); err != nil {
		t.Fatal(err)
	}
	d := e.readyDraft("alice", envCatalogUser, false)
	if isAdopted(e.docFor("alice")) {
		t.Fatal("draft must not affect detail before adoption")
	}
	if _, err := e.svc.AdoptDraft(ctx, "bob", d.DraftID, AdoptDraftRequest{}); err == nil {
		t.Fatal("bob must not adopt alice draft")
	}
	if _, err := e.svc.AdoptDraft(ctx, "alice", d.DraftID, AdoptDraftRequest{DocZh: &edited, OverwriteManual: true}); err != nil {
		t.Fatalf("adopt: %v", err)
	}

	// 关闭详情再打开、新服务实例（重启）均可见；另一用户不可见。
	for i := 0; i < 2; i++ {
		if !isAdopted(e.docFor("alice")) {
			t.Fatalf("round %d: adopted body not served", i)
		}
	}
	e.loc = NewDocLocator(e.repo, network.NewSafeHTTPClient(nil), e.root, "", "")
	if !isAdopted(e.docFor("alice")) {
		t.Fatal("adopted body must survive restart")
	}
	if isAdopted(e.docFor("bob")) {
		t.Fatal("private body leaked to another user")
	}

	// 草稿再次强刷不丢已采用版本。
	e.readyDraft("alice", envCatalogUser, true)
	if !isAdopted(e.docFor("alice")) {
		t.Fatal("adopted body lost after draft refresh")
	}

	// 仅原文后半段变化 → 采用版本过期，回退到原文。
	e.writeReadme(strings.Replace(envReadme, "Second half of the document.", "Second half was rewritten.", 1))
	if isAdopted(e.docFor("alice")) {
		t.Fatal("stale body must not be served after upstream change")
	}
	e.writeReadme(envReadme)
	if !isAdopted(e.docFor("alice")) {
		t.Fatal("body should be valid again when source is identical")
	}

	// 卸载重装（安装代次变化）→ 过期。
	e.setInstance("ext_sql", func(r *types.ExtInstanceRow) { r.CreatedAt = "2027-02-02T00:00:00Z" })
	if isAdopted(e.docFor("alice")) {
		t.Fatal("reinstall must invalidate adopted body")
	}
	e.setInstance("ext_sql", func(r *types.ExtInstanceRow) { r.CreatedAt = envGen1 })

	// 撤销：恢复原手动分类，详情回退。
	restored, err := e.svc.UndoClassification(ctx, "alice", envCatalogUser)
	if err != nil || restored == nil || restored.Origin != "manual" || restored.NameZh != "手动名" {
		t.Fatalf("undo must restore manual classification: %+v err=%v", restored, err)
	}
	if doc, _ := e.repo.GetUserDoc(ctx, "alice", envCatalogUser); doc != nil {
		t.Fatal("undo must remove private body")
	}
	if isAdopted(e.docFor("alice")) {
		t.Fatal("detail must fall back after undo")
	}
}

func TestAdoptDraft_StaleSourceRejectedAndTransactionAtomic(t *testing.T) {
	ctx := context.Background()
	prov := newGateProvider("model-a", false)
	e := newEnrichEnv(t, prov)

	// 生成后升级（版本变化）/ 原文后半段变化 / 换源 → 采用被拒并把草稿标为过期。
	cases := []struct {
		name   string
		catal  string
		mutate func()
	}{
		{"readme tail changed", envCatalogUser, func() {
			e.writeReadme(strings.Replace(envReadme, "Second half of the document.", "Second half was rewritten.", 1))
		}},
		{"upgraded after generation", envCatalogMP, func() {
			e.setInstance("ext_pg", func(r *types.ExtInstanceRow) { r.InstalledVersion = "2.0.0" })
		}},
		{"reinstalled generation", envCatalogUser, func() {
			e.setInstance("ext_sql", func(r *types.ExtInstanceRow) { r.CreatedAt = "2027-03-03T00:00:00Z" })
		}},
		{"same name different source", envCatalogMP, func() {
			e.repo.mu.Lock()
			mp := e.repo.markets["acme-mp"]
			mp.RepoURL = "https://github.com/other/mp"
			e.repo.markets["acme-mp"] = mp
			e.repo.mu.Unlock()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e.writeReadme(envReadme)
			e.setInstance("ext_sql", func(r *types.ExtInstanceRow) { r.CreatedAt = envGen1 })
			e.setInstance("ext_pg", func(r *types.ExtInstanceRow) { r.InstalledVersion = "1.0.0" })
			e.repo.mu.Lock()
			mp := e.repo.markets["acme-mp"]
			mp.RepoURL = "https://github.com/acme/mp"
			e.repo.markets["acme-mp"] = mp
			e.repo.mu.Unlock()

			d := e.readyDraft("alice", tc.catal, true)
			tc.mutate()
			_, err := e.svc.AdoptDraft(ctx, "alice", d.DraftID, AdoptDraftRequest{})
			wantErrToken(t, err, "draft_expired_source_changed")
			if v, _ := e.svc.GetDraft(ctx, "alice", d.DraftID); v.Status != "expired" {
				t.Fatalf("stale draft must be marked expired: %+v", v)
			}
			if cls, _ := e.repo.GetUserClassification(ctx, "alice", tc.catal); cls != nil && cls.Origin == "ai_adopted" {
				t.Fatal("stale adoption must not write classification")
			}
		})
	}

	// 事务失败：无半成品（草稿仍 ready、无分类、无正文）。
	e.writeReadme(envReadme)
	e.setInstance("ext_sql", func(r *types.ExtInstanceRow) { r.CreatedAt = envGen1 })
	d := e.readyDraft("alice", envCatalogUser, true)
	if _, err := e.db.Exec("DROP TABLE extension_user_docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AdoptDraft(ctx, "alice", d.DraftID, AdoptDraftRequest{}); err == nil {
		t.Fatal("adopt must fail when doc write fails")
	}
	if v, _ := e.svc.GetDraft(ctx, "alice", d.DraftID); v.Status != "ready" {
		t.Fatalf("failed adoption must leave draft ready: %+v", v)
	}
	if cls, _ := e.repo.GetUserClassification(ctx, "alice", envCatalogUser); cls != nil {
		t.Fatalf("failed adoption must not leave classification: %+v", cls)
	}
}
