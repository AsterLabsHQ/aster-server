package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const recordDeleteAction = workitemmodel.RecordDeleteAction

func isRecordRecycleAction(action string) bool {
	return action == recordDeleteAction || action == recordRecoverAction
}

func staleRecordRecycleRevision() error {
	return workitemmodel.StaleRecordRecycleRevision()
}

func recordPlanRowID(recordID string) string {
	return "record:" + recordID
}

const recordRecycleBinColumns = `r.id,r.type_id,r.title,` + recordDisplayCodeSQL + `,
	r.record_recycle_stamp::text,r.deleted_at,COALESCE(r.deleted_by_member_id,''),r.archived_at`

type scannedRecycleBinEntry struct {
	entry workitembiz.RecordRecycleBinEntry
	stamp string
}

func scanRecordRecycleBinEntry(row scanner) (scannedRecycleBinEntry, error) {
	var item scannedRecycleBinEntry
	err := row.Scan(&item.entry.ID, &item.entry.TypeID, &item.entry.Title, &item.entry.DisplayCode, &item.stamp,
		&item.entry.DeletedAt, &item.entry.DeletedByMemberID, &item.entry.ArchivedAt)
	item.entry.DeletedAt = item.entry.DeletedAt.UTC()
	if item.entry.ArchivedAt != nil {
		archivedAt := item.entry.ArchivedAt.UTC()
		item.entry.ArchivedAt = &archivedAt
	}
	return item, err
}

type recycleBinPosition struct {
	Scope     string     `json:"scope"`
	DeletedAt *time.Time `json:"at"`
	ID        string     `json:"id"`
}

func recycleBinPagination(input workitembiz.RecordPageQuery, actor workitembiz.Actor, kind, containerID string) (int, recycleBinPosition, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	scopeBytes, err := json.Marshal([]string{actor.TenantID(), actor.MemberID(), kind, containerID})
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if input.Cursor == "" {
		return limit, recycleBinPosition{Scope: scope}, nil
	}
	invalidCursor := invalid("invalid_cursor", "回收站分页标识无效")
	if len(input.Cursor) > 512 {
		return 0, recycleBinPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	var position recycleBinPosition
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Scope != scope || position.DeletedAt == nil ||
		position.DeletedAt.IsZero() || !workitembiz.ConfigIdentifier.MatchString(position.ID) {
		return 0, recycleBinPosition{}, invalidCursor
	}
	return limit, position, nil
}

func recycleBinCursor(scope, id string, deletedAt time.Time) (string, error) {
	encoded, err := json.Marshal(recycleBinPosition{Scope: scope, DeletedAt: &deletedAt, ID: id})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

// RecordRecycleBin lists soft-deleted work items the caller may recover.
func (s *Service) RecordRecycleBin(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordPageQuery) (workitembiz.RecordRecycleBinPage, error) {
	if actor.IsApplication() {
		return workitembiz.RecordRecycleBinPage{}, applicationOperationForbidden()
	}
	limit, position, err := recycleBinPagination(input, actor, "work_item", projectID)
	if err != nil {
		return workitembiz.RecordRecycleBinPage{}, err
	}
	if position.ID != "" && !workitembiz.ValidWorkItemID(position.ID) {
		return workitembiz.RecordRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	var page workitembiz.RecordRecycleBinPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := loadRecordRecycleAccess(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		var groups []string
		if !access.admin {
			groups, err = activePermissionGroupIDs(ctx, tx, actor, projectID, "")
			if err != nil {
				return err
			}
		}
		var rows *sql.Rows
		if access.admin {
			rows, err = tx.QueryContext(ctx, `SELECT `+recordRecycleBinColumns+` FROM records r
				WHERE (r.tenant_id,r.project_id)=($1,$2) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+`
				AND ($3::timestamptz IS NULL OR (r.deleted_at,r.id)<($3,$4)) ORDER BY r.deleted_at DESC,r.id DESC LIMIT $5`,
				actor.TenantID(), projectID, position.DeletedAt, sql.NullString{String: position.ID, Valid: position.ID != ""},
				limit+1)
		} else {
			rows, err = tx.QueryContext(ctx, `SELECT `+recordRecycleBinColumns+` FROM records r
				WHERE (r.tenant_id,r.project_id)=($1,$2) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+`
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Ref("false"), authzsql.Deleted)+`
				AND EXISTS (
					SELECT 1 FROM entity_types kind
					CROSS JOIN LATERAL (SELECT kind.action_policy->'recover' AS rule) policy
					WHERE (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
					AND jsonb_typeof(policy.rule)='object'
					AND (NULLIF(($6)::text,'') IS NOT NULL AND COALESCE((
						(policy.rule->'projectEditors'='true'::jsonb AND (true)::boolean)
						OR (policy.rule->'creator'='true'::jsonb AND r.created_by_member_id=$6)
						OR (policy.rule->'assignees'='true'::jsonb AND EXISTS (
							SELECT 1 FROM record_assignees action_assignee
							WHERE (action_assignee.tenant_id,action_assignee.project_id,action_assignee.record_id,action_assignee.member_id)
							=(r.tenant_id,r.project_id,r.id,$6)))
						OR (jsonb_typeof(policy.rule->'roleIds')='array' AND `+authzsql.ActionRoleGrant(authzsql.Table("r"), authzsql.Ref("$6"), authzsql.RuleColumn(authzsql.Table("policy"), "rule"))+`)
						OR (policy.rule->'groupIds') ?| $7::text[]
					), false)))
				AND ($3::timestamptz IS NULL OR (r.deleted_at,r.id)<($3,$4)) ORDER BY r.deleted_at DESC,r.id DESC LIMIT $5`,
				actor.TenantID(), projectID, position.DeletedAt, sql.NullString{String: position.ID, Valid: position.ID != ""},
				limit+1, actor.MemberID(), groups)
		}
		scanned, err := scanRows(rows, err, scanRecordRecycleBinEntry)
		if err != nil {
			return err
		}
		hasMore := len(scanned) > limit
		if hasMore {
			scanned = scanned[:limit]
		}
		items := make([]workitembiz.RecordRecycleBinEntry, len(scanned))
		for i, item := range scanned {
			item.entry.Revision = access.workItemRecycleRevision(item.entry.ID, item.stamp)
			items[i] = item.entry
		}
		page = workitembiz.RecordRecycleBinPage{Items: sliceOrEmpty(items)}
		if hasMore {
			last := page.Items[limit-1]
			page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordRecycleBinPage{}, err
	}
	return page, nil
}

// DeleteRecord moves one work item into the recycle bin.
func (s *Service) DeleteRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitembiz.WorkItemRevision) error {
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
		if err := s.checkRecordRecycleChange(ctx, access, record, recordDeleteAction, nil, nil); err != nil {
			return err
		}
		if _, err := s.writeRecordDeleted(ctx, access, record); err != nil {
			return err
		}
		return s.reconcileClosedReviewIssues(ctx, access, recordID)
	})
}

// RestoreRecordFromRecycleBin recovers one soft-deleted work item.
func (s *Service) RestoreRecordFromRecycleBin(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitembiz.WorkItemRevision) (workitembiz.RecordRecycleBinEntry, error) {
	var entry workitembiz.RecordRecycleBinEntry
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
		if err := s.checkRecordRecycleChange(ctx, access, record, recordRecoverAction, nil, nil); err != nil {
			return err
		}
		entry, err = s.writeRecordRecovered(ctx, access, record)
		if err != nil {
			return err
		}
		entry.Revision, err = access.workItemRevision(ctx, recordID, authzsql.NotDeleted)
		return err
	})
	if err != nil {
		return workitembiz.RecordRecycleBinEntry{}, err
	}
	return entry, nil
}

func loadRecordRecycleAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, write bool) (recordAccess, int64, error) {
	revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, write)
	if err != nil {
		return recordAccess{}, 0, err
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: role == "admin", projectEditor: role == "editor", writing: write}
	if err := access.requireRecordRecycleRole(); err != nil {
		return recordAccess{}, 0, err
	}
	if revision == 0 && write {
		return recordAccess{}, 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return access, revision, nil
}

// Recycle admission depends only on the caller's project role.
// Read and mutation callers still check the named record's current action rule.
func (access recordAccess) requireRecordRecycleRole() error {
	if access.admin || access.projectEditor {
		return nil
	}
	return forbidden("project_admin_required", "需要项目管理员权限")
}

func (access recordAccess) loadRecordRecycleTarget(ctx context.Context, recordID string, deleted bool) (workitembiz.Record, error) {
	if !deleted {
		return access.loadLifecycleRecord(ctx, recordID)
	}
	if !access.admin {
		var err error
		if access.writing {
			err = access.requireWritableRecordVisibility(ctx, recordID, authzsql.Deleted)
		} else {
			err = access.checkRecordVisibility(ctx, recordID, authzsql.Deleted)
		}
		if err != nil {
			return workitembiz.Record{}, err
		}
	}
	record, err := scanFullRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted),
		access.actor.TenantID(), access.projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.Record{}, invisibleRecord()
	}
	return record, err
}

func (access recordAccess) authorizeRecordRecycleReplay(ctx context.Context, recordID, action string) error {
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, access.actor.TenantID(), access.projectID, recordID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	if err != nil {
		return err
	}
	record, err := access.loadRecordRecycleTarget(ctx, recordID, deleted)
	if err != nil {
		return err
	}
	if err := access.requireRecordRecycleAction(ctx, record, action, true); err != nil {
		return err
	}
	return access.requireRecordLifecycleTopology(ctx, record, action)
}

// A member delegated the command may have no authority on the other endpoint.
func (access recordAccess) recycleDependencyError(err error, code, message string) error {
	var domain *errs.Error
	if !access.admin && errors.As(err, &domain) && domain.Status == 409 {
		return conflict(code, message)
	}
	return err
}

func (s *Service) checkRecordRecycleChange(ctx context.Context, access recordAccess, record workitembiz.Record, action string,
	earlier []string, selected map[string]workitembiz.Record,
) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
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
		err = s.checkRecordActivationCompatibility(ctx, access, record)
	}
	return access.recycleDependencyError(err, "record_restore_blocked", "此工作项的依赖或配置需要处理，暂时无法恢复")
}

func (s *Service) writeRecordDeleted(ctx context.Context, access recordAccess, record workitembiz.Record) (int64, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	var deletedAt time.Time
	var err error
	record.Revision, deletedAt, err = (recordLifecycleWriter{effects: s.recordWrites}).MarkRecordDeletedTx(ctx, tx, actor.TenantID(), projectID, record.ID, record.Revision, actor.MemberID())
	if errors.Is(err, sql.ErrNoRows) {
		return 0, staleRecordRecycleRevision()
	}
	if err != nil {
		return 0, err
	}
	if s.planningHooks.CleanupDeletedRecordPlanData != nil {
		if err := s.planningHooks.CleanupDeletedRecordPlanData(ctx, tx, actor.TenantID(), projectID, record.ID); err != nil {
			return 0, err
		}
	}
	if err := s.removeRecordSearchDocuments(ctx, tx, actor.TenantID(), projectID, []string{record.ID}); err != nil {
		return 0, err
	}
	return record.Revision, s.appendProjectEvent(ctx, tx, actor, projectID, recordDeletedEvent, recordResource(record), map[string]time.Time{"deletedAt": deletedAt.UTC()})
}

func (s *Service) writeRecordRecovered(ctx context.Context, access recordAccess, record workitembiz.Record) (workitembiz.RecordRecycleBinEntry, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	scanned, err := scanRecordRecycleBinEntry(tx.QueryRowContext(ctx, `SELECT `+recordRecycleBinColumns+` FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NOT NULL`, actor.TenantID(), projectID, record.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordRecycleBinEntry{}, invisibleRecord()
	}
	if err != nil {
		return workitembiz.RecordRecycleBinEntry{}, err
	}
	entry := scanned.entry
	record.Revision, err = (recordLifecycleWriter{effects: s.recordWrites}).MarkRecordRecoveredTx(ctx, tx, actor.TenantID(), projectID, record.ID, record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordRecycleBinEntry{}, staleRecordRecycleRevision()
	}
	if err != nil {
		return workitembiz.RecordRecycleBinEntry{}, err
	}
	if err := s.syncRecordSearchDocumentsBatch(ctx, tx, actor.TenantID(), projectID, []string{record.ID}); err != nil {
		return workitembiz.RecordRecycleBinEntry{}, err
	}
	if err := s.appendProjectEvent(ctx, tx, actor, projectID, recordRecoveredEvent, recordResource(record), map[string]time.Time{"previousDeletedAt": entry.DeletedAt}); err != nil {
		return workitembiz.RecordRecycleBinEntry{}, err
	}
	if s.planningHooks.PlanDeliverableAndSchedule.RecoverTrimmedReviewElement != nil {
		if err := s.planningHooks.PlanDeliverableAndSchedule.RecoverTrimmedReviewElement(ctx, tx, actor, projectID, access.admin, access.writing, record.ID); err != nil {
			return workitembiz.RecordRecycleBinEntry{}, err
		}
	}
	return entry, nil
}

func (s *Service) writeRecordRecycleBin(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitembiz.WorkItemRevision,
	write func(recordAccess) error,
) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !workitembiz.ValidWorkItemID(recordID) {
		return invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if !revision.Valid() {
		return invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	return s.writeRecordRecycleTransaction(ctx, actor, projectID, func(access recordAccess, _ int64) error {
		return write(access)
	})
}

func (s *Service) writeRecordRecycleTransaction(ctx context.Context, actor workitembiz.Actor, projectID string,
	write func(recordAccess, int64) error,
) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		access, revision, err := loadRecordRecycleAccess(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		return write(access, revision)
	})
}

func checkRecordDeletionReferences(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitembiz.Record, earlier []string) error {
	var blocker string
	err := tx.QueryRowContext(ctx, `SELECT CASE
		WHEN EXISTS (SELECT 1 FROM tasks child JOIN records r USING (tenant_id,project_id,id)
			WHERE (child.tenant_id,child.project_id,child.owner_id)=($1,$2,$3) AND r.deleted_at IS NULL
			AND r.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[])))
			THEN '请先删除此工作项下的子任务，包括已归档的子任务'
		WHEN EXISTS (SELECT 1 FROM task_dependencies d JOIN records successor
			ON (successor.tenant_id,successor.project_id,successor.id)=(d.tenant_id,d.project_id,d.task_id)
			WHERE (d.tenant_id,d.project_id,d.predecessor_id)=($1,$2,$3) AND successor.deleted_at IS NULL
			AND successor.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[])))
			THEN '请先解除后续任务对此工作项的依赖'
		WHEN EXISTS (SELECT 1 FROM record_plan_activity_dependencies d
			WHERE (d.tenant_id,d.project_id)=($1,$2) AND $3 IN (d.root_record_id,d.target_record_id,d.predecessor_record_id)
			AND (d.target_record_id<>$3 OR d.predecessor_record_id<>$3))
			OR EXISTS (SELECT 1 FROM cross_project_plan_dependencies d WHERE d.tenant_id=$1
			AND ((d.target_project_id=$2 AND $3 IN (d.target_root_record_id,d.target_record_id))
			OR (d.predecessor_project_id=$2 AND $3 IN (d.predecessor_root_record_id,d.predecessor_record_id))))
			THEN '请先解除此工作项的计划活动依赖'
		WHEN EXISTS (SELECT 1 FROM cross_project_plan_date_rules d WHERE d.tenant_id=$1
			AND ((d.target_project_id=$2 AND $3 IN (d.target_root_record_id,d.target_record_id))
			OR (d.source_project_id=$2 AND $3 IN (d.source_root_record_id,d.source_record_id))))
			THEN '请先解除涉及此工作项的跨项目日期规则'
		WHEN EXISTS (SELECT 1 FROM cross_space_record_links edge WHERE edge.tenant_id=$1
			AND ((edge.source_project_id,edge.source_record_id)=($2,$3) OR (edge.target_project_id,edge.target_record_id)=($2,$3)))
			THEN '请先解除此工作项的跨空间关联'
		WHEN EXISTS (SELECT 1 FROM record_plan_generated_deliverables d
			WHERE (d.tenant_id,d.project_id)=($1,$2) AND d.binding_state='attached' AND $3 IN (d.source_id,d.deliverable_id))
			THEN '此工作项与生成的计划交付物仍有关联'
		WHEN EXISTS (SELECT 1 FROM record_plan_template_date_rules d
			WHERE (d.tenant_id,d.project_id)=($1,$2) AND $3 IN (d.parent_id,d.source_id,d.target_id))
			THEN '此工作项仍被任务模板生成的日期规则引用'
		ELSE '' END`, tenantID, projectID, record.ID, earlier).Scan(&blocker)
	if err != nil {
		return err
	}
	if blocker != "" {
		return conflict("record_delete_blocked", blocker)
	}
	if record.OwnerID == "" {
		return nil
	}
	// Any ancestor's current plan can reference a descendant, including a task
	// that has since been archived. Only the current flow pin uses the override.
	var planReferencesRecord bool
	err = tx.QueryRowContext(ctx, `WITH RECURSIVE owners(id) AS (
		SELECT $3::uuid
		UNION
		SELECT task.owner_id FROM owners
		JOIN tasks task ON (task.tenant_id,task.project_id,task.id)=($1,$2,owners.id)
		WHERE task.owner_id IS NOT NULL
	) SELECT EXISTS (SELECT 1 FROM owners
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,owners.id)
		JOIN LATERAL (
			SELECT revision,flow_config_revision,flow_key,date_rules FROM record_plan_revisions plan
			WHERE (plan.tenant_id,plan.project_id,plan.record_id)=(r.tenant_id,r.project_id,r.id)
			ORDER BY revision DESC LIMIT 1
		) plan ON (plan.flow_config_revision,plan.flow_key) IS NOT DISTINCT FROM (r.flow_config_revision,r.flow_key)
		WHERE plan.date_rules @> jsonb_build_array(jsonb_build_object('sourceRowId',$4::text))
		OR plan.date_rules @> jsonb_build_array(jsonb_build_object('targetRowId',$4::text)))`,
		tenantID, projectID, record.OwnerID, recordPlanRowID(record.ID)).Scan(&planReferencesRecord)
	if err != nil {
		return err
	}
	if planReferencesRecord {
		return conflict("record_delete_blocked", "请先移除此工作项在所属计划表中的日期规则")
	}
	return nil
}

func checkRecoveredRecordReferences(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitembiz.Record, earlier []string) error {
	if record.OwnerID == "" && len(record.PredecessorIDs) == 0 {
		return nil
	}
	var deletedReference bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.deleted_at IS NOT NULL
		AND (r.id=$3 OR r.id=ANY($4::uuid[]))
		AND r.id <> ALL(COALESCE($5::uuid[], ARRAY[]::uuid[])))`, tenantID, projectID,
		sql.NullString{String: record.OwnerID, Valid: record.OwnerID != ""}, record.PredecessorIDs, earlier).Scan(&deletedReference)
	if err != nil {
		return err
	}
	if deletedReference {
		return conflict("record_restore_blocked", "请先恢复此工作项的所属工作项和前置任务")
	}
	return nil
}
