package plugin

import (
	"context"

	"github.com/polarisagi/polaris/internal/extension/marketplace"
	"github.com/polarisagi/polaris/internal/protocol"
)

// 本文件声明 plugin 包对外部模块的消费端接口（Consumer-side Interfaces）。
// 方法集以 plugin/catalog.go + plugin/manage.go 实际调用点为准。
//
// @consumer: plugin/handler.go（字段类型），plugin/catalog.go, plugin/manage.go
// @producer: 具体实现由 gateway/server.go 注入

// MCPManager plugin 包对 MCP 管理器的消费端接口（仅 plugin 实际调用的方法）。
// 实现：extension/mcp.MCPManager
type MCPManager interface {
	// ListServers 返回所有 MCP 服务器状态（plugin 管理页面展示用）。
	ListServers() []protocol.MCPServerInfo
	// Remove 注销一个 MCP 服务器（plugin 卸载时触发）。
	Remove(serverID string)
}

// PluginGenerator plugin 包对 LLM 驱动插件自动生成器的消费端接口。
// 实现：extension/plugin.PluginCreator
type PluginGenerator interface {
	// GeneratePlugin 依据自然语言 intent 调用 LLM 生成 MCP 插件代码，返回生成目录。
	GeneratePlugin(ctx context.Context, intent string, trustTier int) (string, error)
}

// ExtensionInstaller plugin 包对扩展安装管理器的消费端接口。
// 实现：extension/marketplace.Manager
type ExtensionInstaller interface {
	// Authorize 校验当前主体是否有权安装该扩展。
	Authorize(ctx context.Context, req protocol.ExtensionInstallRequest) error
	// AuthorizeAction 校验任意动作权限（如 "plugin:manage"）。
	AuthorizeAction(ctx context.Context, principal string, action string, target any) error
	// InstallExtension 执行扩展安装流程。
	InstallExtension(ctx context.Context, req protocol.ExtensionInstallRequest) error
	// CompleteInstall 文件就位后执行运行时绑定（唯一的插件/技能/连接器解析与注册实现在 extension 层）。
	CompleteInstall(ctx context.Context, req protocol.ExtensionInstallRequest, dir string) error
	// UninstallExtension 卸载指定扩展（级联清理）。
	UninstallExtension(ctx context.Context, catalogID string) error
	// UpdateInstance 更新扩展实例元数据（状态/错误信息）。
	UpdateInstance(ctx context.Context, id string, upd marketplace.InstanceUpdate) error
}

// BuiltinRegistryClient 内置官方 MCP Registry 按需搜索与安装前复核的消费端接口。
// 实现：marketplace.MCPMarketplaceClient / marketplace.CatalogSync
type BuiltinRegistryClient interface {
	SearchPage(ctx context.Context, query, cursor string, limit int) (marketplace.RegistrySearchPage, error)
	ResolveServerVersion(ctx context.Context, serverName, version string) (protocol.RegistryEntry, error)
}
