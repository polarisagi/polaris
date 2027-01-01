package marketplace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"gopkg.in/yaml.v2"

	"github.com/polarisagi/polaris/configs"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/internal/security/network"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

func TestIsBuiltinMCPRegistry_RealConfigAndSpoofRejection(t *testing.T) {
	data, err := configs.FS.ReadFile("extensions/marketplaces.yaml")
	if err != nil {
		t.Fatalf("read marketplaces.yaml: %v", err)
	}
	var mps []protocol.Marketplace
	if err := yaml.Unmarshal(data, &mps); err != nil {
		t.Fatalf("unmarshal marketplaces.yaml: %v", err)
	}

	matched := 0
	for _, mp := range mps {
		if IsBuiltinMCPRegistry(mp) {
			matched++
			if mp.ID != BuiltinMCPRegistryID {
				t.Fatalf("unexpected builtin registry id: %s", mp.ID)
			}
		}
	}
	if matched != 1 {
		t.Fatalf("expected exactly 1 builtin MCP Registry in marketplaces.yaml, got %d", matched)
	}

	// 假名、用户自建源、篡改地址、非 mcp 类型均不得获得内置身份
	cases := []protocol.Marketplace{
		{ID: "mcp-registry", Type: "mcp", RepoURL: BuiltinMCPRegistryURL, IsBuiltin: 1},
		{ID: BuiltinMCPRegistryID, Type: "mcp", RepoURL: BuiltinMCPRegistryURL, IsBuiltin: 0},
		{ID: BuiltinMCPRegistryID, Type: "mcp", RepoURL: "https://evil.example/v0.1", IsBuiltin: 1},
		{ID: BuiltinMCPRegistryID, Type: "plugin", RepoURL: BuiltinMCPRegistryURL, IsBuiltin: 1},
		{ID: "user/custom-mcp", Type: "mcp", RepoURL: "https://custom.example/v0.1", IsBuiltin: 0},
	}
	for _, c := range cases {
		if IsBuiltinMCPRegistry(c) {
			t.Fatalf("spoofed/custom marketplace must not match builtin registry: %+v", c)
		}
	}
}

func TestParseBuiltinMCPRegistryServerName(t *testing.T) {
	name, err := ParseBuiltinMCPRegistryServerName(BuiltinMCPRegistryID + "/io.github.org/my-server")
	if err != nil || name != "io.github.org/my-server" {
		t.Fatalf("expected slash-preserving server name, got %q err=%v", name, err)
	}

	invalid := []string{
		"other/io.github.org/srv",
		BuiltinMCPRegistryID + "/",
		BuiltinMCPRegistryID + "//srv",
		BuiltinMCPRegistryID + "/srv/",
		BuiltinMCPRegistryID + "/../etc/passwd",
		BuiltinMCPRegistryID + "/io.org/srv?foo=1",
		BuiltinMCPRegistryID + "/io.org/srv#frag",
		BuiltinMCPRegistryID + "/io.org/srv name",
		BuiltinMCPRegistryID + "/io.org/srv\n",
	}
	for _, id := range invalid {
		if got, err := ParseBuiltinMCPRegistryServerName(id); err == nil {
			t.Fatalf("expected error for invalid catalog id %q, got %q", id, got)
		}
	}
}

func TestCatalogSync_BuiltinMCPRegistryNeverCallsListRegistry(t *testing.T) {
	var outbound atomic.Int32
	httpClient := network.NewSafeHTTPClient(nil)
	httpClient.Transport = mockRoundTripperFunc(func(req *http.Request) *http.Response {
		outbound.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"servers":[]}`)),
		}
	})
	regClient, err := NewMCPMarketplaceClient(BuiltinMCPRegistryURL, t.TempDir(), httpClient)
	if err != nil {
		t.Fatal(err)
	}
	cs := NewCatalogSync(nil, regClient, httpClient, t.TempDir())

	builtinMP := protocol.Marketplace{
		ID:        BuiltinMCPRegistryID,
		Type:      "mcp",
		RepoURL:   BuiltinMCPRegistryURL,
		IsBuiltin: 1,
		TrustTier: int(types.TrustCommunity),
		Enabled:   1,
	}
	_, syncErr := cs.Sync(context.Background(), builtinMP, false)
	if !errors.Is(syncErr, ErrBuiltinRegistrySearchOnly) {
		t.Fatalf("expected ErrBuiltinRegistrySearchOnly, got %v", syncErr)
	}
	if outbound.Load() != 0 {
		t.Fatalf("expected 0 outbound HTTP calls for builtin MCP Registry sync, got %d", outbound.Load())
	}

	// 用户自建的自定义 type=mcp 市场维持既有 ListRegistry 同步能力
	customMP := protocol.Marketplace{
		ID:        "mp_custom_mcp",
		Type:      "mcp",
		RepoURL:   "https://custom-mcp.example/v0.1",
		IsBuiltin: 0,
		TrustTier: int(types.TrustCommunity),
		Enabled:   1,
	}
	entries, err := cs.entries(context.Background(), customMP, false)
	if err != nil {
		t.Fatalf("custom mcp marketplace entries failed: %v", err)
	}
	if len(entries) != 0 || outbound.Load() != 1 {
		t.Fatalf("expected custom mcp marketplace to call ListRegistry once, outbound=%d", outbound.Load())
	}
}

func TestMCPMarketplaceClient_SearchPageAndResolveServerVersion(t *testing.T) {
	var calls atomic.Int32
	var lastQuery, lastCursor string

	httpClient := network.NewSafeHTTPClient(nil)
	httpClient.Transport = mockRoundTripperFunc(func(req *http.Request) *http.Response {
		calls.Add(1)
		switch {
		case req.URL.Path == "/v0.1/servers":
			q := req.URL.Query()
			if q.Get("version") != "latest" {
				t.Errorf("expected version=latest, got %q", q.Get("version"))
			}
			if q.Get("limit") != "20" {
				t.Errorf("expected limit=20, got %q", q.Get("limit"))
			}
			lastQuery = q.Get("search")
			lastCursor = q.Get("cursor")
			if lastQuery == "rate-limit" {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": []string{"12"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"slow down"}`)),
				}
			}
			if lastCursor == "repeat-cursor" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(`{
						"servers":[],
						"metadata":{"count":9999,"nextCursor":"repeat-cursor"}
					}`)),
				}
			}
			payload := `{
				"servers":[
					{
						"server":{
							"name":"io.github.org/github-mcp",
							"description":"GitHub MCP",
							"version":"1.2.0",
							"remotes":[{"type":"streamable-http","url":"https://mcp.example/github"}]
						},
						"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}
					},
					{
						"server":{
							"name":"io.github.org/github-mcp",
							"description":"Duplicate Entry",
							"version":"1.2.0",
							"remotes":[{"type":"streamable-http","url":"https://mcp.example/github"}]
						}
					},
					{
						"server":{
							"name":"io.github.org/deleted-srv",
							"description":"Deleted",
							"version":"0.1.0",
							"remotes":[{"type":"streamable-http","url":"https://mcp.example/deleted"}]
						},
						"_meta":{"io.modelcontextprotocol.registry/official":{"status":"deleted"}}
					}
				],
				"metadata":{"count":500,"nextCursor":"cursor-page-2"}
			}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}

		case strings.HasPrefix(req.URL.EscapedPath(), "/v0.1/servers/io.github.org%2Fgithub-mcp/versions/1.2.0"):
			payload := `{
				"server":{
					"name":"io.github.org/github-mcp",
					"description":"GitHub MCP",
					"version":"1.2.0",
					"remotes":[{"type":"streamable-http","url":"https://mcp.example/github"}]
				},
				"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active","isLatest":true}}
			}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}

		case strings.HasPrefix(req.URL.EscapedPath(), "/v0.1/servers/io.github.org%2Fdeprecated-srv/versions/1.0.0"):
			payload := `{
				"server":{
					"name":"io.github.org/deprecated-srv",
					"description":"Old",
					"version":"1.0.0",
					"remotes":[{"type":"streamable-http","url":"https://mcp.example/old"}]
				},
				"_meta":{"io.modelcontextprotocol.registry/official":{"status":"deprecated"}}
			}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`))}
		}
	})

	client, err := NewMCPMarketplaceClient("https://registry.example/v0.1", t.TempDir(), httpClient)
	if err != nil {
		t.Fatal(err)
	}

	// 空词：零出站请求
	emptyPage, err := client.SearchPage(context.Background(), "   ", "", 20)
	if err != nil || len(emptyPage.Entries) != 0 || emptyPage.NextCursor != "" || calls.Load() != 0 {
		t.Fatalf("empty query must return empty page with 0 calls: page=%+v err=%v calls=%d", emptyPage, err, calls.Load())
	}

	// 短词（2 个 Unicode 字符）：零出站请求并返回 CodeInvalidInput
	if _, err := client.SearchPage(context.Background(), "数据", "", 20); !apperr.IsCode(err, apperr.CodeInvalidInput) || calls.Load() != 0 {
		t.Fatalf("2-rune query must fail with CodeInvalidInput and 0 calls: err=%v calls=%d", err, calls.Load())
	}

	// 捕获日志确认不记录原始查询词与游标
	oldLogger := slog.Default()
	var logBuf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(oldLogger)

	// 正常搜索：只取一页，去重并过滤 deleted，保留斜杠和社区信任
	page, err := client.SearchPage(context.Background(), "secret-query-term", "", 20)
	if err != nil {
		t.Fatalf("SearchPage failed: %v", err)
	}
	if calls.Load() != 1 || len(page.Entries) != 1 || page.NextCursor != "cursor-page-2" {
		t.Fatalf("unexpected search page: calls=%d entries=%+v next=%q", calls.Load(), page.Entries, page.NextCursor)
	}
	got := page.Entries[0]
	if got.ID != BuiltinMCPRegistryID+"/io.github.org/github-mcp" || got.TrustTier != int(types.TrustCommunity) || got.SourcePin == "" {
		t.Fatalf("unexpected entry metadata: %+v", got)
	}
	if strings.Contains(logBuf.String(), "secret-query-term") || strings.Contains(logBuf.String(), "cursor-page-2") {
		t.Fatalf("raw query or cursor leaked to logs: %s", logBuf.String())
	}

	// 重复游标防护
	repPage, err := client.SearchPage(context.Background(), "github", "repeat-cursor", 20)
	if err != nil || repPage.NextCursor != "" {
		t.Fatalf("repeated cursor must be cleared, got next=%q err=%v", repPage.NextCursor, err)
	}

	// 429 保留 Retry-After
	_, err = client.SearchPage(context.Background(), "rate-limit", "", 20)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Code != apperr.CodeResourceExhausted || ae.RetryAfter != 12 {
		t.Fatalf("expected CodeResourceExhausted RetryAfter=12, got %v", err)
	}

	// 精确版本复核（保留斜杠编码 %2F）
	resolved, err := client.ResolveServerVersion(context.Background(), "io.github.org/github-mcp", "1.2.0")
	if err != nil {
		t.Fatalf("ResolveServerVersion failed: %v", err)
	}
	if resolved.SourcePin != got.SourcePin || resolved.ID != got.ID {
		t.Fatalf("resolved entry mismatch: got=%+v want=%+v", resolved, got)
	}

	// 已废弃/删除状态拒绝安装
	if _, err := client.ResolveServerVersion(context.Background(), "io.github.org/deprecated-srv", "1.0.0"); !apperr.IsCode(err, apperr.CodeConflict) {
		t.Fatalf("expected CodeConflict for deprecated server, got %v", err)
	}

	// 不存在的服务器返回 CodeNotFound
	if _, err := client.ResolveServerVersion(context.Background(), "io.github.org/nonexistent", "1.0.0"); !apperr.IsCode(err, apperr.CodeNotFound) {
		t.Fatalf("expected CodeNotFound for missing server, got %v", err)
	}
	_ = json.Marshal // keep import clean if needed
}
