package marketplace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// MCP Registry server.json（registry.modelcontextprotocol.io，MCP 官方发现标准）中的安装信息。
type mcpPackageDef struct {
	RegistryType         string       `json:"registryType"`
	Identifier           string       `json:"identifier"`
	Version              string       `json:"version"`
	RuntimeHint          string       `json:"runtimeHint"`
	Transport            mcpRemoteDef `json:"transport"`
	PackageArguments     []mcpArgDef  `json:"packageArguments"`
	EnvironmentVariables []mcpEnvDef  `json:"environmentVariables"`
}

type mcpArgDef struct {
	Type    string `json:"type"` // positional / named
	Name    string `json:"name"`
	Value   string `json:"value"`
	Default string `json:"default"`
}

type mcpEnvDef struct {
	Name       string `json:"name"`
	IsRequired bool   `json:"isRequired"`
	IsSecret   bool   `json:"isSecret"`
	Default    string `json:"default"`
}

// registryPageLimit / maxRegistryPages 全量同步分页；上限防止异常注册表让同步无止境。
const (
	registryPageLimit      = 100
	maxRegistryPages       = 100
	maxRegistrySearchBytes = 4 << 20
	maxRegistryItemBytes   = 2 << 20
	registryRequestTimeout = 15 * time.Second
)

// RegistrySearchPage 单页外部 MCP Registry 搜索结果（不返回不可靠总数，按游标翻页）。
type RegistrySearchPage struct {
	Entries    []protocol.RegistryEntry
	NextCursor string
}

// SearchPage 按关键词与游标向固定官方 MCP Registry 请求单页最新结果（version=latest, limit<=20）。
func (c *MCPMarketplaceClient) SearchPage(ctx context.Context, query, cursor string, limit int) (RegistrySearchPage, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return RegistrySearchPage{}, nil
	}
	runeLen := utf8.RuneCountInString(q)
	if runeLen < RegistrySearchMinRunes {
		return RegistrySearchPage{}, apperr.New(apperr.CodeInvalidInput, "search query must be at least 3 characters")
	}
	if runeLen > RegistrySearchMaxRunes {
		return RegistrySearchPage{}, apperr.New(apperr.CodeInvalidInput, "search query is too long")
	}
	cursor = strings.TrimSpace(cursor)
	if len(cursor) > RegistrySearchMaxCursorBytes {
		return RegistrySearchPage{}, apperr.New(apperr.CodeInvalidInput, "invalid pagination cursor")
	}
	if limit <= 0 || limit > RegistrySearchDefaultPageLimit {
		limit = RegistrySearchDefaultPageLimit
	}

	reqCtx, cancel := withBoundedTimeout(ctx, registryRequestTimeout)
	defer cancel()

	params := url.Values{
		"search":  {q},
		"version": {"latest"},
		"limit":   {strconv.Itoa(limit)},
	}
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	reqURL := strings.TrimRight(c.registryURL, "/") + "/servers?" + params.Encode()

	var resp struct {
		mcpRegistryResponse
		Metadata struct {
			NextCursor string `json:"nextCursor"`
		} `json:"metadata"`
	}
	if err := c.getBoundedJSON(reqCtx, reqURL, maxRegistrySearchBytes, &resp); err != nil {
		return RegistrySearchPage{}, err
	}

	seen := make(map[string]bool, len(resp.Servers))
	entries := make([]protocol.RegistryEntry, 0, len(resp.Servers))
	for _, s := range resp.Servers {
		if serverOfficialStatus(s.Meta) == "deleted" {
			continue
		}
		e, ok := registryEntry(s.Server)
		if !ok {
			continue
		}
		decorateBuiltinRegistryEntry(&e)
		if seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		entries = append(entries, e)
	}

	nextCursor := strings.TrimSpace(resp.Metadata.NextCursor)
	// 防止上游异常返回重复游标导致前端翻页死循环。
	if nextCursor == cursor {
		nextCursor = ""
	}
	return RegistrySearchPage{Entries: entries, NextCursor: nextCursor}, nil
}

// ResolveServerVersion 向固定官方 MCP Registry 按完整服务器名与版本精确复核单条记录。
func (c *MCPMarketplaceClient) ResolveServerVersion(ctx context.Context, serverName, version string) (protocol.RegistryEntry, error) {
	validatedName, err := ParseBuiltinMCPRegistryServerName(BuiltinMCPRegistryID + "/" + serverName)
	if err != nil {
		return protocol.RegistryEntry{}, err
	}
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "latest"
	}

	reqCtx, cancel := withBoundedTimeout(ctx, registryRequestTimeout)
	defer cancel()

	reqURL := strings.TrimRight(c.registryURL, "/") + "/servers/" + url.PathEscape(validatedName) + "/versions/" + url.PathEscape(ver)
	var raw mcpRegistryServer
	if err := c.getBoundedJSON(reqCtx, reqURL, maxRegistryItemBytes, &raw); err != nil {
		return protocol.RegistryEntry{}, err
	}
	if status := serverOfficialStatus(raw.Meta); status != "" && status != "active" {
		return protocol.RegistryEntry{}, apperr.New(apperr.CodeConflict, "MCP Registry server version is no longer active")
	}
	if raw.Server.Name != validatedName {
		return protocol.RegistryEntry{}, apperr.New(apperr.CodeConflict, "MCP Registry server identity mismatch")
	}
	e, ok := registryEntry(raw.Server)
	if !ok {
		return protocol.RegistryEntry{}, apperr.New(apperr.CodeInvalidInput, "MCP Registry server has no supported transport or package")
	}
	decorateBuiltinRegistryEntry(&e)
	return e, nil
}

func decorateBuiltinRegistryEntry(e *protocol.RegistryEntry) {
	e.ID = BuiltinMCPRegistryID + "/" + e.Name
	e.MarketplaceID = BuiltinMCPRegistryID
	e.TrustTier = int(types.TrustCommunity)
	e.BrowseKinds = []string{"connector"}
	e.SourcePin = RegistryEntryPin(*e)
}

func serverOfficialStatus(meta *mcpServerMeta) string {
	if meta == nil || meta.Official == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(meta.Official.Status))
}

func withBoundedTimeout(ctx context.Context, maxWait time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= maxWait {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, maxWait)
}

func parseRetryAfterSeconds(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return 0
	}
	if n > 300 {
		return 300
	}
	return n
}

func (c *MCPMarketplaceClient) getBoundedJSON(ctx context.Context, reqURL string, maxBytes int64, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return apperr.Wrap(apperr.CodeInvalidInput, "marketplace: registry request", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return apperr.Wrap(apperr.CodeTimeout, "marketplace: registry request timed out", err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return apperr.Wrap(apperr.CodeCancelled, "marketplace: registry request canceled", err)
		}
		return apperr.Wrap(apperr.CodeNetworkUnavailable, "marketplace: registry unreachable", err)
	}
	defer resp.Body.Close()

	if err := mapRegistryHTTPStatus(resp); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return apperr.Wrap(apperr.CodeTimeout, "marketplace: registry read timed out", err)
		}
		return apperr.Wrap(apperr.CodeNetworkUnavailable, "marketplace: registry read failed", err)
	}
	if int64(len(body)) > maxBytes {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: registry response exceeds size limit")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return apperr.Wrap(apperr.CodeInvalidInput, "marketplace: registry response invalid", err)
	}
	return nil
}

func mapRegistryHTTPStatus(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return apperr.New(apperr.CodeNotFound, "marketplace: server not found in MCP Registry")
	case http.StatusTooManyRequests:
		ae := apperr.New(apperr.CodeResourceExhausted, "marketplace: MCP Registry rate limited")
		if retryAfter := parseRetryAfterSeconds(resp.Header.Get("Retry-After")); retryAfter > 0 {
			return ae.WithRetryAfter(retryAfter)
		}
		return ae
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return apperr.New(apperr.CodeInvalidInput, "marketplace: invalid MCP Registry query")
	default:
		return apperr.New(apperr.CodeNetworkUnavailable, "marketplace: registry returned "+resp.Status)
	}
}

// ListRegistry 分页列出注册表中每个服务器的最新版本（catalog 同步用）。
func (c *MCPMarketplaceClient) ListRegistry(ctx context.Context, registryURL string) ([]protocol.RegistryEntry, error) {
	if registryURL == "" {
		registryURL = c.registryURL
	}
	var out []protocol.RegistryEntry
	cursor := ""
	for page := 0; page < maxRegistryPages; page++ {
		q := url.Values{"limit": {fmt.Sprint(registryPageLimit)}, "version": {"latest"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var resp struct {
			mcpRegistryResponse
			Metadata struct {
				NextCursor string `json:"nextCursor"`
			} `json:"metadata"`
		}
		if err := c.getJSON(ctx, registryURL+"/servers?"+q.Encode(), &resp); err != nil {
			return out, err
		}
		for _, s := range resp.Servers {
			if e, ok := registryEntry(s.Server); ok {
				out = append(out, e)
			}
		}
		if cursor = resp.Metadata.NextCursor; cursor == "" {
			return out, nil
		}
	}
	return out, nil
}

func (c *MCPMarketplaceClient) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return apperr.Wrap(apperr.CodeInvalidInput, "marketplace: registry request", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return apperr.Wrap(apperr.CodeNetworkUnavailable, "marketplace: registry", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return apperr.New(apperr.CodeNetworkUnavailable, "marketplace: registry returned "+resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v); err != nil {
		return apperr.Wrap(apperr.CodeInvalidInput, "marketplace: registry response", err)
	}
	return nil
}

// registryEntry server.json → 连接器目录条目：优先远程端点（无需本地运行时），否则取第一个
// 可在本机启动的包（npm→npx、pypi→uvx、oci→docker）。都不可用时不列出。
func registryEntry(s mcpServerDef) (protocol.RegistryEntry, bool) {
	e := protocol.RegistryEntry{ID: s.Name, Publisher: publisherFromName(s.Name), Type: "mcp",
		TrustTier: int(types.TrustCommunity), Name: s.Name, Description: s.Description, Homepage: s.Repository.URL,
		Version: s.Version, Timeout: 60}
	if len(s.Remotes) > 0 {
		e.Transport, e.URL = s.Remotes[0].Type, s.Remotes[0].URL
		return e, e.URL != ""
	}
	for _, p := range s.Packages {
		cmd, args, ok := packageCommand(p)
		if !ok {
			continue
		}
		e.Transport, e.Command, e.Args = "stdio", cmd, args
		if p.Transport.Type == "streamable-http" || p.Transport.Type == "sse" {
			e.Transport, e.URL = p.Transport.Type, p.Transport.URL
		}
		e.Env = map[string]string{}
		for _, env := range p.EnvironmentVariables {
			e.Env[env.Name] = env.Default
		}
		return e, true
	}
	return protocol.RegistryEntry{}, false
}

func packageCommand(p mcpPackageDef) (string, []string, bool) {
	var cmd string
	var args []string
	switch p.RegistryType {
	case "npm":
		cmd, args = "npx", []string{"-y", withVersion(p.Identifier, "@", p.Version)}
	case "pypi":
		cmd, args = "uvx", []string{withVersion(p.Identifier, "==", p.Version)}
	case "oci":
		cmd, args = "docker", []string{"run", "-i", "--rm", withVersion(p.Identifier, ":", p.Version)}
	default:
		return "", nil, false
	}
	for _, a := range p.PackageArguments {
		v := firstNonEmpty(a.Value, a.Default)
		if a.Type == "named" && a.Name != "" {
			args = append(args, a.Name)
		}
		if v != "" {
			args = append(args, v)
		}
	}
	return cmd, args, true
}

func withVersion(id, sep, version string) string {
	if version == "" || version == "latest" {
		return id
	}
	return id + sep + version
}
