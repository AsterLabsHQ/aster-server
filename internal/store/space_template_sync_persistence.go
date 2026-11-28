package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type SpaceTemplateSyncLink struct {
	ID                           string                    `json:"id"`
	SourceSpaceID                string                    `json:"sourceSpaceId"`
	SourceSpaceName              string                    `json:"sourceSpaceName"`
	TargetSpaceID                string                    `json:"targetSpaceId"`
	TargetSpaceName              string                    `json:"targetSpaceName"`
	SourceTemplateID             string                    `json:"sourceTemplateId"`
	SourceTemplateName           string                    `json:"sourceTemplateName"`
	SourceIndependentDefinitions bool                      `json:"sourceIndependentDefinitions,omitempty"`
	AppliedTemplateRevision      int64                     `json:"appliedTemplateRevision"`
	LatestTemplateRevision       int64                     `json:"latestTemplateRevision"`
	Status                       string                    `json:"status"`
	LastIssue                    *SpaceTemplateImportIssue `json:"lastIssue,omitempty"`
	DetachedAt                   *time.Time                `json:"detachedAt,omitempty"`
	Selections                   []SpaceDefinitionRef      `json:"selections"`
}

type spaceTemplateSyncState struct {
	SpaceTemplateSyncLink
	TenantID                         string
	CreatedByMemberID                string
	InitialTemplateRevision          int64
	InitialSpaceReleaseRevision      int64
	AppliedSpaceReleaseRevision      int64
	LastAttemptedSourceRevision      int64
	LastAttemptedTargetDraftRevision int64
	TargetDraftRevision              int64
	Mappings                         []SpaceTemplateSyncMapping
}

func (link spaceTemplateSyncState) due() bool {
	return link.DetachedAt == nil && link.LatestTemplateRevision > link.AppliedTemplateRevision &&
		(link.LastAttemptedSourceRevision != link.LatestTemplateRevision || link.LastAttemptedTargetDraftRevision != link.TargetDraftRevision)
}

const spaceTemplateSyncLinkQuery = `SELECT l.tenant_id, l.id, l.source_space_id, source.name, l.target_space_id, target.name,
	l.source_template_id, template.name, l.source_owns_definition, l.initial_template_revision, COALESCE(l.initial_space_release_revision, 0),
	l.applied_template_revision, COALESCE(l.applied_space_release_revision, 0), template.current_revision, l.created_by_member_id,
	l.detached_at, l.selections, l.mappings, COALESCE(l.last_attempted_source_revision, 0),
	COALESCE(l.last_attempted_target_draft_revision, 0), COALESCE(draft.revision, 1), l.last_issue_code, l.last_issue_message
	FROM space_template_sync_links l
	JOIN spaces source ON (source.tenant_id, source.id) = (l.tenant_id, l.source_space_id)
	JOIN spaces target ON (target.tenant_id, target.id) = (l.tenant_id, l.target_space_id)
	JOIN project_templates template ON (template.tenant_id, template.id, template.scope_space_id) =
	    (l.tenant_id, l.source_template_id, l.source_space_id)
	LEFT JOIN space_config_drafts draft ON (draft.tenant_id, draft.space_id) = (l.tenant_id, l.target_space_id)`

func scanSpaceTemplateSync(row scanner) (spaceTemplateSyncState, error) {
	var link spaceTemplateSyncState
	var selections, mappings []byte
	var detached sql.NullTime
	var code, message sql.NullString
	err := row.Scan(&link.TenantID, &link.ID, &link.SourceSpaceID, &link.SourceSpaceName, &link.TargetSpaceID, &link.TargetSpaceName,
		&link.SourceTemplateID, &link.SourceTemplateName, &link.SourceIndependentDefinitions, &link.InitialTemplateRevision, &link.InitialSpaceReleaseRevision,
		&link.AppliedTemplateRevision, &link.AppliedSpaceReleaseRevision, &link.LatestTemplateRevision, &link.CreatedByMemberID,
		&detached, &selections, &mappings, &link.LastAttemptedSourceRevision,
		&link.LastAttemptedTargetDraftRevision, &link.TargetDraftRevision, &code, &message)
	if err != nil {
		return spaceTemplateSyncState{}, err
	}
	if err := json.Unmarshal(selections, &link.Selections); err != nil {
		return spaceTemplateSyncState{}, err
	}
	if err := json.Unmarshal(mappings, &link.Mappings); err != nil {
		return spaceTemplateSyncState{}, err
	}
	switch {
	case detached.Valid:
		when := detached.Time.UTC()
		link.Status, link.DetachedAt = "detached", &when
	case link.LatestTemplateRevision <= link.AppliedTemplateRevision:
		link.Status = "current"
	case link.due():
		link.Status = "pending"
	default:
		link.Status = "blocked"
		link.LastIssue = &SpaceTemplateImportIssue{Code: code.String, Message: message.String}
	}
	return link, nil
}

func loadSpaceTemplateSync(ctx context.Context, tx *sql.Tx, tenantID, spaceID, linkID string, lock bool) (spaceTemplateSyncState, error) {
	query := spaceTemplateSyncLinkQuery + ` WHERE l.tenant_id = $1 AND l.id = $2
		AND ($3 = '' OR $3 IN (l.source_space_id, l.target_space_id))`
	if lock {
		query += ` FOR UPDATE OF l`
	}
	link, err := scanSpaceTemplateSync(tx.QueryRowContext(ctx, query, tenantID, linkID, spaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return spaceTemplateSyncState{}, missing("space_template_sync_not_found", "同步关系不存在或无法访问")
	}
	return link, err
}

func listSpaceTemplateSyncLinks(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) ([]SpaceTemplateSyncLink, error) {
	return queryRows(ctx, tx, func(row scanner) (SpaceTemplateSyncLink, error) {
		link, err := scanSpaceTemplateSync(row)
		return link.SpaceTemplateSyncLink, err
	}, spaceTemplateSyncLinkQuery+` WHERE l.tenant_id = $1 AND $2 IN (l.source_space_id, l.target_space_id)
		ORDER BY l.detached_at IS NOT NULL, l.created_at DESC, l.id`, tenantID, spaceID)
}

func nextDueSpaceTemplateSync(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (spaceTemplateSyncState, error) {
	return scanSpaceTemplateSync(db.QueryRowContext(ctx, spaceTemplateSyncLinkQuery+`
		WHERE l.detached_at IS NULL AND template.deleted_at IS NULL AND template.current_revision > l.applied_template_revision
		AND source.deleted_at IS NULL AND target.deleted_at IS NULL
		AND (l.last_attempted_source_revision IS DISTINCT FROM template.current_revision
			OR l.last_attempted_target_draft_revision IS DISTINCT FROM COALESCE(draft.revision, 1))
		ORDER BY l.tenant_id, l.target_space_id, l.created_at, l.id LIMIT 1`))
}

func spaceTemplateSyncClaims(ctx context.Context, tx *sql.Tx, tenantID, targetSpaceID string) (map[SpaceDefinitionRef]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT kind, target_item_id, link_id FROM space_template_sync_claims
		WHERE tenant_id = $1 AND target_space_id = $2`, tenantID, targetSpaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claims := make(map[SpaceDefinitionRef]string)
	for rows.Next() {
		var ref SpaceDefinitionRef
		var owner string
		if err := rows.Scan(&ref.Kind, &ref.ID, &owner); err != nil {
			return nil, err
		}
		claims[ref] = owner
	}
	return claims, rows.Err()
}

func insertSpaceTemplateSync(ctx context.Context, tx *sql.Tx, link spaceTemplateSyncState, claims []SpaceDefinitionRef) error {
	selections, err := json.Marshal(link.Selections)
	if err != nil {
		return err
	}
	mappings, err := json.Marshal(link.Mappings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_template_sync_links (tenant_id, id, source_space_id, target_space_id,
		source_template_id, initial_template_revision, initial_space_release_revision, applied_template_revision,
		applied_space_release_revision, selections, mappings, created_by_member_id)
		VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7::bigint,0),$8,NULLIF($9::bigint,0),$10,$11,$12)`,
		link.TenantID, link.ID, link.SourceSpaceID, link.TargetSpaceID, link.SourceTemplateID, link.InitialTemplateRevision,
		link.InitialSpaceReleaseRevision, link.AppliedTemplateRevision, link.AppliedSpaceReleaseRevision, string(selections),
		string(mappings), link.CreatedByMemberID); err != nil {
		return err
	}
	return writeSpaceTemplateSyncClaims(ctx, tx, link.TenantID, link.TargetSpaceID, link.ID, claims)
}

func updateSpaceTemplateSyncApplied(ctx context.Context, tx *sql.Tx, link spaceTemplateSyncState, claims []SpaceDefinitionRef) error {
	mappings, err := json.Marshal(link.Mappings)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE space_template_sync_links SET applied_template_revision = $4,
		applied_space_release_revision = NULLIF($5::bigint,0), mappings = $6, last_attempted_source_revision = NULL,
		last_attempted_target_draft_revision = NULL, last_issue_code = NULL, last_issue_message = NULL
		WHERE tenant_id = $1 AND target_space_id = $2 AND id = $3 AND detached_at IS NULL`,
		link.TenantID, link.TargetSpaceID, link.ID, link.AppliedTemplateRevision, link.AppliedSpaceReleaseRevision, string(mappings))
	if err := requireActiveSpaceTemplateSync(result, err); err != nil {
		return err
	}
	return writeSpaceTemplateSyncClaims(ctx, tx, link.TenantID, link.TargetSpaceID, link.ID, claims)
}

func writeSpaceTemplateSyncClaims(ctx context.Context, tx *sql.Tx, tenantID, targetSpaceID, linkID string, claims []SpaceDefinitionRef) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_template_sync_claims
		WHERE tenant_id = $1 AND target_space_id = $2 AND link_id = $3`, tenantID, targetSpaceID, linkID); err != nil {
		return err
	}
	var kinds, ids []string
	for _, claim := range claims {
		kinds = append(kinds, claim.Kind)
		ids = append(ids, claim.ID)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_template_sync_claims (tenant_id, target_space_id, link_id, kind, target_item_id)
		SELECT $1, $2, $3, kind, id FROM unnest($4::text[], $5::text[]) AS refs(kind, id)`, tenantID, targetSpaceID, linkID, kinds, ids)
	return err
}

func updateSpaceTemplateSyncIssue(ctx context.Context, tx *sql.Tx, tenantID, linkID string, sourceRevision, targetDraftRevision int64, issue SpaceTemplateImportIssue) error {
	result, err := tx.ExecContext(ctx, `UPDATE space_template_sync_links SET last_attempted_source_revision = $3,
		last_attempted_target_draft_revision = $4, last_issue_code = $5, last_issue_message = $6
		WHERE tenant_id = $1 AND id = $2 AND detached_at IS NULL`, tenantID, linkID, sourceRevision, targetDraftRevision, issue.Code, issue.Message)
	return requireActiveSpaceTemplateSync(result, err)
}

func detachSpaceTemplateSync(ctx context.Context, tx *sql.Tx, tenantID, targetSpaceID, linkID string) error {
	result, err := tx.ExecContext(ctx, `UPDATE space_template_sync_links SET detached_at = clock_timestamp()
		WHERE tenant_id = $1 AND target_space_id = $2 AND id = $3 AND detached_at IS NULL`, tenantID, targetSpaceID, linkID)
	if err := requireActiveSpaceTemplateSync(result, err); err != nil {
		return err
	}
	if err := writeSpaceTemplateSyncClaims(ctx, tx, tenantID, targetSpaceID, linkID, nil); err != nil {
		return err
	}
	// Released claims can resolve a conflict without advancing the target draft.
	_, err = tx.ExecContext(ctx, `UPDATE space_template_sync_links SET last_attempted_target_draft_revision = NULL
		WHERE tenant_id = $1 AND target_space_id = $2 AND detached_at IS NULL AND last_issue_code IS NOT NULL`, tenantID, targetSpaceID)
	return err
}

func requireActiveSpaceTemplateSync(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	matched, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if matched == 0 {
		return conflict("space_template_sync_detached", "同步关系已解除")
	}
	return nil
}
