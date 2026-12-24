package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

var errMissingReviewWriter = errors.New("review writer is required")

// SetRecordArchived archives or restores one work item.
func (s *Service) SetRecordArchived(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitembiz.WorkItemRevision, archived bool) (workitembiz.Record, error) {
	if actor.IsApplication() {
		return workitembiz.Record{}, applicationOperationForbidden()
	}
	if !revision.Valid() {
		return workitembiz.Record{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	var result workitembiz.Record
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
		if err := s.checkLifecycleChange(ctx, access, record, archived, nil); err != nil {
			return err
		}
		result, err = s.writeLifecycleChange(ctx, access, record, archived)
		if err != nil {
			return err
		}
		if archived {
			if err := s.reconcileClosedReviewIssues(ctx, access, recordID); err != nil {
				return err
			}
		} else {
			changed, err := s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, recordID)
			if err != nil {
				return err
			}
			if len(changed) != 0 {
				result, err = findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
				if err != nil {
					return err
				}
			}
		}
		result, err = access.projectLifecycleResult(ctx, result)
		return err
	})
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

func (access recordAccess) loadLifecycleRecord(ctx context.Context, recordID string) (workitembiz.Record, error) {
	if err := access.requireVisible(ctx, recordID); err != nil {
		return workitembiz.Record{}, err
	}
	return findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
}

func (access recordAccess) requireLifecycleAction(ctx context.Context, record workitembiz.Record, archived, batch bool) error {
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	if batch {
		if err := action.require(ctx, access, record, action.policy.BatchUpdate, access.writing); err != nil {
			return err
		}
	}
	if archived {
		return action.requireArchive(ctx, access, record)
	}
	return action.require(ctx, access, record, action.policy.Restore, access.writing)
}

// earlier contains only rows whose selected change passed every guard in the plan.
func (s *Service) checkLifecycleChange(ctx context.Context, access recordAccess, record workitembiz.Record, archived bool, earlier []string) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	if archived {
		return access.checkArchive(ctx, record, earlier)
	}
	err := checkRecordRestore(ctx, tx, tenantID, projectID, record, earlier, nil)
	if err == nil {
		err = s.checkRecordActivationCompatibility(ctx, access, record)
	}
	return access.recycleDependencyError(err, "record_unarchive_blocked", "此工作项的依赖或配置需要处理，暂时无法恢复")
}

func (access recordAccess) checkArchive(ctx context.Context, record workitembiz.Record, earlier []string) error {
	err := checkRecordArchiveReferences(ctx, access.tx, access.actor.TenantID(), access.projectID, record, earlier)
	return access.recycleDependencyError(err, "record_archive_blocked", "此工作项仍有依赖，暂时无法归档")
}

func (s *Service) checkRecordActivationCompatibility(ctx context.Context, access recordAccess, record workitembiz.Record) error {
	_, dueDate, _ := scheduleColumns(record.Schedule)
	if s.planningHooks.PlanDeliverableAndSchedule.ValidateRecordMilestoneTaskDue != nil {
		if err := s.planningHooks.PlanDeliverableAndSchedule.ValidateRecordMilestoneTaskDue(ctx, access.tx, access.actor, access.projectID, access.admin, access.writing, record, dueDate); err != nil {
			return err
		}
	}
	if record.HasNodeFlow || len(record.FlowTransitions) > 0 {
		return checkPinnedAttachmentForms(ctx, access.tx, access.actor.TenantID(), access.projectID, record.TypeID, "", record.ID)
	}
	return nil
}

func (s *Service) writeLifecycleChange(ctx context.Context, access recordAccess, record workitembiz.Record, archived bool) (workitembiz.Record, error) {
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
	var err error
	result.Revision, err = (recordLifecycleWriter{effects: s.recordWrites}).SetRecordArchivedAtTx(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID, result.ArchivedAt, record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return workitembiz.Record{}, err
	}
	if err := s.appendProjectEvent(ctx, access.tx, access.actor, access.projectID, eventType, recordResource(result), map[string]time.Time{dateField: eventDate}); err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

func recordArchiveTime() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

func checkRecordArchiveReferences(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitembiz.Record, earlier []string) error {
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

func checkRecordRestore(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record workitembiz.Record, earlier []string, recovered map[string]workitembiz.Record) error {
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
			predecessor, err = findFullRecordIncludingArchived(ctx, tx, tenantID, projectID, id)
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

func (access recordAccess) projectLifecycleResult(ctx context.Context, record workitembiz.Record) (workitembiz.Record, error) {
	result, err := access.projectRecord(ctx, record)
	if err != nil {
		return workitembiz.Record{}, err
	}
	result.WorkItemRevision, err = access.workItemRevision(ctx, record.ID, authzsql.NotDeleted)
	return result, err
}

// Archiving or recycling an issue closes it independently of its status.
// Batch callers invoke this after writing every selected lifecycle change.
func (s *Service) reconcileClosedReviewIssues(ctx context.Context, access recordAccess, issueIDs ...string) error {
	if len(issueIDs) == 0 {
		return nil
	}
	query := s.reviewWriterFor(ctx).ClosedIssueSources
	if query == nil {
		var hasRows bool
		if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id)=($1,$2) AND issue_record_id=ANY($3::uuid[])
		)`, access.actor.TenantID(), access.projectID, issueIDs).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			return errMissingReviewWriter
		}
		return nil
	}
	sources, err := query(ctx, access.tx, access.actor.TenantID(), access.projectID, issueIDs)
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		return nil
	}
	_, err = s.reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, sources...)
	return err
}
