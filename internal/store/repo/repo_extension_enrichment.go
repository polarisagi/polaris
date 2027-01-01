package repo

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// --- extension_user_classifications / enrichment policies & drafts (ADR-0123 2027-01-01 复核) ---

func (r *SQLiteExtensionRepository) UpsertUserClassification(ctx context.Context, row types.ExtUserClassificationRow) error {
	if _, err := r.db.ExecContext(ctx, userClsUpsertSQL,
		row.PrincipalID, row.SourceKey, row.SourceFP, row.CatalogID, row.Topics, row.Departments, row.Industries, row.Life,
		row.Cleared, row.NameZh, row.SummaryZh, row.SummaryEn, row.Origin, row.PreviousJSON,
	); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpsertUserClassification", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) GetUserClassification(ctx context.Context, principalID, catalogID string) (*types.ExtUserClassificationRow, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT principal_id, source_key, source_fp, catalog_id, topics, departments, industries, life,
			cleared, name_zh, summary_zh, summary_en, origin, previous_json, updated_at
		FROM extension_user_classifications WHERE principal_id=? AND catalog_id=?`,
		principalID, catalogID)
	var out types.ExtUserClassificationRow
	err := row.Scan(
		&out.PrincipalID, &out.SourceKey, &out.SourceFP, &out.CatalogID, &out.Topics, &out.Departments, &out.Industries, &out.Life,
		&out.Cleared, &out.NameZh, &out.SummaryZh, &out.SummaryEn, &out.Origin, &out.PreviousJSON, &out.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetUserClassification", err)
	}
	return &out, nil
}

func (r *SQLiteExtensionRepository) ListUserClassifications(ctx context.Context, principalID string) (map[string]types.ExtUserClassificationRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT principal_id, source_key, source_fp, catalog_id, topics, departments, industries, life,
			cleared, name_zh, summary_zh, summary_en, origin, previous_json, updated_at
		FROM extension_user_classifications WHERE principal_id=?`, principalID)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListUserClassifications", err)
	}
	defer rows.Close()
	out := map[string]types.ExtUserClassificationRow{}
	for rows.Next() {
		var c types.ExtUserClassificationRow
		if err := rows.Scan(
			&c.PrincipalID, &c.SourceKey, &c.SourceFP, &c.CatalogID, &c.Topics, &c.Departments, &c.Industries, &c.Life,
			&c.Cleared, &c.NameZh, &c.SummaryZh, &c.SummaryEn, &c.Origin, &c.PreviousJSON, &c.UpdatedAt,
		); err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListUserClassifications scan", err)
		}
		out[c.CatalogID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListUserClassifications rows", err)
	}
	return out, nil
}

func (r *SQLiteExtensionRepository) DeleteUserClassification(ctx context.Context, principalID, catalogID string) error {
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM extension_user_classifications WHERE principal_id=? AND catalog_id=?`,
		principalID, catalogID); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.DeleteUserClassification", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) UpsertEnrichmentPolicy(ctx context.Context, row types.ExtEnrichmentPolicyRow) error {
	const q = `INSERT INTO extension_enrichment_policies(
		principal_id, source_key, enabled, auto_draft_enabled, allow_private_outbound,
		consent_model, consent_scope, consent_at, updated_at
	) VALUES(?,?,?,?,?,?,?,?,strftime('%Y-%m-%dT%H:%M:%SZ','now'))
	ON CONFLICT(principal_id, source_key) DO UPDATE SET
		enabled=excluded.enabled,
		auto_draft_enabled=excluded.auto_draft_enabled,
		allow_private_outbound=excluded.allow_private_outbound,
		consent_model=excluded.consent_model,
		consent_scope=excluded.consent_scope,
		consent_at=excluded.consent_at,
		updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')`
	if _, err := r.db.ExecContext(ctx, q,
		row.PrincipalID, row.SourceKey, row.Enabled, row.AutoDraftEnabled, row.AllowPrivateOutbound,
		row.ConsentModel, row.ConsentScope, row.ConsentAt,
	); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.UpsertEnrichmentPolicy", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) GetEnrichmentPolicy(ctx context.Context, principalID, sourceKey string) (*types.ExtEnrichmentPolicyRow, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT principal_id, source_key, enabled, auto_draft_enabled, allow_private_outbound,
			consent_model, consent_scope, consent_at, updated_at
		FROM extension_enrichment_policies WHERE principal_id=? AND source_key=?`,
		principalID, sourceKey)
	var out types.ExtEnrichmentPolicyRow
	err := row.Scan(
		&out.PrincipalID, &out.SourceKey, &out.Enabled, &out.AutoDraftEnabled, &out.AllowPrivateOutbound,
		&out.ConsentModel, &out.ConsentScope, &out.ConsentAt, &out.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetEnrichmentPolicy", err)
	}
	return &out, nil
}

const enrichmentDraftCols = `draft_id, principal_id, source_key, instance_key, catalog_id, source_revision, content_hash,
	taxonomy_version, prompt_version, mode, status, source_kind, model_id,
	suggested_topics, suggested_departments, suggested_industries, suggested_life,
	suggested_name_zh, suggested_summary_zh, suggested_doc_zh, rationale, confidence,
	error_code, attempts, created_at, updated_at`

func scanDraftRow(sc rowScanner) (*types.ExtEnrichmentDraftRow, error) {
	var d types.ExtEnrichmentDraftRow
	if err := sc.Scan(
		&d.DraftID, &d.PrincipalID, &d.SourceKey, &d.InstanceKey, &d.CatalogID, &d.SourceRevision, &d.ContentHash,
		&d.TaxonomyVersion, &d.PromptVersion, &d.Mode, &d.Status, &d.SourceKind, &d.ModelID,
		&d.SuggestedTopics, &d.SuggestedDepartments, &d.SuggestedIndustries, &d.SuggestedLife,
		&d.SuggestedNameZh, &d.SuggestedSummaryZh, &d.SuggestedDocZh, &d.Rationale, &d.Confidence,
		&d.ErrorCode, &d.Attempts, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return nil, err //nolint:wrapcheck // 调用方按 ErrNoRows 判断并包装
	}
	return &d, nil
}

const draftDedupWhere = `principal_id=? AND source_key=? AND instance_key=? AND catalog_id=? AND source_revision=? AND content_hash=? AND taxonomy_version=? AND prompt_version=?`

// ClaimEnrichmentDraft 在单事务内完成「查同键最新一轮 → 复用或新建」。
// 在途唯一性由部分唯一索引 idx_ext_enrich_dedup 兜底：并发插入撞键时回读在途行返回，绝不改写既有 draft_id。
func (r *SQLiteExtensionRepository) ClaimEnrichmentDraft(ctx context.Context, row types.ExtEnrichmentDraftRow, force bool) (*types.ExtEnrichmentDraftRow, bool, error) {
	const op = "SQLiteExtensionRepository.ClaimEnrichmentDraft"
	for attempt := 0; attempt < 3; attempt++ {
		got, created, err := r.claimEnrichmentDraftOnce(ctx, row, force)
		if err == nil {
			return got, created, nil
		}
		if !strings.Contains(err.Error(), "UNIQUE") { // 并发撞在途唯一索引：重读即可拿到在途行
			return nil, false, apperr.Wrap(apperr.CodeInternal, op, err)
		}
	}
	return nil, false, apperr.New(apperr.CodeInternal, op+": claim contention")
}

func (r *SQLiteExtensionRepository) claimEnrichmentDraftOnce(ctx context.Context, row types.ExtEnrichmentDraftRow, force bool) (*types.ExtEnrichmentDraftRow, bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err //nolint:wrapcheck // 上层统一包装
	}
	defer tx.Rollback() //nolint:errcheck // 提交后为 no-op
	latest, err := scanDraftRow(tx.QueryRowContext(ctx,
		`SELECT `+enrichmentDraftCols+` FROM extension_enrichment_drafts WHERE `+draftDedupWhere+`
		ORDER BY created_at DESC, rowid DESC LIMIT 1`,
		row.PrincipalID, row.SourceKey, row.InstanceKey, row.CatalogID, row.SourceRevision, row.ContentHash, row.TaxonomyVersion, row.PromptVersion))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if latest != nil {
		if row.Mode == "auto_draft" {
			return latest, false, nil // 自动触发同内容只做一轮，失败/取消/拒绝后也不自动重试
		}
		switch latest.Status {
		case "queued", "running":
			return latest, false, nil
		case "ready", "adopted":
			if !force {
				return latest, false, nil
			}
		}
		row.Attempts = latest.Attempts + 1
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO extension_enrichment_drafts(`+enrichmentDraftCols+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,strftime('%Y-%m-%dT%H:%M:%SZ','now'),strftime('%Y-%m-%dT%H:%M:%SZ','now'))`,
		row.DraftID, row.PrincipalID, row.SourceKey, row.InstanceKey, row.CatalogID, row.SourceRevision, row.ContentHash,
		row.TaxonomyVersion, row.PromptVersion, row.Mode, row.Status, row.SourceKind, row.ModelID,
		row.SuggestedTopics, row.SuggestedDepartments, row.SuggestedIndustries, row.SuggestedLife,
		row.SuggestedNameZh, row.SuggestedSummaryZh, row.SuggestedDocZh, row.Rationale, row.Confidence,
		row.ErrorCode, row.Attempts); err != nil {
		return nil, false, err //nolint:wrapcheck // 上层按 UNIQUE 判断重试
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err //nolint:wrapcheck // 上层统一包装
	}
	created, err := r.GetEnrichmentDraft(ctx, row.DraftID)
	if err != nil || created == nil {
		return nil, false, apperr.New(apperr.CodeInternal, "claim: read back inserted draft")
	}
	return created, true, nil
}

func (r *SQLiteExtensionRepository) GetEnrichmentDraft(ctx context.Context, draftID string) (*types.ExtEnrichmentDraftRow, error) {
	out, err := scanDraftRow(r.db.QueryRowContext(ctx,
		`SELECT `+enrichmentDraftCols+` FROM extension_enrichment_drafts WHERE draft_id=?`, draftID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetEnrichmentDraft", err)
	}
	return out, nil
}

func (r *SQLiteExtensionRepository) ListEnrichmentDraftsByCatalog(ctx context.Context, principalID, catalogID string, limit int) ([]types.ExtEnrichmentDraftRow, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+enrichmentDraftCols+` FROM extension_enrichment_drafts
		WHERE principal_id=? AND catalog_id=?
		ORDER BY created_at DESC, rowid DESC LIMIT ?`, principalID, catalogID, limit)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListEnrichmentDraftsByCatalog", err)
	}
	defer rows.Close()
	var list []types.ExtEnrichmentDraftRow
	for rows.Next() {
		d, err := scanDraftRow(rows)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListEnrichmentDraftsByCatalog scan", err)
		}
		list = append(list, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.ListEnrichmentDraftsByCatalog rows", err)
	}
	return list, nil
}

func sqlPlaceholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func (r *SQLiteExtensionRepository) TransitionEnrichmentDraft(ctx context.Context, row types.ExtEnrichmentDraftRow, from ...string) (bool, error) {
	if len(from) == 0 {
		return false, apperr.New(apperr.CodeInvalidInput, "TransitionEnrichmentDraft: from status required")
	}
	args := []any{
		row.Status, row.SourceKind, row.ModelID,
		row.SuggestedTopics, row.SuggestedDepartments, row.SuggestedIndustries, row.SuggestedLife,
		row.SuggestedNameZh, row.SuggestedSummaryZh, row.SuggestedDocZh, row.Rationale, row.Confidence,
		row.ErrorCode, row.Attempts, row.DraftID,
	}
	for _, f := range from {
		args = append(args, f)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE extension_enrichment_drafts SET
			status=?, source_kind=?, model_id=?,
			suggested_topics=?, suggested_departments=?, suggested_industries=?, suggested_life=?,
			suggested_name_zh=?, suggested_summary_zh=?, suggested_doc_zh=?, rationale=?, confidence=?,
			error_code=?, attempts=?, updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE draft_id=? AND status IN (`+sqlPlaceholders(len(from))+`)`, args...)
	if err != nil {
		return false, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.TransitionEnrichmentDraft", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.TransitionEnrichmentDraft rows", err)
	}
	return n > 0, nil
}

func (r *SQLiteExtensionRepository) ExpireStaleEnrichmentDrafts(ctx context.Context, principalID, catalogID, keepContentHash string) ([]string, error) {
	const op = "SQLiteExtensionRepository.ExpireStaleEnrichmentDrafts"
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, op, err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后为 no-op
	const where = `principal_id=? AND catalog_id=? AND content_hash!=? AND status IN ('queued','running','ready')`
	rows, err := tx.QueryContext(ctx, `SELECT draft_id FROM extension_enrichment_drafts WHERE `+where, principalID, catalogID, keepContentHash)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, op, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, apperr.Wrap(apperr.CodeInternal, op+" scan", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, op+" rows", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE extension_enrichment_drafts SET status='expired', error_code='source_changed', updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE `+where,
		principalID, catalogID, keepContentHash); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, op, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, op+" commit", err)
	}
	return ids, nil
}

func (r *SQLiteExtensionRepository) FailInterruptedEnrichmentDrafts(ctx context.Context) (int, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE extension_enrichment_drafts SET status='failed', error_code='interrupted', updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE status IN ('queued','running')`)
	if err != nil {
		return 0, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.FailInterruptedEnrichmentDrafts", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

const userClsUpsertSQL = `INSERT INTO extension_user_classifications(
		principal_id, source_key, source_fp, catalog_id, topics, departments, industries, life,
		cleared, name_zh, summary_zh, summary_en, origin, previous_json, updated_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,strftime('%Y-%m-%dT%H:%M:%SZ','now'))
	ON CONFLICT(principal_id, catalog_id) DO UPDATE SET
		source_key=excluded.source_key, source_fp=excluded.source_fp, topics=excluded.topics, departments=excluded.departments,
		industries=excluded.industries, life=excluded.life, cleared=excluded.cleared,
		name_zh=excluded.name_zh, summary_zh=excluded.summary_zh, summary_en=excluded.summary_en,
		origin=excluded.origin, previous_json=excluded.previous_json,
		updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')`

const userDocUpsertSQL = `INSERT INTO extension_user_docs(
		principal_id, catalog_id, source_key, source_fp, instance_key, source_revision, source_sha256, doc_zh, model_id, draft_id, updated_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,strftime('%Y-%m-%dT%H:%M:%SZ','now'))
	ON CONFLICT(principal_id, catalog_id) DO UPDATE SET
		source_key=excluded.source_key, source_fp=excluded.source_fp, instance_key=excluded.instance_key,
		source_revision=excluded.source_revision, source_sha256=excluded.source_sha256, doc_zh=excluded.doc_zh,
		model_id=excluded.model_id, draft_id=excluded.draft_id, updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')`

func execUserCls(ctx context.Context, tx *sql.Tx, row types.ExtUserClassificationRow) error {
	_, err := tx.ExecContext(ctx, userClsUpsertSQL,
		row.PrincipalID, row.SourceKey, row.SourceFP, row.CatalogID, row.Topics, row.Departments, row.Industries, row.Life,
		row.Cleared, row.NameZh, row.SummaryZh, row.SummaryEn, row.Origin, row.PreviousJSON)
	return err //nolint:wrapcheck // 调用方包装
}

func execUserDoc(ctx context.Context, tx *sql.Tx, d types.ExtUserDocRow) error {
	_, err := tx.ExecContext(ctx, userDocUpsertSQL,
		d.PrincipalID, d.CatalogID, d.SourceKey, d.SourceFP, d.InstanceKey, d.SourceRevision, d.SourceSHA256, d.DocZh, d.ModelID, d.DraftID)
	return err //nolint:wrapcheck // 调用方包装
}

func (r *SQLiteExtensionRepository) AdoptEnrichmentDraft(ctx context.Context, draftID string, cls types.ExtUserClassificationRow, doc *types.ExtUserDocRow) error {
	const op = "SQLiteExtensionRepository.AdoptEnrichmentDraft"
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, op, err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后为 no-op
	res, err := tx.ExecContext(ctx,
		`UPDATE extension_enrichment_drafts SET status='adopted', updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')
		WHERE draft_id=? AND status='ready'`, draftID)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, op, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.New(apperr.CodeConflict, "draft is not ready to adopt")
	}
	if err := execUserCls(ctx, tx, cls); err != nil {
		return apperr.Wrap(apperr.CodeInternal, op+" classification", err)
	}
	if doc != nil {
		if err := execUserDoc(ctx, tx, *doc); err != nil {
			return apperr.Wrap(apperr.CodeInternal, op+" doc", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return apperr.Wrap(apperr.CodeInternal, op+" commit", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) ApplyClassificationUndo(ctx context.Context, principalID, catalogID string, restore *types.ExtUserClassificationRow, touchDoc bool, restoreDoc *types.ExtUserDocRow) error {
	const op = "SQLiteExtensionRepository.ApplyClassificationUndo"
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, op, err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后为 no-op
	if restore == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM extension_user_classifications WHERE principal_id=? AND catalog_id=?`, principalID, catalogID)
	} else {
		err = execUserCls(ctx, tx, *restore)
	}
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, op+" classification", err)
	}
	if touchDoc {
		if _, err := tx.ExecContext(ctx, `DELETE FROM extension_user_docs WHERE principal_id=? AND catalog_id=?`, principalID, catalogID); err != nil {
			return apperr.Wrap(apperr.CodeInternal, op+" delete doc", err)
		}
		if restoreDoc != nil {
			if err := execUserDoc(ctx, tx, *restoreDoc); err != nil {
				return apperr.Wrap(apperr.CodeInternal, op+" restore doc", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return apperr.Wrap(apperr.CodeInternal, op+" commit", err)
	}
	return nil
}

func (r *SQLiteExtensionRepository) GetUserDoc(ctx context.Context, principalID, catalogID string) (*types.ExtUserDocRow, error) {
	var d types.ExtUserDocRow
	err := r.db.QueryRowContext(ctx,
		`SELECT principal_id, catalog_id, source_key, source_fp, instance_key, source_revision, source_sha256, doc_zh, model_id, draft_id, updated_at
		FROM extension_user_docs WHERE principal_id=? AND catalog_id=?`, principalID, catalogID).Scan(
		&d.PrincipalID, &d.CatalogID, &d.SourceKey, &d.SourceFP, &d.InstanceKey, &d.SourceRevision, &d.SourceSHA256, &d.DocZh, &d.ModelID, &d.DraftID, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "SQLiteExtensionRepository.GetUserDoc", err)
	}
	return &d, nil
}
