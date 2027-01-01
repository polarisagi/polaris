package marketplace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

// 内置官方 MCP Registry 身份单一事实源（对应 configs/extensions/marketplaces.yaml）。
// 目录过滤、同步跳过、按需搜索与安装复核均通过本文件判定，避免散落硬编码或仅凭名称/type=mcp 误判。
const (
	BuiltinMCPRegistryID           = "modelcontextprotocol/registry"
	BuiltinMCPRegistryURL          = "https://registry.modelcontextprotocol.io/v0.1"
	RegistrySearchMinRunes         = 3
	RegistrySearchMaxRunes         = 200
	RegistrySearchMaxCursorBytes   = 1024
	RegistrySearchDefaultPageLimit = 20
)

// ErrBuiltinRegistrySearchOnly 标识内置 MCP Registry 仅支持按需搜索，拒绝全量 ListRegistry 同步。
var ErrBuiltinRegistrySearchOnly = apperr.NewSentinel(apperr.CodeInvalidInput, "builtin MCP Registry is search-only; full catalog sync is disabled")

func normalizeRegistryBaseURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// IsBuiltinMCPRegistry 严格核对内置标记、市场 ID、类型与可信地址；测试假名或用户自建源不自动获得内置身份。
func IsBuiltinMCPRegistry(mp protocol.Marketplace) bool {
	return mp.IsBuiltin == 1 &&
		mp.ID == BuiltinMCPRegistryID &&
		mp.Type == "mcp" &&
		normalizeRegistryBaseURL(mp.RepoURL) == BuiltinMCPRegistryURL
}

// IsBuiltinMCPRegistryCatalogID 判断 catalog_id 是否落在内置 MCP Registry 命名空间内。
func IsBuiltinMCPRegistryCatalogID(catalogID string) bool {
	return strings.HasPrefix(catalogID, BuiltinMCPRegistryID+"/")
}

// ParseBuiltinMCPRegistryServerName 从 `<BuiltinMCPRegistryID>/<serverName>` 提取并校验服务器全名。
// 保留名称中的斜杠（如 io.github.org/server），拒绝路径穿越、控制字符与查询串注入。
func ParseBuiltinMCPRegistryServerName(catalogID string) (string, error) {
	if !IsBuiltinMCPRegistryCatalogID(catalogID) {
		return "", apperr.New(apperr.CodeInvalidInput, "marketplace: catalog_id does not belong to builtin MCP Registry")
	}
	name := strings.TrimPrefix(catalogID, BuiltinMCPRegistryID+"/")
	if name == "" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return "", apperr.New(apperr.CodeInvalidInput, "marketplace: invalid MCP Registry server name")
	}
	if strings.ContainsAny(name, "?#\\") {
		return "", apperr.New(apperr.CodeInvalidInput, "marketplace: illegal characters in MCP Registry server name")
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", apperr.New(apperr.CodeInvalidInput, "marketplace: whitespace or control char in MCP Registry server name")
		}
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", apperr.New(apperr.CodeInvalidInput, "marketplace: invalid path segment in MCP Registry server name")
		}
	}
	return name, nil
}

// RegistryEntryPin 计算外部 MCP Registry 条目关键安装字段的内容指纹。
// 搜索展示时下发给前端，安装时由服务端重新查询固定源并比对，确保所见与所装一致。
func RegistryEntryPin(entry protocol.RegistryEntry) string {
	type envKV struct {
		K string `json:"k"`
		V string `json:"v"`
	}
	envKeys := make([]string, 0, len(entry.Env))
	for k := range entry.Env {
		envKeys = append(envKeys, k)
	}
	slices.Sort(envKeys)
	envPairs := make([]envKV, 0, len(envKeys))
	for _, k := range envKeys {
		envPairs = append(envPairs, envKV{K: k, V: entry.Env[k]})
	}
	canonical := struct {
		Name      string   `json:"name"`
		Version   string   `json:"version"`
		Transport string   `json:"transport"`
		URL       string   `json:"url"`
		Command   string   `json:"command"`
		Args      []string `json:"args"`
		Env       []envKV  `json:"env"`
	}{
		Name:      entry.Name,
		Version:   entry.Version,
		Transport: entry.Transport,
		URL:       entry.URL,
		Command:   entry.Command,
		Args:      entry.Args,
		Env:       envPairs,
	}
	data, _ := json.Marshal(canonical)
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
