package mcp

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/polarisagi/polaris/internal/extension/pluginspec"
)

func TestUpstreamConfigAndDiscovery(t *testing.T) {
	template := func() MCPClientConfig {
		return MCPClientConfig{Transport: MCPStreamableHTTP, URL: "https://example.org/mcp?company_from=${user_config.company_code}&source=registry", Headers: map[string]string{"WyHeader": "mcp_token=${user_config.token}", "Authorization": "Bearer ${user_config.token}"}, Env: map[string]string{"OPTIONAL": "${user_config.optional}"}}
	}
	vars := pluginspec.Vars{UserConfig: map[string]string{"company_code": "a+b&x=中文", "token": "secret+&"}}
	cfg, err := expandUpstreamConfig(template(), vars)
	require.NoError(t, err)
	require.Equal(t, "https://example.org/mcp?company_from=a%2Bb%26x%3D%E4%B8%AD%E6%96%87&source=registry", cfg.URL)
	require.Empty(t, cfg.Env)
	status := 200
	srv := newScripted(func(method string, _ map[string]any, h http.Header) (int, http.Header, string) {
		require.Equal(t, "Bearer secret+&", h.Get("Authorization"))
		require.Equal(t, "mcp_token=secret+&", h.Get("WyHeader"))
		if status != 200 {
			return status, nil, "secret+&"
		}
		if method == "server/discover" {
			return 200, nil, `{"result":{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}}`
		}
		require.Equal(t, "tools/list", method)
		return 200, nil, `{"result":{"resultType":"complete","tools":[{"name":"read","inputSchema":{"type":"object"}}]}}`
	})
	c := NewMCPClient(cfg, testSafeHTTP(srv))
	defer c.Close()
	require.NoError(t, c.Initialize(t.Context()))
	tools, err := c.ListTools(t.Context())
	require.NoError(t, err)
	require.Len(t, tools, 1)
	for _, code := range []int{401, 403, 500} {
		status = code
		_, err = c.ListTools(t.Context())
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret+&")
	}
	vars.UserConfig["token"] = "test\r\nInjected: test"
	_, err = expandUpstreamConfig(template(), vars)
	require.Error(t, err)
}
