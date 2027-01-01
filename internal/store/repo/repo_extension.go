package repo

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/polarisagi/polaris/pkg/apperr"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/types"
)

// SQLiteExtensionRepository 实现 protocol.ExtensionRepository。
// 操作 extension_instances, extension_catalog, mcp_servers 表。
// @arch: docs/arch/M02-Storage-Fabric.md
type SQLiteExtensionRepository struct {
	db *sql.DB
}

var _ protocol.ExtensionRepository = (*SQLiteExtensionRepository)(nil)

func NewSQLiteExtensionRepository(db *sql.DB) *SQLiteExtensionRepository {
	return &SQLiteExtensionRepository{db: db}
}

// --- extension_instances ---

func (r *SQLiteExtensionRepository) UpsertInstance(ctx context.Context, row types.ExtInstanceRow) error {
	// 调用方未给时间戳时显式传 "" 会绕过 DDL DEFAULT，使 created_at 恒为空；
	// 卸载幂等键以 created_at 标识安装代次，空串会让不同实例/代次撞键。
	now := time.Now().UTC().Format(time.RFC3339)
	if row.CreatedAt == "" {
		row.CreatedAt = now
	}
	if row.UpdatedAt == "" {
		row.UpdatedAt = now
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO extension_instances(id, ext_type, origin, catalog_id, name, installed_version, publisher, trust_tier, runtime_id, install_path, config, status, error_msg, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
		ext_type=excluded.ext_type, origin=excluded.origin, catalog_id=excluded.catalog_id, name=excluded.name, installed_version=excluded.installed_version, publisher=excluded.publisher, trust_tier=excluded.trust_tier, runtime_id=excluded.runtime_id, install_path=excluded.install_path, config=excluded.config, status=excluded.status, error_msg=excluded.error_msg, updated_at=excluded.updated_at`,
		row.ID, row.ExtType, row.Origin, row.CatalogID, row.Name, row.InstalledVersion, row.Publisher, row.TrustTier, row.RuntimeID, row.InstallPath, row.Config, row.Status, row.ErrorMsg, row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpsertInstance", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) GetInstance(ctx context.Context, id string) (*types.ExtInstanceRow, error) {
	var row types.ExtInstanceRow
	err := r.db.QueryRowContext(ctx,
		`SELECT id, ext_type, origin, catalog_id, name, installed_version, publisher, trust_tier, runtime_id, install_path, config, status, COALESCE(error_msg, ''), created_at, updated_at
		FROM extension_instances WHERE id=?`, id).Scan(
		&row.ID, &row.ExtType, &row.Origin, &row.CatalogID, &row.Name, &row.InstalledVersion, &row.Publisher, &row.TrustTier, &row.RuntimeID, &row.InstallPath, &row.Config, &row.Status, &row.ErrorMsg, &row.CreatedAt, &row.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetInstance", err)
	}
	return &row, nil
}

func (r *SQLiteExtensionRepository) UpdateInstanceStatus(ctx context.Context, id, status, errorMsg string) error {
	// error_msg 为 NOT NULL（020 DDL）：成功态写空串而非 NULL——此前写 NULL 使真实库上
	// 每次安装成功回写 installed 都违反约束，实例永远卡在 installing。
	_, err := r.db.ExecContext(ctx,
		`UPDATE extension_instances SET status=?, error_msg=?, updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id=?`,
		status, errorMsg, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpdateInstanceStatus", err)
	}
	return nil
}

// UpdateInstanceInstalledVersion 升级成功后回写版本号并置为 installed。
// 2026-08-08 新增：gateway/server/plugin/manage_upgrade.go 此前直接 DB.ExecContext
// 写 extension_instances，违反 inv_NoRawDBExecWriteInGateway（该规则因扫描根仍指向
// 已不存在的 pkg/gateway 而从未真正运行过）。
func (r *SQLiteExtensionRepository) UpdateInstanceInstalledVersion(ctx context.Context, id, version string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE extension_instances SET installed_version=?, status='installed', updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id=?`,
		version, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpdateInstanceInstalledVersion", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) UpdateInstanceInstallPath(ctx context.Context, id, installPath string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE extension_instances SET install_path=?, updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id=?`,
		installPath, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpdateInstanceInstallPath", err)
	}
	return nil
}

// UpdateInstanceRuntimeID 回写运行时表主键（mcp_servers.id / skills.name / plugins.id）。
// 此前 Manager.UpdateInstance 丢弃 RuntimeID，runtime_id 列恒为空，卸载清理无法按其定位。
func (r *SQLiteExtensionRepository) UpdateInstanceRuntimeID(ctx context.Context, id, runtimeID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE extension_instances SET runtime_id=?, updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id=?`,
		runtimeID, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpdateInstanceRuntimeID", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) ListInstances(ctx context.Context) ([]types.ExtInstanceRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, ext_type, origin, catalog_id, name, installed_version, publisher, trust_tier, runtime_id, install_path, config, status, COALESCE(error_msg, ''), created_at, updated_at
		FROM extension_instances ORDER BY created_at DESC`)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListInstances", err)
	}
	defer rows.Close()

	var result []types.ExtInstanceRow
	for rows.Next() {
		var row types.ExtInstanceRow
		if err := rows.Scan(&row.ID, &row.ExtType, &row.Origin, &row.CatalogID, &row.Name, &row.InstalledVersion, &row.Publisher, &row.TrustTier, &row.RuntimeID, &row.InstallPath, &row.Config, &row.Status, &row.ErrorMsg, &row.CreatedAt, &row.UpdatedAt); err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListInstances scan", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListInstances rows", err)
	}
	return result, nil
}

func (r *SQLiteExtensionRepository) DeleteInstance(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM extension_instances WHERE id=?`, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.DeleteInstance", err)
	}
	return nil
}

// --- extension_catalog ---

func (r *SQLiteExtensionRepository) GetCatalogEntry(ctx context.Context, id string) (*types.ExtCatalogRow, error) {
	var row types.ExtCatalogRow
	err := r.db.QueryRowContext(ctx,
		`SELECT id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload, updated_at
		FROM extension_catalog WHERE id=?`, id).Scan(
		&row.ID, &row.MarketplaceID, &row.Type, &row.Name, &row.Description, &row.Publisher, &row.TrustTier, &row.URL, &row.Version, &row.Payload, &row.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetCatalogEntry", err)
	}
	return &row, nil
}

func (r *SQLiteExtensionRepository) SearchCatalog(ctx context.Context, query string, limit int) ([]types.ExtCatalogRow, error) {
	pattern := "%" + query + "%"
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload, updated_at
		FROM extension_catalog WHERE name LIKE ? OR description LIKE ? LIMIT ?`, pattern, pattern, limit)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.SearchCatalog", err)
	}
	defer rows.Close()

	var result []types.ExtCatalogRow
	for rows.Next() {
		var row types.ExtCatalogRow
		if err := rows.Scan(&row.ID, &row.MarketplaceID, &row.Type, &row.Name, &row.Description, &row.Publisher, &row.TrustTier, &row.URL, &row.Version, &row.Payload, &row.UpdatedAt); err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.SearchCatalog scan", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.SearchCatalog rows", err)
	}
	return result, nil
}

func (r *SQLiteExtensionRepository) ListCatalogByIDs(ctx context.Context, ids []string) ([]types.ExtCatalogRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf(`SELECT id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload, updated_at
		FROM extension_catalog WHERE id IN (%s)`, strings.Join(placeholders, ","))

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListCatalogByIDs", err)
	}
	defer rows.Close()

	var result []types.ExtCatalogRow
	for rows.Next() {
		var row types.ExtCatalogRow
		if err := rows.Scan(&row.ID, &row.MarketplaceID, &row.Type, &row.Name, &row.Description, &row.Publisher, &row.TrustTier, &row.URL, &row.Version, &row.Payload, &row.UpdatedAt); err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListCatalogByIDs scan", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListCatalogByIDs rows", err)
	}
	return result, nil
}

func (r *SQLiteExtensionRepository) ReplaceMarketplaceCatalog(ctx context.Context, marketplaceID string, entries []types.ExtCatalogRow) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, apperr.Wrap(apperr.CodeInternal, "db error", err)
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx, "DELETE FROM extension_catalog WHERE marketplace_id = ?", marketplaceID); err != nil {
		return 0, apperr.Wrap(apperr.CodeInternal, "db error", err)
	}

	syncedCount := 0
	for _, e := range entries {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO extension_catalog(id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload) 
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			e.ID, marketplaceID, e.Type, e.Name, e.Description, e.Publisher, e.TrustTier, e.URL, e.Version, e.Payload); err != nil {
			return 0, apperr.Wrap(apperr.CodeInternal, "db error", err)
		}
		syncedCount++
	}

	if err := tx.Commit(); err != nil {
		return 0, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ReplaceMarketplaceCatalog commit", err)
	}
	return syncedCount, nil
}

// UpsertCatalogEntry 单条写入或更新目录条目，保留同市场其余已持久条目不被覆盖。
func (r *SQLiteExtensionRepository) UpsertCatalogEntry(ctx context.Context, row types.ExtCatalogRow) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO extension_catalog(id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
		marketplace_id=excluded.marketplace_id, type=excluded.type, name=excluded.name, description=excluded.description,
		publisher=excluded.publisher, trust_tier=excluded.trust_tier, url=excluded.url, version=excluded.version,
		payload=excluded.payload, updated_at=excluded.updated_at`,
		row.ID, row.MarketplaceID, row.Type, row.Name, row.Description, row.Publisher, row.TrustTier, row.URL, row.Version, row.Payload, now)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpsertCatalogEntry", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) DeleteOrphanCatalogEntries(ctx context.Context, activeMarketplaceIDs []any) error {
	if len(activeMarketplaceIDs) > 0 {
		queryMarks := ""
		for i := range activeMarketplaceIDs {
			if i > 0 {
				queryMarks += ","
			}
			queryMarks += "?"
		}
		delOrphanQuery := "DELETE FROM extension_catalog WHERE marketplace_id != 'builtin' AND marketplace_id NOT IN (" + queryMarks + ")"
		_, err := r.db.ExecContext(ctx, delOrphanQuery, activeMarketplaceIDs...)
		if err != nil {
			return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.DeleteOrphanCatalogEntries", err)
		}
		return nil
	}
	_, err := r.db.ExecContext(ctx, "DELETE FROM extension_catalog WHERE marketplace_id != 'builtin'")
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "db error", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) SeedMarketplace(ctx context.Context, row protocol.Marketplace) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO plugin_marketplaces(id, name, type, publisher, repo_url, description, is_builtin, trust_tier, enabled, sort_order, created_at)
					VALUES(?,?,?,?,?,?,1,?,1,?,?)
					ON CONFLICT(id) DO UPDATE SET repo_url=excluded.repo_url
					WHERE plugin_marketplaces.is_builtin=1 AND plugin_marketplaces.repo_url<>excluded.repo_url`,
		row.ID, row.Name, row.Type, row.Publisher, row.RepoURL, row.Description, row.TrustTier, row.SortOrder, row.CreatedAt)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "db error", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) CreateMarketplace(ctx context.Context, row protocol.Marketplace) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO plugin_marketplaces
		 (id, name, type, publisher, repo_url, description, is_builtin, trust_tier, enabled, sort_order, created_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		row.ID, row.Name, row.Type, row.Publisher, row.RepoURL,
		row.Description, row.IsBuiltin, row.TrustTier, row.Enabled, row.SortOrder, row.CreatedAt)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.CreateMarketplace", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) UpdateMarketplace(ctx context.Context, id string, row protocol.Marketplace) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE plugin_marketplaces SET name=?, type=?, publisher=?, repo_url=?, description=?, trust_tier=?, enabled=?, sort_order=? WHERE id=? AND is_builtin=0`,
		row.Name, row.Type, row.Publisher, row.RepoURL, row.Description, row.TrustTier, row.Enabled, row.SortOrder, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpdateMarketplace", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) UpdateMarketplaceSortOrder(ctx context.Context, id string, sortOrder int) error {
	_, err := r.db.ExecContext(ctx, `UPDATE plugin_marketplaces SET sort_order=? WHERE id=?`, sortOrder, id)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpdateMarketplaceSortOrder", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) DeleteMarketplace(ctx context.Context, id string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM plugin_marketplaces WHERE id=? AND is_builtin=0`, id)
	if err != nil {
		return false, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.DeleteMarketplace", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLiteExtensionRepository) GetMaxMarketplaceSortOrder(ctx context.Context) (int, error) {
	var maxOrder int
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order), 90) FROM plugin_marketplaces`).Scan(&maxOrder)
	if err != nil {
		return 90, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetMaxMarketplaceSortOrder", err)
	}
	return maxOrder, nil
}

func (r *SQLiteExtensionRepository) SeedCatalogEntry(ctx context.Context, row types.ExtCatalogRow) error {
	_, err := r.db.ExecContext(ctx, `INSERT OR IGNORE INTO extension_catalog(id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload)
					VALUES(?,?,?,?,?,?,?,?,?,?)`,
		row.ID, row.MarketplaceID, row.Type, row.Name, row.Description, row.Publisher, row.TrustTier, row.URL, row.Version, row.Payload)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, "db error", err)
	}
	return nil
}

// mcp_servers 表操作 + 卸载清理见 repo_extension_mcp.go（R7 拆分）。
// plugins 表操作见 repo_extension_plugins.go（R7 拆分）。

// FindCatalogPluginByMarketplace 按市场清单 name + 插件名定位目录条目（依赖解析用；不存在返回 nil）。
func (r *SQLiteExtensionRepository) FindCatalogPluginByMarketplace(ctx context.Context, marketplaceName, pluginName string) (*types.ExtCatalogRow, error) {
	var row types.ExtCatalogRow
	err := r.db.QueryRowContext(ctx,
		`SELECT id, marketplace_id, type, name, description, publisher, trust_tier, url, version, payload, updated_at
		FROM extension_catalog WHERE type='plugin' AND name=? AND json_extract(payload, '$.marketplace_name')=? LIMIT 1`,
		pluginName, marketplaceName).Scan(
		&row.ID, &row.MarketplaceID, &row.Type, &row.Name, &row.Description, &row.Publisher, &row.TrustTier, &row.URL, &row.Version, &row.Payload, &row.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.FindCatalogPluginByMarketplace", err)
	}
	return &row, nil
}

// GetMarketplace 按 ID 读取市场配置（不存在返回 nil）。
func (r *SQLiteExtensionRepository) GetMarketplace(ctx context.Context, id string) (*protocol.Marketplace, error) {
	var m protocol.Marketplace
	err := r.db.QueryRowContext(ctx, `SELECT id, name, type, publisher, repo_url, description, is_builtin, trust_tier, enabled, sort_order, created_at
		FROM plugin_marketplaces WHERE id=?`, id).Scan(&m.ID, &m.Name, &m.Type, &m.Publisher, &m.RepoURL, &m.Description,
		&m.IsBuiltin, &m.TrustTier, &m.Enabled, &m.SortOrder, &m.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetMarketplace", err)
	}
	return &m, nil
}
