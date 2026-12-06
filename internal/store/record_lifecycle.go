package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/authzsql"
)

type RecordPageQuery struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type ArchivedRecordPage struct {
	Items      []Record `json:"items"`
	NextCursor string   `json:"nextCursor,omitempty"`
}

type archivePosition struct {
	ArchivedAt *time.Time `json:"at"`
	ID         string     `json:"id"`
}

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func readArchivePosition(cursor string) (archivePosition, error) {
	if cursor == "" {
		return archivePosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "归档列表分页标识无效")
	if len(cursor) > 512 {
		return archivePosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return archivePosition{}, invalidCursor
	}
	var position archivePosition
	if err := json.Unmarshal(raw, &position); err != nil || position.ArchivedAt == nil ||
		position.ArchivedAt.IsZero() || !ValidWorkItemID(position.ID) {
		return archivePosition{}, invalidCursor
	}
	return position, nil
}

func (s *Store) ArchivedRecords(ctx context.Context, actor Principal, projectID string, input RecordPageQuery) (ArchivedRecordPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	position, err := readArchivePosition(input.Cursor)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	defer tx.Rollback()
	_, _, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	items, err := queryRows(ctx, tx, scanRecord, recordQuery+`
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.archived_at IS NOT NULL
		  AND ($3::timestamptz IS NULL OR (r.archived_at, r.id) < ($3, $4)) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted)+` ORDER BY r.archived_at DESC, r.id DESC LIMIT $5`,
		actor.TenantID, projectID, position.ArchivedAt, sql.NullString{String: position.ID, Valid: position.ID != ""},
		limit+1, actor.MemberID, role == "admin")
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	page := ArchivedRecordPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		raw, err := json.Marshal(archivePosition{ArchivedAt: last.ArchivedAt, ID: last.ID})
		if err != nil {
			return ArchivedRecordPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	ids := make([]string, 0, len(page.Items))
	for _, record := range page.Items {
		ids = append(ids, record.ID)
	}
	revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.NotDeleted)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	for i, record := range page.Items {
		page.Items[i], err = access.projectRecord(ctx, record)
		if err != nil {
			return ArchivedRecordPage{}, err
		}
		if revision, ok := revisions[record.ID]; ok {
			page.Items[i].WorkItemRevision = revision
		} else {
			return ArchivedRecordPage{}, invisibleRecord()
		}
	}
	return page, tx.Commit()
}

func (s *Store) SetRecordArchived(ctx context.Context, actor Principal, projectID, recordID string, revision WorkItemRevision, archived bool) (Record, error) {
	ctx = s.withNotificationWriter(ctx)
	if actor.IsApplication() {
		return Record{}, applicationOperationForbidden()
	}
	if !revision.Valid() {
		return Record{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	var result Record
	err := s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		record, err := access.loadLifecycleRecord(ctx, recordID)
		if err != nil {
			return err
		}
		if err := access.requireLifecycleAction(ctx, record, archived, false); err != nil {
			return err
		}
		if err := access.requireLifecycleRevision(ctx, recordID, "", revision); err != nil {
			return err
		}
		result = record
		if (record.ArchivedAt != nil) == archived {
			result, err = access.projectLifecycleResult(ctx, result)
			return err
		}
		action := "restore"
		if archived {
			action = "archive"
		}
		if err := access.requireRecordLifecycleTopology(ctx, record, action); err != nil {
			return err
		}
		if err := access.checkLifecycleChange(ctx, record, archived, nil); err != nil {
			return err
		}
		result, err = access.writeLifecycleChange(ctx, record, archived)
		if err != nil {
			return err
		}
		if archived {
			if err := access.reconcileClosedReviewIssues(ctx, recordID); err != nil {
				return err
			}
		} else {
			changed, err := reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, recordID)
			if err != nil {
				return err
			}
			if len(changed) != 0 {
				result, err = findRecord(ctx, tx, actor.TenantID, projectID, recordID)
				if err != nil {
					return err
				}
			}
		}
		result, err = access.projectLifecycleResult(ctx, result)
		return err
	})
	if err != nil {
		return Record{}, err
	}
	return result, nil
}

func (access recordAccess) loadLifecycleRecord(ctx context.Context, recordID string) (Record, error) {
	if err := access.requireVisible(ctx, recordID); err != nil {
		return Record{}, err
	}
	return findRecordIncludingArchived(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
}

func (access recordAccess) requireLifecycleAction(ctx context.Context, record Record, archived, batch bool) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	if batch {
		if err := action.require(ctx, access, record, action.policy.BatchUpdate, access.writing); err != nil {
			return err
		}
	}
	rule := action.policy.Restore
	if archived {
		rule = action.policy.Archive
	}
	return action.require(ctx, access, record, rule, access.writing)
}

// earlier contains only rows whose selected change passed every guard in the plan.
func (access recordAccess) checkLifecycleChange(ctx context.Context, record Record, archived bool, earlier []string) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	if archived {
		return checkRecordArchiveWithEarlier(ctx, tx, tenantID, projectID, record, earlier)
	}
	if err := checkRecordRestore(ctx, tx, tenantID, projectID, record, earlier, nil); err != nil {
		return err
	}
	return access.checkRecordActivationCompatibility(ctx, record)
}

func (access recordAccess) checkRecordActivationCompatibility(ctx context.Context, record Record) error {
	_, dueDate, _ := record.Schedule.columns()
	if err := validateRecordMilestoneTaskDue(ctx, access, record, dueDate); err != nil {
		return err
	}
	if record.HasNodeFlow || len(record.FlowTransitions) > 0 {
		scope := configScope{tx: access.tx, tenant: access.actor.TenantID, project: access.projectID}
		return scope.checkPinnedAttachmentForms(ctx, record.TypeID, "", record.ID)
	}
	return nil
}

func (access recordAccess) writeLifecycleChange(ctx context.Context, record Record, archived bool) (Record, error) {
	result := record
	var eventType, dateField string
	var eventDate time.Time
	if archived {
		eventType, dateField = "work_item.archived", "archivedAt"
		eventDate = recordArchiveTime()
		result.ArchivedAt = &eventDate
	} else {
		eventType, dateField = "work_item.restored", "previousArchivedAt"
		eventDate, result.ArchivedAt = *record.ArchivedAt, nil
	}
	err := access.tx.QueryRowContext(ctx, `UPDATE records SET archived_at = $4, revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND revision = $5 RETURNING revision`,
		access.actor.TenantID, access.projectID, record.ID, result.ArchivedAt, record.Revision).Scan(&result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return Record{}, err
	}
	if err := appendEvent(ctx, access.tx, access.actor, access.projectID, eventType, recordResource(result), map[string]time.Time{dateField: eventDate}); err != nil {
		return Record{}, err
	}
	return result, nil
}

func recordArchiveTime() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

func checkRecordArchive(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record) error {
	return checkRecordArchiveWithEarlier(ctx, tx, tenantID, projectID, record, nil)
}

func checkRecordArchiveWithEarlier(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, earlier []string) error {
	var activeChildren bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tasks t JOIN records child USING (tenant_id, project_id, id)
		WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.owner_id = $3 AND child.archived_at IS NULL
		AND child.deleted_at IS NULL
		AND child.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
	)`, tenantID, projectID, record.ID, earlier).Scan(&activeChildren); err != nil {
		return err
	}
	if activeChildren {
		return conflict("record_has_active_children", "请先归档此工作项下尚未归档的子任务")
	}
	var linked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.target_record_id)=($1,$2,$3) AND d.predecessor_record_id<>$3
		UNION ALL SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.predecessor_record_id)=($1,$2,$3) AND d.target_record_id<>$3
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.target_project_id)=($1,$2) AND (d.target_record_id=$3 OR d.target_root_record_id=$3)
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.predecessor_project_id)=($1,$2) AND (d.predecessor_record_id=$3 OR d.predecessor_root_record_id=$3))`,
		tenantID, projectID, record.ID).Scan(&linked); err != nil {
		return err
	}
	if linked {
		return conflict("record_has_plan_activity_dependencies", "归档前请先解除涉及此工作项的计划活动依赖")
	}
	if statusCategory(record.Workflow, record.Status) == "done" {
		return nil
	}
	var activeDependents bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM task_dependencies d JOIN records successor
		  ON (successor.tenant_id, successor.project_id, successor.id) = (d.tenant_id, d.project_id, d.task_id)
		WHERE d.tenant_id = $1 AND d.project_id = $2 AND d.predecessor_id = $3 AND successor.archived_at IS NULL
		AND successor.deleted_at IS NULL
		AND successor.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
	)`, tenantID, projectID, record.ID, earlier).Scan(&activeDependents); err != nil {
		return err
	}
	if activeDependents {
		return conflict("record_has_active_dependents", "此工作项仍有未归档的后续任务，请先完成此工作项或归档后续任务")
	}
	return nil
}

func checkRecordRestore(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, earlier []string, recovered map[string]Record) error {
	if record.OwnerID != "" {
		activeOwner := recovered[record.OwnerID].ArchivedAt == nil
		if !slices.Contains(earlier, record.OwnerID) {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3
			AND archived_at IS NULL AND deleted_at IS NULL
			)`, tenantID, projectID, record.OwnerID).Scan(&activeOwner); err != nil {
				return err
			}
		}
		if !activeOwner {
			return conflict("record_owner_archived", "恢复子任务前请先恢复其所属工作项")
		}
	}
	if statusCategory(record.Workflow, record.Status) == "todo" {
		return nil
	}
	for _, id := range record.PredecessorIDs {
		predecessor := recovered[id]
		if !slices.Contains(earlier, id) {
			var err error
			predecessor, err = findRecordIncludingArchived(ctx, tx, tenantID, projectID, id)
			if err != nil {
				return err
			}
		}
		if predecessor.ArchivedAt != nil && statusCategory(predecessor.Workflow, predecessor.Status) != "done" {
			return conflict("record_predecessor_archived", "恢复此工作项前请先恢复尚未完成的前置任务")
		}
	}
	return nil
}

func (access recordAccess) projectLifecycleResult(ctx context.Context, record Record) (Record, error) {
	result, err := access.projectRecord(ctx, record)
	if err != nil {
		return Record{}, err
	}
	result.WorkItemRevision, err = access.workItemRevision(ctx, record.ID, authzsql.NotDeleted)
	return result, err
}
