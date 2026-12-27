package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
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
	return access.selectedRecord(ctx, recordID, true)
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
	err := access.checkRemoval(ctx, record, earlier, false)
	return access.recycleDependencyError(err, "record_archive_blocked", "此工作项仍有依赖，暂时无法归档")
}

func (s *Service) checkRecordActivationCompatibility(ctx context.Context, access recordAccess, record workitembiz.Record) error {
	_, dueDate, _ := scheduleColumns(record.Schedule)
	publications, err := s.publicationChecks(ctx, access, 0)
	if err != nil {
		return err
	}
	if publications != nil {
		if err := publications.ValidateDue(ctx, record, dueDate); err != nil {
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
	if err := s.writeEvent(ctx, access.tx, access.actor, access.projectID, eventType, recordResource(result), map[string]time.Time{dateField: eventDate}, nil, nil, writtenRecord(access.projectID, result)); err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

func recordArchiveTime() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

// Only earlier successful removals can clear a selected dependency.
func (access recordAccess) checkRemoval(ctx context.Context, record workitembiz.Record, earlier []string, deleting bool) error {
	var refs removalReferences
	if access.facts != nil && access.facts.removals != nil {
		refs = access.facts.removals[record.ID]
		pending := func(id string) bool { return !slices.Contains(earlier, id) }
		refs.activeChildren = refs.activeChildren || slices.ContainsFunc(refs.children, pending)
		refs.activeDependents = refs.activeDependents || slices.ContainsFunc(refs.dependents, pending)
	} else {
		loaded, err := loadRemovalReferences(ctx, access.tx, access.actor.TenantID(), access.projectID, []string{record.ID}, earlier, deleting)
		if err != nil {
			return err
		}
		refs = loaded[record.ID]
	}
	return refs.check(record, deleting)
}

// Only the ordered lifecycle planner excludes the changing records from
// the SQL. Index those edges once so card and transition checks stay constant.
func indexRemovalOrder(refs map[string]removalReferences, changes map[string]workitembiz.Record) {
	for id, record := range changes {
		if parent, ok := refs[record.OwnerID]; ok {
			parent.children = append(parent.children, id)
			refs[record.OwnerID] = parent
		}
		for _, previous := range record.PredecessorIDs {
			if predecessor, ok := refs[previous]; ok {
				predecessor.dependents = append(predecessor.dependents, id)
				refs[previous] = predecessor
			}
		}
	}
}

type removalReferences struct {
	children, dependents                     []string
	deleteBlocker                            string
	activeChildren, linked, activeDependents bool
}

func loadRemovalReferences(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids, earlier []string, deleting bool) (map[string]removalReferences, error) {
	rows, err := tx.QueryContext(ctx, `SELECT target.id, EXISTS (
		SELECT 1 FROM tasks t JOIN records child USING (tenant_id, project_id, id)
		WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.owner_id = target.id AND ($5 OR child.archived_at IS NULL)
		AND child.deleted_at IS NULL
		AND child.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
	), EXISTS (SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.target_record_id)=($1,$2,target.id) AND d.predecessor_record_id<>target.id
		UNION ALL SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.predecessor_record_id)=($1,$2,target.id) AND d.target_record_id<>target.id
		UNION ALL SELECT 1 FROM record_plan_activity_dependencies d
		WHERE $5 AND (d.tenant_id,d.project_id,d.root_record_id)=($1,$2,target.id)
			AND (d.target_record_id<>target.id OR d.predecessor_record_id<>target.id)
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.target_project_id)=($1,$2) AND (d.target_record_id=target.id OR d.target_root_record_id=target.id)
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.predecessor_project_id)=($1,$2) AND (d.predecessor_record_id=target.id OR d.predecessor_root_record_id=target.id)), EXISTS (
		SELECT 1 FROM task_dependencies d JOIN records successor
		  ON (successor.tenant_id, successor.project_id, successor.id) = (d.tenant_id, d.project_id, d.task_id)
		WHERE d.tenant_id = $1 AND d.project_id = $2 AND d.predecessor_id = target.id AND ($5 OR successor.archived_at IS NULL)
		AND successor.deleted_at IS NULL
		AND successor.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
	)
	FROM unnest($3::uuid[]) AS target(id)`, tenantID, projectID, ids, earlier, deleting)
	result := make(map[string]removalReferences, len(ids))
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id string
		var refs removalReferences
		err := row.Scan(&id, &refs.activeChildren, &refs.linked, &refs.activeDependents)
		result[id] = refs
		return struct{}{}, err
	})
	if err == nil && deleting {
		err = loadDeletionBlockers(ctx, tx, tenantID, projectID, ids, result)
	}
	return result, err
}

func (refs removalReferences) check(record workitembiz.Record, deleting bool) error {
	if deleting {
		switch {
		case refs.activeChildren:
			return conflict("record_delete_blocked", "请先删除此工作项下的子任务，包括已归档的子任务")
		case refs.activeDependents:
			return conflict("record_delete_blocked", "请先解除后续任务对此工作项的依赖")
		case refs.linked:
			return conflict("record_delete_blocked", "请先解除此工作项的计划活动依赖")
		case refs.deleteBlocker != "":
			return conflict("record_delete_blocked", refs.deleteBlocker)
		}
		return nil
	}
	if refs.activeChildren {
		return conflict("record_has_active_children", "请先归档此工作项下尚未归档的子任务")
	}
	if refs.linked {
		return conflict("record_has_plan_activity_dependencies", "归档前请先解除涉及此工作项的计划活动依赖")
	}
	if statusCategory(record.Workflow, record.Status) != "done" && refs.activeDependents {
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

const maxRecordLifecycleNoteRunes = 1000

func normalizeRecordLifecycleNote(note string) (string, error) {
	trimmed := strings.TrimSpace(note)
	if !utf8.ValidString(trimmed) || strings.ContainsRune(trimmed, 0) || utf8.RuneCountInString(trimmed) > maxRecordLifecycleNoteRunes {
		return "", invalid("invalid_lifecycle_note", "备注最多 1000 个字符")
	}
	return trimmed, nil
}

// TerminateRecord marks one work item as terminated after verifying rights, revision,
// completion state, configured reasons, and active sub-tasks.
func (s *Service) TerminateRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.TerminateRecordInput) (workitembiz.Record, error) {
	if actor.IsApplication() {
		return workitembiz.Record{}, applicationOperationForbidden()
	}
	if !input.Revision.Valid() {
		return workitembiz.Record{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	if input.ReasonID != "" && !workitembiz.ConfigIdentifier.MatchString(input.ReasonID) {
		return workitembiz.Record{}, invalid("invalid_termination_reason", "请选择当前工作项类型已启用的终止原因")
	}
	note, err := normalizeRecordLifecycleNote(input.Note)
	if err != nil {
		return workitembiz.Record{}, err
	}
	var result workitembiz.Record
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, configRevision int64) error {
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return err
		}
		if !human {
			return forbidden("agent_token_read_only", "智能体身份无权执行此操作")
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		record, err := access.loadLifecycleRecord(ctx, recordID)
		if err != nil {
			return err
		}
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return err
		}
		if err := action.requireArchive(ctx, access, record); err != nil {
			return err
		}
		if record.ArchivedAt != nil {
			return conflict("record_archived", "已归档的工作项不能执行此操作")
		}
		if err := access.requireWorkItemRevision(ctx, recordID, input.Revision); err != nil {
			return err
		}
		result = record
		if record.Termination != nil {
			result, err = access.projectLifecycleResult(ctx, result)
			return err
		}
		if statusCategory(record.Workflow, record.Status) == "done" {
			return conflict("record_already_completed", "已完成的工作项不能终止")
		}
		if err := validateRecordTerminationReason(ctx, access, configRevision, record.TypeID, input.ReasonID); err != nil {
			return err
		}
		if err := checkRecordTerminationChildren(ctx, tx, actor.TenantID(), projectID, record.ID); err != nil {
			return access.recycleDependencyError(err, "record_termination_blocked", "此工作项仍有依赖，暂时无法终止")
		}
		result, err = s.executeRecordTermination(ctx, access, record, input.ReasonID, note)
		if err != nil {
			return err
		}
		result, err = access.projectLifecycleResult(ctx, result)
		return err
	})
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

// executeRecordTermination applies termination side effects (votes, events,
// review issues, plan wakeups, deliverables) inside the caller's transaction.
func (s *Service) executeRecordTermination(ctx context.Context, access recordAccess, record workitembiz.Record, reasonID, note string) (workitembiz.Record, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	result := record
	at := recordArchiveTime()
	result.Termination = &workitembiz.RecordTermination{
		At:       at,
		MemberID: actor.MemberID(),
		ReasonID: reasonID,
		Note:     note,
	}
	var err error
	result.Revision, err = (recordLifecycleWriter{effects: s.recordWrites}).SetRecordTerminatedTx(ctx, tx, actor.TenantID(), projectID, record.ID, result.Termination, record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return workitembiz.Record{}, err
	}
	revoked, err := revokePendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, record.ID, "", 0, "record_terminated")
	if err != nil {
		return workitembiz.Record{}, err
	}
	if err := writeRevokedConsentNotices(ctx, tx, s.notifications, actor.TenantID(), revoked); err != nil {
		return workitembiz.Record{}, err
	}
	if record.HasNodeFlow {
		revokedAttempts, err := invalidateAllRecordNodeVotes(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, record.ID)
		if err != nil {
			return workitembiz.Record{}, err
		}
		if err := s.appendRecordNodeConfirmationsRevoked(ctx, tx, actor, projectID, result, revokedAttempts); err != nil {
			return workitembiz.Record{}, err
		}
	}
	eventData := map[string]any{"terminatedAt": at}
	if reasonID != "" {
		eventData["reasonId"] = reasonID
	}
	if note != "" {
		eventData["note"] = note
	}
	if err := s.writeEvent(ctx, tx, actor, projectID, eventmodel.RecordTerminatedEvent, recordResource(result), eventData, nil, nil, writtenRecord(projectID, result)); err != nil {
		return workitembiz.Record{}, err
	}
	if err := s.reconcileClosedReviewIssues(ctx, access, record.ID); err != nil {
		return workitembiz.Record{}, err
	}
	// Terminated predecessors no longer block downstream nodes or deliverable gates.
	if wake := s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStarts; wake != nil {
		if _, err := wake(ctx, tx, actor, projectID, []string{record.ID}); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if _, err := s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, record.ID); err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

// ResumeRecord clears termination on one work item while preserving any freeze.
func (s *Service) ResumeRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.ResumeRecordInput) (workitembiz.Record, error) {
	if actor.IsApplication() {
		return workitembiz.Record{}, applicationOperationForbidden()
	}
	if !input.Revision.Valid() {
		return workitembiz.Record{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	note, err := normalizeRecordLifecycleNote(input.Note)
	if err != nil {
		return workitembiz.Record{}, err
	}
	var result workitembiz.Record
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return err
		}
		if !human {
			return forbidden("agent_token_read_only", "智能体身份无权执行此操作")
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		record, err := access.loadLifecycleRecord(ctx, recordID)
		if err != nil {
			return err
		}
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return err
		}
		if err := action.require(ctx, access, record, action.policy.Restore, access.writing); err != nil {
			return err
		}
		if record.ArchivedAt != nil {
			return conflict("record_archived", "已归档的工作项不能执行此操作")
		}
		if err := access.requireWorkItemRevision(ctx, recordID, input.Revision); err != nil {
			return err
		}
		result = record
		if record.Termination == nil {
			result, err = access.projectLifecycleResult(ctx, result)
			return err
		}
		moved, err := isRecordMovedSourceTx(ctx, tx, actor.TenantID(), projectID, record.ID)
		if err != nil {
			return err
		}
		if moved {
			return conflict("record_was_moved", "已跨项目移动的工作项不能恢复")
		}
		previousAt := record.Termination.At
		result.Termination = nil
		result.Revision, err = (recordLifecycleWriter{effects: s.recordWrites}).SetRecordTerminatedTx(ctx, tx, actor.TenantID(), projectID, record.ID, nil, record.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
		if err != nil {
			return err
		}
		eventData := map[string]any{"previousTerminatedAt": previousAt}
		if note != "" {
			eventData["note"] = note
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, eventmodel.RecordResumedEvent, recordResource(result), eventData, nil, nil, writtenRecord(projectID, result)); err != nil {
			return err
		}
		if result.Freeze == nil {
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

// FreezeRecord pauses mutations on one work item until it is unfrozen.
func (s *Service) FreezeRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.FreezeRecordInput) (workitembiz.Record, error) {
	return s.setRecordFrozen(ctx, actor, projectID, recordID, input.Revision, input.Note, true)
}

// UnfreezeRecord lifts a freeze on one work item.
func (s *Service) UnfreezeRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.UnfreezeRecordInput) (workitembiz.Record, error) {
	return s.setRecordFrozen(ctx, actor, projectID, recordID, input.Revision, input.Note, false)
}

func (s *Service) setRecordFrozen(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, revision workitembiz.WorkItemRevision, rawNote string, frozen bool) (workitembiz.Record, error) {
	if actor.IsApplication() {
		return workitembiz.Record{}, applicationOperationForbidden()
	}
	if !revision.Valid() {
		return workitembiz.Record{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	note, err := normalizeRecordLifecycleNote(rawNote)
	if err != nil {
		return workitembiz.Record{}, err
	}
	var result workitembiz.Record
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return err
		}
		if !human {
			return forbidden("agent_token_read_only", "智能体身份无权执行此操作")
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if !access.admin && !access.projectEditor {
			return forbidden("project_read_only", "当前成员没有项目写权限")
		}
		record, err := access.loadLifecycleRecord(ctx, recordID)
		if err != nil {
			return err
		}
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return err
		}
		if err := action.require(ctx, access, record, action.policy.Update, access.writing); err != nil {
			return err
		}
		if record.ArchivedAt != nil {
			return conflict("record_archived", "已归档的工作项不能执行此操作")
		}
		if err := access.requireWorkItemRevision(ctx, recordID, revision); err != nil {
			return err
		}
		result = record
		if (record.Freeze != nil) == frozen {
			result, err = access.projectLifecycleResult(ctx, result)
			return err
		}
		var eventType string
		eventData := map[string]any{}
		if frozen {
			at := recordArchiveTime()
			result.Freeze = &workitembiz.RecordFreeze{
				At:       at,
				MemberID: actor.MemberID(),
				Note:     note,
			}
			eventType = eventmodel.RecordFrozenEvent
			eventData["frozenAt"] = at
		} else {
			eventType = eventmodel.RecordUnfrozenEvent
			eventData["previousFrozenAt"] = record.Freeze.At
			result.Freeze = nil
		}
		if note != "" {
			eventData["note"] = note
		}
		result.Revision, err = (recordLifecycleWriter{effects: s.recordWrites}).SetRecordFrozenTx(ctx, tx, actor.TenantID(), projectID, record.ID, result.Freeze, record.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
		if err != nil {
			return err
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, eventType, recordResource(result), eventData, nil, nil, writtenRecord(projectID, result)); err != nil {
			return err
		}
		if !frozen && result.Termination == nil {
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

func validateRecordTerminationReason(ctx context.Context, access recordAccess, configRevision int64, typeID, reasonID string) error {
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, configRevision)
	if err != nil {
		return err
	}
	var reasons []configmodel.TerminationReason
	for _, kind := range definition.Types {
		if kind.ID == typeID {
			reasons = kind.TerminationReasons
			break
		}
	}
	hasEnabled := false
	matchedEnabled := false
	for _, reason := range reasons {
		if reason.Disabled {
			continue
		}
		hasEnabled = true
		if reason.ID == reasonID {
			matchedEnabled = true
		}
	}
	if !hasEnabled {
		if reasonID != "" {
			return invalid("termination_reason_not_allowed", "当前工作项类型未启用终止原因，无需填写原因")
		}
		return nil
	}
	if reasonID == "" {
		return invalid("termination_reason_required", "请选择终止原因")
	}
	if !matchedEnabled {
		return invalid("invalid_termination_reason", "请选择当前工作项类型已启用的终止原因")
	}
	return nil
}

func checkRecordTerminationChildren(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	var activeChildren bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM tasks t
		JOIN records child USING (tenant_id, project_id, id)
		JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (child.tenant_id, child.project_id, child.flow_config_revision, child.type_id, child.flow_key)
		WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.owner_id = $3
		  AND child.archived_at IS NULL AND child.deleted_at IS NULL AND child.terminated_at IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
			WHERE status_definition->>'id' = child.status AND status_definition->>'category' = 'done'
		  )
	)`, tenantID, projectID, recordID).Scan(&activeChildren); err != nil {
		return err
	}
	if activeChildren {
		return conflict("record_has_active_children", "请先完成、终止或归档此工作项下尚未结束的子任务")
	}
	return nil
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
