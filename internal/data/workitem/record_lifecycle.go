package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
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
	rule := action.policy.Restore
	if archived {
		rule = action.policy.Archive
	}
	return action.requireLifecycle(ctx, access, record, rule, access.writing)
}

// earlier contains only rows whose selected change passed every guard in the plan.
func (s *Service) checkLifecycleChange(ctx context.Context, access recordAccess, record workitembiz.Record, archived bool, earlier []string) error {
	if archived {
		return checkRecordArchiveWithEarlier(ctx, access, record, earlier)
	}
	return s.checkRecordActivationBlockers(ctx, access, record, earlier, nil, false)
}

// checkRecordActivationBlockers evaluates all visible blockers before hidden ones
// so that two worlds differing only in unreadable dependencies return the same error.
func (s *Service) checkRecordActivationBlockers(ctx context.Context, access recordAccess, record workitembiz.Record,
	earlier []string, recovered map[string]workitembiz.Record, checkDeleted bool,
) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	hiddenBlocked := false
	if checkDeleted {
		if record.OwnerID != "" || len(record.PredecessorIDs) > 0 {
			var visibleDeleted, anyDeleted bool
			err := tx.QueryRowContext(ctx, `SELECT
				EXISTS (SELECT 1 FROM records r
					WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.deleted_at IS NOT NULL
					AND (r.id = $3 OR r.id = ANY($4::uuid[]))
					AND r.id <> ALL(COALESCE($5::uuid[], ARRAY[]::uuid[]))
					AND `+localDeletedRecordVisibleSQL("del_ref", "r.tenant_id", "r.project_id", "r.id", 6, 7)+`),
				EXISTS (SELECT 1 FROM records r
					WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.deleted_at IS NOT NULL
					AND (r.id = $3 OR r.id = ANY($4::uuid[]))
					AND r.id <> ALL(COALESCE($5::uuid[], ARRAY[]::uuid[])))`,
				tenantID, projectID, sql.NullString{String: record.OwnerID, Valid: record.OwnerID != ""},
				record.PredecessorIDs, earlier, access.memberID(), access.admin).Scan(&visibleDeleted, &anyDeleted)
			if err != nil {
				return err
			}
			if visibleDeleted {
				return conflict("record_restore_blocked", "请先恢复此工作项的所属工作项和前置任务")
			}
			if anyDeleted {
				hiddenBlocked = true
			}
		}
		if !access.admin {
			var hiddenTrimmedSource bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM record_plan_generated_deliverables g
				WHERE (g.tenant_id, g.project_id, g.deliverable_id) = ($1, $2, $3) AND g.binding_state = 'trimmed'
				AND NOT `+localRecordVisibleSQL("trim_src", "g.tenant_id", "g.project_id", "g.source_id", 4, 5, authzsql.NotDeleted)+`
			)`, tenantID, projectID, record.ID, access.memberID(), access.admin).Scan(&hiddenTrimmedSource)
			if err != nil {
				return err
			}
			if hiddenTrimmedSource {
				hiddenBlocked = true
			}
		}
	}
	if !checkDeleted || record.ArchivedAt == nil {
		if record.OwnerID != "" {
			activeOwner := recovered[record.OwnerID].ArchivedAt == nil
			ownerVisible := slices.Contains(earlier, record.OwnerID)
			if !ownerVisible {
				err := tx.QueryRowContext(ctx, `SELECT
					EXISTS (SELECT 1 FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3
						AND archived_at IS NULL AND deleted_at IS NULL),
					`+localRecordVisibleSQL("own_vis", "$1", "$2", "$3", 4, 5, authzsql.NotDeleted),
					tenantID, projectID, record.OwnerID, access.memberID(), access.admin).Scan(&activeOwner, &ownerVisible)
				if err != nil {
					return err
				}
			}
			if !activeOwner {
				if ownerVisible {
					return conflict("record_owner_archived", "恢复子任务前请先恢复其所属工作项")
				}
				hiddenBlocked = true
			}
		}
		if statusCategory(record.Workflow, record.Status) != "todo" {
			for _, id := range record.PredecessorIDs {
				predecessor := recovered[id]
				visible := slices.Contains(earlier, id)
				if !visible {
					var err error
					predecessor, err = findFullRecordIncludingArchived(ctx, tx, tenantID, projectID, id)
					if err != nil {
						if checkDeleted && errs.HasCode(err, "record_not_found") {
							hiddenBlocked = true
							continue
						}
						return err
					}
				}
				if predecessor.ArchivedAt != nil && statusCategory(predecessor.Workflow, predecessor.Status) != "done" {
					if !visible {
						if access.admin {
							visible = true
						} else if err := access.checkRecordVisibility(ctx, id, authzsql.NotDeleted); err == nil {
							visible = true
						} else if !errs.HasCode(err, "record_not_found") {
							return err
						}
					}
					if visible {
						return conflict("record_predecessor_archived", "恢复此工作项前请先恢复尚未完成的前置任务")
					}
					hiddenBlocked = true
				}
			}
		}
		_, dueDate, _ := scheduleColumns(record.Schedule)
		if s.planningHooks.PlanDeliverableAndSchedule.ValidateRecordMilestoneTaskDue != nil {
			if err := s.planningHooks.PlanDeliverableAndSchedule.ValidateRecordMilestoneTaskDue(ctx, access.tx, access.actor, access.projectID, access.admin, access.writing, record, dueDate); err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) && domain.Status == 409 {
					visible, checkErr := access.hasVisibleMilestoneTaskConflict(ctx, record.ID, dueDate)
					if checkErr != nil {
						return checkErr
					}
					if visible {
						return err
					}
					hiddenBlocked = true
				} else {
					return err
				}
			}
		}
		if record.HasNodeFlow || len(record.FlowTransitions) > 0 {
			if err := checkPinnedAttachmentForms(ctx, access.tx, access.actor.TenantID(), access.projectID, record.TypeID, "", record.ID); err != nil {
				return err
			}
		}
	}
	if hiddenBlocked {
		return recordLifecycleBlocked()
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

func checkRecordArchiveWithEarlier(ctx context.Context, access recordAccess, record workitembiz.Record, earlier []string) error {
	return checkRecordArchiveWithHidden(ctx, access, record, earlier, false)
}

func checkRecordArchiveWithHidden(ctx context.Context, access recordAccess, record workitembiz.Record, earlier []string, hiddenTransitionBlocker bool) error {
	childComplete := `EXISTS (
		SELECT 1 FROM tasks t JOIN records child USING (tenant_id, project_id, id)
		WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.owner_id = $3 AND child.archived_at IS NULL
		AND child.deleted_at IS NULL
		AND child.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
	)`
	childVisible := `EXISTS (
		SELECT 1 FROM tasks t JOIN records child USING (tenant_id, project_id, id)
		WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.owner_id = $3 AND child.archived_at IS NULL
		AND child.deleted_at IS NULL
		AND child.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
		AND ` + authzsql.RowVisible(authzsql.Table("child"), authzsql.Param(5), authzsql.Param(6), authzsql.Active) + `
	)`
	planDepComplete := `EXISTS (
		SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.target_record_id)=($1,$2,$3) AND d.predecessor_record_id<>$3
		UNION ALL SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id,d.predecessor_record_id)=($1,$2,$3) AND d.target_record_id<>$3
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.target_project_id)=($1,$2) AND (d.target_record_id=$3 OR d.target_root_record_id=$3)
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE (d.tenant_id,d.predecessor_project_id)=($1,$2) AND (d.predecessor_record_id=$3 OR d.predecessor_root_record_id=$3)
	)`
	planDepVisible := `EXISTS (
		SELECT 1 FROM record_plan_activity_dependencies d
		WHERE (d.tenant_id,d.project_id)=($1,$2)
			AND ((d.target_record_id=$3 AND d.predecessor_record_id<>$3) OR (d.predecessor_record_id=$3 AND d.target_record_id<>$3))
			AND ` + localRecordVisibleSQL("lp_root", "d.tenant_id", "d.project_id", "d.root_record_id", 5, 6, authzsql.NotDeleted) + `
			AND ` + localRecordVisibleSQL("lp_tgt", "d.tenant_id", "d.project_id", "d.target_record_id", 5, 6, authzsql.NotDeleted) + `
			AND ` + localRecordVisibleSQL("lp_pred", "d.tenant_id", "d.project_id", "d.predecessor_record_id", 5, 6, authzsql.NotDeleted) + `
			AND ` + localPlanNodeVisibleSQL("lp_tn", "d.tenant_id", "d.project_id", "d.target_record_id", "d.target_node_id", 6) + `
			AND ` + localPlanNodeVisibleSQL("lp_pn", "d.tenant_id", "d.project_id", "d.predecessor_record_id", "d.predecessor_node_id", 6) + `
		UNION ALL SELECT 1 FROM cross_project_plan_dependencies d
		WHERE d.tenant_id=$1
			AND (((d.target_project_id=$2) AND (d.target_record_id=$3 OR d.target_root_record_id=$3))
				OR ((d.predecessor_project_id=$2) AND (d.predecessor_record_id=$3 OR d.predecessor_root_record_id=$3)))
			AND ` + recordVisibleInAnyProjectSQL("cp_tr", "d.tenant_id", "d.target_project_id", "d.target_root_record_id", "", 5, authzsql.NotDeleted) + `
			AND ` + recordVisibleInAnyProjectSQL("cp_t", "d.tenant_id", "d.target_project_id", "d.target_record_id", "d.target_node_id", 5, authzsql.NotDeleted) + `
			AND ` + recordVisibleInAnyProjectSQL("cp_pr", "d.tenant_id", "d.predecessor_project_id", "d.predecessor_root_record_id", "", 5, authzsql.NotDeleted) + `
			AND ` + recordVisibleInAnyProjectSQL("cp_p", "d.tenant_id", "d.predecessor_project_id", "d.predecessor_record_id", "d.predecessor_node_id", 5, authzsql.NotDeleted) + `
	)`
	dependentComplete := `($7::boolean AND EXISTS (
		SELECT 1 FROM task_dependencies d JOIN records successor
		  ON (successor.tenant_id, successor.project_id, successor.id) = (d.tenant_id, d.project_id, d.task_id)
		WHERE d.tenant_id = $1 AND d.project_id = $2 AND d.predecessor_id = $3 AND successor.archived_at IS NULL
		AND successor.deleted_at IS NULL
		AND successor.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
	))`
	dependentVisible := `($7::boolean AND EXISTS (
		SELECT 1 FROM task_dependencies d JOIN records successor
		  ON (successor.tenant_id, successor.project_id, successor.id) = (d.tenant_id, d.project_id, d.task_id)
		WHERE d.tenant_id = $1 AND d.project_id = $2 AND d.predecessor_id = $3 AND successor.archived_at IS NULL
		AND successor.deleted_at IS NULL
		AND successor.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[]))
		AND ` + authzsql.RowVisible(authzsql.Table("successor"), authzsql.Param(5), authzsql.Param(6), authzsql.Active) + `
	))`
	var visibleCode string
	var anyBlocked bool
	err := access.tx.QueryRowContext(ctx, `SELECT
		CASE
			WHEN `+childVisible+` THEN 'record_has_active_children'
			WHEN `+planDepVisible+` THEN 'record_has_plan_activity_dependencies'
			WHEN `+dependentVisible+` THEN 'record_has_active_dependents'
			ELSE ''
		END,
		(`+childComplete+` OR `+planDepComplete+` OR `+dependentComplete+`)`,
		access.actor.TenantID(), access.projectID, record.ID, earlier, access.memberID(), access.admin,
		statusCategory(record.Workflow, record.Status) != "done").Scan(&visibleCode, &anyBlocked)
	if err != nil {
		return err
	}
	switch visibleCode {
	case "record_has_active_children":
		return conflict("record_has_active_children", "请先归档此工作项下尚未归档的子任务")
	case "record_has_plan_activity_dependencies":
		return conflict("record_has_plan_activity_dependencies", "归档前请先解除涉及此工作项的计划活动依赖")
	case "record_has_active_dependents":
		return conflict("record_has_active_dependents", "此工作项仍有未归档的后续任务，请先完成此工作项或归档后续任务")
	}
	if anyBlocked || hiddenTransitionBlocker {
		return recordLifecycleBlocked()
	}
	return nil
}

func isHiddenArchiveTransitionPredecessorBlocker(ctx context.Context, access recordAccess, record workitembiz.Record, err error) (bool, error) {
	var domain *errs.Error
	if !errors.As(err, &domain) {
		return false, nil
	}
	switch domain.Code {
	case "task_predecessors_incomplete", "task_predecessors_incomplete_for_finish":
		if access.admin {
			return false, nil
		}
		kind := "finish_to_start"
		if domain.Code == "task_predecessors_incomplete_for_finish" {
			kind = "finish_to_finish"
		}
		var visible bool
		queryErr := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM task_dependencies d
			JOIN records r ON (r.tenant_id, r.project_id, r.id) = (d.tenant_id, d.project_id, d.predecessor_id)
			`+planningtx.PlanActivityPredecessorFlowSQL+`
			WHERE (d.tenant_id, d.project_id, d.task_id) = ($1, $2, $3) AND d.kind = $4
				AND NOT (`+planningtx.PlanActivityDoneSQL("''")+`)
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("false"), authzsql.NotDeleted)+`
		)`, access.actor.TenantID(), access.projectID, record.ID, kind, access.memberID()).Scan(&visible)
		return !visible, queryErr
	case "plan_activity_predecessors_incomplete_for_start", "plan_activity_predecessors_incomplete_for_finish":
		kind := "finish_to_start"
		if domain.Code == "plan_activity_predecessors_incomplete_for_finish" {
			kind = "finish_to_finish"
		}
		var visible bool
		queryErr := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM (
				SELECT project_id AS predecessor_project_id, predecessor_record_id, predecessor_node_id, kind
				FROM record_plan_activity_dependencies
				WHERE (tenant_id, project_id, target_record_id, target_node_id) = ($1, $2, $3, '')
				UNION ALL
				SELECT predecessor_project_id, predecessor_record_id, predecessor_node_id, kind
				FROM cross_project_plan_dependencies
				WHERE (tenant_id, target_project_id, target_record_id, target_node_id) = ($1, $2, $3, '')
			) d
			JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, d.predecessor_project_id, d.predecessor_record_id)
			`+planningtx.PlanActivityPredecessorFlowSQL+`
			WHERE d.kind = $4
				AND NOT (`+planningtx.PlanActivityDoneSQL("d.predecessor_node_id")+`)
				AND `+recordVisibleInAnyProjectSQL("ap_pred", "$1", "d.predecessor_project_id", "d.predecessor_record_id", "d.predecessor_node_id", 5, authzsql.NotDeleted)+`
		)`, access.actor.TenantID(), access.projectID, record.ID, kind, access.memberID()).Scan(&visible)
		return !visible, queryErr
	default:
		return false, nil
	}
}

func isHiddenArchiveDeliverableBlocker(ctx context.Context, access recordAccess, record workitembiz.Record, err error) (bool, error) {
	if access.admin || (!errs.HasCode(err, "plan_deliverable_incomplete") && !errs.HasCode(err, "plan_deliverable_conclusion_required")) {
		return false, nil
	}
	var visible bool
	queryErr := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_plan_generated_deliverables d
		JOIN records src ON (src.tenant_id, src.project_id, src.id) = (d.tenant_id, d.project_id, d.source_id)
		WHERE (d.tenant_id, d.project_id, d.source_id) = ($1, $2, $3)
			AND d.source_node_id = '' AND d.binding_state = 'attached' AND d.source_config_revision = src.config_revision
			AND `+localRecordVisibleSQL("ad_del", "d.tenant_id", "d.project_id", "d.deliverable_id", 4, 5, authzsql.NotDeleted)+`
	)`, access.actor.TenantID(), access.projectID, record.ID, access.memberID(), access.admin).Scan(&visible)
	return !visible, queryErr
}

func isHiddenArchiveCrossSpaceBlocker(ctx context.Context, access recordAccess, record workitembiz.Record, err error) (bool, error) {
	if !errs.HasCode(err, "cross_space_flow_prerequisite_unmet") {
		return false, nil
	}
	var anyLink, visibleLink bool
	queryErr := access.tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM cross_space_record_links edge WHERE edge.tenant_id = $1
			AND ((edge.source_project_id, edge.source_record_id) = ($2, $3) OR (edge.target_project_id, edge.target_record_id) = ($2, $3))),
		EXISTS (SELECT 1 FROM cross_space_record_links edge
			JOIN cross_space_relations rel ON (rel.tenant_id, rel.id) = (edge.tenant_id, edge.relation_id) AND rel.state = 'active'
			WHERE edge.tenant_id = $1
			AND ((edge.source_project_id, edge.source_record_id) = ($2, $3) OR (edge.target_project_id, edge.target_record_id) = ($2, $3))
			AND `+recordVisibleInAnyProjectSQL("acs_peer", "edge.tenant_id",
		"CASE WHEN (edge.source_project_id, edge.source_record_id) = ($2, $3) THEN edge.target_project_id ELSE edge.source_project_id END",
		"CASE WHEN (edge.source_project_id, edge.source_record_id) = ($2, $3) THEN edge.target_record_id ELSE edge.source_record_id END",
		"", 4, authzsql.Active)+`)`,
		access.actor.TenantID(), access.projectID, record.ID, access.memberID()).Scan(&anyLink, &visibleLink)
	return anyLink && !visibleLink, queryErr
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
