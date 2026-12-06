package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/authzsql"
)

type RecordRecycleBinEntry struct {
	ID                string           `json:"id"`
	TypeID            string           `json:"typeId"`
	Title             string           `json:"title"`
	DisplayCode       string           `json:"displayCode,omitempty"`
	Revision          WorkItemRevision `json:"revision"`
	DeletedAt         time.Time        `json:"deletedAt"`
	DeletedByMemberID string           `json:"deletedByMemberId,omitempty"`
	ArchivedAt        *time.Time       `json:"archivedAt,omitempty"`
	stamp             string
}

type RecordRecycleBinPage struct {
	Items      []RecordRecycleBinEntry `json:"items"`
	NextCursor string                  `json:"nextCursor,omitempty"`
}

const recordRecycleBinColumns = `r.id,r.type_id,r.title,` + recordDisplayCodeSQL + `,
	r.record_recycle_stamp::text,r.deleted_at,COALESCE(r.deleted_by_member_id,''),r.archived_at`

func scanRecordRecycleBinEntry(row scanner) (RecordRecycleBinEntry, error) {
	var entry RecordRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.TypeID, &entry.Title, &entry.DisplayCode, &entry.stamp,
		&entry.DeletedAt, &entry.DeletedByMemberID, &entry.ArchivedAt)
	entry.DeletedAt = entry.DeletedAt.UTC()
	if entry.ArchivedAt != nil {
		archivedAt := entry.ArchivedAt.UTC()
		entry.ArchivedAt = &archivedAt
	}
	return entry, err
}

func (s *Store) RecordRecycleBin(ctx context.Context, actor Principal, projectID string, input RecordPageQuery) (RecordRecycleBinPage, error) {
	if actor.IsApplication() {
		return RecordRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "work_item", projectID)
	if err != nil {
		return RecordRecycleBinPage{}, err
	}
	if position.ID != "" && !ValidWorkItemID(position.ID) {
		return RecordRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordRecycleBinPage{}, err
	}
	defer tx.Rollback()
	access, _, err := loadRecordRecycleAccess(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordRecycleBinPage{}, err
	}
	var groups []string
	if !access.admin {
		groups, err = activePermissionGroupIDs(ctx, tx, actor, permissionGroupScope{projectID: projectID})
		if err != nil {
			return RecordRecycleBinPage{}, err
		}
	}
	items, err := queryRows(ctx, tx, scanRecordRecycleBinEntry, `SELECT `+recordRecycleBinColumns+` FROM records r
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+`
		AND (CASE WHEN $7::boolean THEN true ELSE `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Ref("false"), authzsql.Deleted)+` AND `+recordRecoveryGrantSQL+` END)
		AND ($3::timestamptz IS NULL OR (r.deleted_at,r.id)<($3,$4)) ORDER BY r.deleted_at DESC,r.id DESC LIMIT $5`,
		actor.TenantID, projectID, position.DeletedAt, sql.NullString{String: position.ID, Valid: position.ID != ""},
		limit+1, actor.MemberID, access.admin, groups)
	if err != nil {
		return RecordRecycleBinPage{}, err
	}
	page := RecordRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
		if err != nil {
			return RecordRecycleBinPage{}, err
		}
	}
	for i := range page.Items {
		entry := &page.Items[i]
		entry.Revision = access.workItemRecycleRevision(entry.ID, entry.stamp)
	}
	return page, tx.Commit()
}

func (s *Store) DeleteRecord(ctx context.Context, actor Principal, projectID, recordID string, revision WorkItemRevision) error {
	ctx = s.withNotificationWriter(ctx)
	return s.writeRecordRecycleBin(ctx, actor, projectID, recordID, revision, func(access recordAccess) error {
		record, err := access.loadRecordRecycleTarget(ctx, recordID, false)
		if err != nil {
			return err
		}
		if err := access.requireRecordRecycleAction(ctx, record, recordDeleteAction, false); err != nil {
			return err
		}
		if err := access.requireLifecycleRevision(ctx, recordID, recordDeleteAction, revision); err != nil {
			return err
		}
		if err := access.requireCompleteRecordLifecycleTopology(ctx); err != nil {
			return err
		}
		if err := access.checkRecordRecycleChange(ctx, record, recordDeleteAction, nil, nil); err != nil {
			return err
		}
		if _, err := access.writeRecordDeleted(ctx, record); err != nil {
			return err
		}
		return access.reconcileClosedReviewIssues(ctx, recordID)
	})
}

func (s *Store) RestoreRecordFromRecycleBin(ctx context.Context, actor Principal, projectID, recordID string, revision WorkItemRevision) (RecordRecycleBinEntry, error) {
	ctx = s.withNotificationWriter(ctx)
	var entry RecordRecycleBinEntry
	err := s.writeRecordRecycleBin(ctx, actor, projectID, recordID, revision, func(access recordAccess) error {
		record, err := access.loadRecordRecycleTarget(ctx, recordID, true)
		if err != nil {
			return err
		}
		if err := access.requireRecordRecycleAction(ctx, record, recordRecoverAction, false); err != nil {
			return err
		}
		if err := access.requireLifecycleRevision(ctx, recordID, recordRecoverAction, revision); err != nil {
			return err
		}
		if err := access.requireRecordLifecycleTopology(ctx, record, recordRecoverAction); err != nil {
			return err
		}
		if err := access.checkRecordRecycleChange(ctx, record, recordRecoverAction, nil, nil); err != nil {
			return err
		}
		entry, err = access.writeRecordRecovered(ctx, record)
		if err != nil {
			return err
		}
		entry.Revision, err = access.workItemRevision(ctx, recordID, authzsql.NotDeleted)
		return err
	})
	if err != nil {
		return RecordRecycleBinEntry{}, err
	}
	return entry, nil
}

func (access recordAccess) checkRecordRecycleChange(ctx context.Context, record Record, action string,
	earlier []string, selected map[string]Record,
) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	if action == recordDeleteAction {
		err := checkRecordDeletionReferences(ctx, tx, tenantID, projectID, record, earlier)
		return access.recycleDependencyError(err, "record_delete_blocked", "此工作项仍有依赖，暂时无法删除")
	}
	if err := checkRecoveredRecordReferences(ctx, tx, tenantID, projectID, record, earlier); err != nil {
		return err
	}
	if record.ArchivedAt != nil {
		return nil
	}
	err := checkRecordRestore(ctx, tx, tenantID, projectID, record, earlier, selected)
	if err == nil {
		err = access.checkRecordActivationCompatibility(ctx, record)
	}
	return access.recycleDependencyError(err, "record_restore_blocked", "此工作项的依赖或配置需要处理，暂时无法恢复")
}

func (access recordAccess) writeRecordDeleted(ctx context.Context, record Record) (int64, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	var deletedAt time.Time
	err := tx.QueryRowContext(ctx, `UPDATE records
		SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL
		RETURNING revision,deleted_at`, actor.TenantID, projectID, record.ID, record.Revision, actor.MemberID).
		Scan(&record.Revision, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, staleRecordRecycleRevision()
	}
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cross_project_node_start_jobs
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, actor.TenantID, projectID, record.ID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, actor.TenantID, projectID, record.ID); err != nil {
		return 0, err
	}
	if err := removeRecordSearchDocuments(ctx, tx, actor.TenantID, projectID, []string{record.ID}); err != nil {
		return 0, err
	}
	return record.Revision, appendEvent(ctx, tx, actor, projectID, recordDeletedEvent, recordResource(record), map[string]time.Time{"deletedAt": deletedAt.UTC()})
}

func (access recordAccess) writeRecordRecovered(ctx context.Context, record Record) (RecordRecycleBinEntry, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	entry, err := scanRecordRecycleBinEntry(tx.QueryRowContext(ctx, `SELECT `+recordRecycleBinColumns+` FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NOT NULL`, actor.TenantID, projectID, record.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return RecordRecycleBinEntry{}, invisibleRecord()
	}
	if err != nil {
		return RecordRecycleBinEntry{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE records
		SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,recovered_revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, projectID, record.ID, record.Revision).Scan(&record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordRecycleBinEntry{}, staleRecordRecycleRevision()
	}
	if err != nil {
		return RecordRecycleBinEntry{}, err
	}
	if err := syncRecordSearchDocumentsBatch(ctx, tx, actor.TenantID, projectID, []string{record.ID}); err != nil {
		return RecordRecycleBinEntry{}, err
	}
	if err := appendEvent(ctx, tx, actor, projectID, recordRecoveredEvent, recordResource(record), map[string]time.Time{"previousDeletedAt": entry.DeletedAt}); err != nil {
		return RecordRecycleBinEntry{}, err
	}
	return entry, access.recoverTrimmedRecordReviewElement(ctx, record.ID)
}

func (s *Store) writeRecordRecycleBin(ctx context.Context, actor Principal, projectID, recordID string, revision WorkItemRevision,
	write func(recordAccess) error,
) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !ValidWorkItemID(recordID) {
		return invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if !revision.Valid() {
		return invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	return s.writeRecordRecycleTransaction(ctx, actor, projectID, func(access recordAccess, _ int64) error {
		return write(access)
	})
}

func (s *Store) writeRecordRecycleTransaction(ctx context.Context, actor Principal, projectID string,
	write func(recordAccess, int64) error,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return err
	}
	access, revision, err := loadRecordRecycleAccess(ctx, tx, actor, projectID, true)
	if err != nil {
		return err
	}
	if err := write(access, revision); err != nil {
		return err
	}
	return tx.Commit()
}

func staleRecordRecycleRevision() error {
	return conflict("stale_revision", "工作项已更新，请刷新后重试")
}
