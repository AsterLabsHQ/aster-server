package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authz"
)

func (s *Store) readRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, run func(recordPlanDraftAccess) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scope, err := recordAuthorizationContext(tx, actor, projectID, "record_plan_draft.read")
	if err != nil {
		return err
	}
	form, err := authorizeRecordFormAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), scope.Permission().InstallationScope, false)
	if err != nil {
		return err
	}
	access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
	access.admin = form.role == "admin"
	access.projectEditor = form.role == "editor"
	authority, err := loadRecordPlanDraftAccess(ctx, scope, access, s.regionalHolidays, form.revision, recordID, form.canEdit)
	if err != nil {
		return err
	}
	if err := run(authority); err != nil {
		return err
	}
	return tx.Commit()
}

type planDraftCommand uint8

const (
	savePlanDraft planDraftCommand = iota
	resetPlanDraft
	publishPlanDraft
)

type recordPlanDraftState struct {
	head     recordPlanDraftHead
	scope    visibleRecordPlanDraftScope
	edits    []RecordPlanDraftEdit
	revision RecordPlanDraftRevision
}

func (draft recordPlanDraftAccess) loadDraftState(ctx context.Context, complete bool) (recordPlanDraftState, error) {
	scope, err := draft.loadVisibleDraftScope(ctx)
	if err != nil {
		return recordPlanDraftState{}, err
	}
	rowIDs := scope.rowIDs()
	if complete {
		rowIDs = nil
	}
	head, err := draft.readDraftCells(ctx, rowIDs, scope.pin)
	if err != nil {
		return recordPlanDraftState{}, err
	}
	edits, err := draft.projectVisibleDraftEdits(ctx, scope, head.cells)
	if err != nil {
		return recordPlanDraftState{}, err
	}
	revision, err := draft.visibleRevision(edits, scope.pin)
	if err != nil {
		return recordPlanDraftState{}, err
	}
	return recordPlanDraftState{head: head, scope: scope, edits: edits, revision: revision}, nil
}

func (s *Store) writeRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, revision RecordPlanDraftRevision,
	command planDraftCommand, run func(context.Context, recordPlanDraftAccess, recordPlanDraftState) error,
) error {
	if !revision.valid() {
		return invalidRecordPlanDraft()
	}
	subject, err := recordAuthorizationSubject(actor)
	if err != nil {
		return err
	}
	const permissionID = "record_plan_draft.edit"
	edit, ok := authz.PermissionByID(permissionID)
	if !ok || edit.InstallationScope == "" || edit.AdditionalInstallationScope == "" {
		return authz.ErrInvalidContext
	}
	execute := func(ctx context.Context, scope authz.Context, access recordAccess, configRevision int64) error {
		if command == savePlanDraft {
			if err := access.lockPlanDraftPermissionGroups(ctx); err != nil {
				return err
			}
		}
		authority, err := loadRecordPlanDraftAccess(ctx, scope, access, s.regionalHolidays, configRevision, recordID, true)
		if err != nil {
			return err
		}
		switch command {
		case publishPlanDraft:
			if err := authority.requireDraftAdminCommand("record_plan_draft.publish", recordPlanDraftPublishForbidden()); err != nil {
				return err
			}
			if err := requirePlanTopology(ctx, scope.Transaction(), scope.Subject().TenantID()); err != nil {
				return err
			}
		case resetPlanDraft:
			if err := authority.requireDraftAdminCommand("record_plan_draft.reset", recordPlanDraftEditForbidden()); err != nil {
				return err
			}
		default:
			if !authority.canEdit {
				return recordPlanDraftEditForbidden()
			}
		}
		state, err := authority.loadDraftState(ctx, command != savePlanDraft)
		if err != nil {
			return err
		}
		if err := state.requireRevision(revision); err != nil {
			return err
		}
		return run(ctx, authority, state)
	}
	if command == publishPlanDraft && subject.Kind() == authz.Member {
		return s.writePlanTopologyProject(ctx, actor, projectID, recordPlanDraftPublishForbidden(),
			func(ctx context.Context, access recordAccess, configRevision int64) error {
				scope, err := authz.NewProjectContext(access.tx, subject, actor.TenantID, projectID, permissionID)
				if err != nil {
					return err
				}
				return execute(ctx, scope, access, configRevision)
			})
	}
	return s.writeProjectWithTenantGuard(ctx, actor, projectID, edit.InstallationScope, true, func(tx *sql.Tx, configRevision int64) error {
		scope, err := authz.NewProjectContext(tx, subject, actor.TenantID, projectID, permissionID)
		if err != nil {
			return err
		}
		access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
		access.writing = true
		if scope.Subject().Kind() == authz.Installation {
			// The project and installation locks already protect the write grant.
			// Recheck read scope before touching the root or draft.
			if err := appInstallationAccess(ctx, tx, actor, scope.Permission().AdditionalInstallationScope, false); err != nil {
				return err
			}
		} else {
			access, err = loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
			if err != nil {
				return err
			}
		}
		return execute(ctx, scope, access, configRevision)
	})
}

func loadRecordPlanDraftAccess(ctx context.Context, scope authz.Context, access recordAccess, holidays RegionalHolidayReader, configRevision int64, rootID string, canWrite bool) (recordPlanDraftAccess, error) {
	result := recordPlanDraftAccess{authorization: scope, access: access, holidays: holidays, configRevision: configRevision}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return result, err
	}
	root, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, rootID)
	if err != nil {
		return result, err
	}
	result.root = root
	if !canWrite || configRevision == 0 {
		return result, nil
	}
	action, err := access.loadRecordActionAccess(ctx, rootID)
	if err != nil {
		return result, err
	}
	canWrite, err = action.allows(ctx, access, root, action.policy.Update, access.writing)
	if err != nil || !canWrite {
		return result, err
	}
	result.flow, err = recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, rootID)
	if err != nil {
		return result, err
	}
	result.canEdit, _, err = recordPlanDraftPermissions(ctx, access, root, result.flow)
	if err != nil {
		return result, err
	}
	// Clearing staged cells does not inspect or mutate the schedule graph.
	result.canReset = result.canEdit && access.admin
	if !result.canReset {
		return result, nil
	}
	err = requireTenantAdmin(ctx, access.tx, access.actor)
	var denied *Error
	if errors.As(err, &denied) && denied.Code == "tenant_admin_required" {
		return result, nil
	}
	result.canPublish = err == nil
	return result, err
}

func (draft recordPlanDraftAccess) requireDraftAdminCommand(permissionID string, forbidden error) error {
	if !draft.canEdit {
		return forbidden
	}
	scope := draft.authorization
	_, err := authz.NewProjectContext(scope.Transaction(), scope.Subject(), scope.Subject().TenantID(), scope.ProjectID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return forbidden
	}
	if err != nil {
		return err
	}
	if !draft.canReset {
		return forbidden
	}
	return nil
}

func (draft recordPlanDraftAccess) snapshot(ctx context.Context, head recordPlanDraftHead, direction string) (recordPlanScheduleSnapshot, error) {
	access, root := draft.access, draft.root
	if err := requirePlanTopology(ctx, access.tx, access.actor.TenantID); err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	var snapshot recordPlanScheduleSnapshot
	var err error
	if direction != "" {
		snapshot, err = loadRecordPlanScheduleSnapshot(ctx, access, draft.holidays, draft.configRevision, root.ID, RecordPlanScheduleInput{Direction: direction})
	} else {
		snapshot, snapshot.scheduleFlow, err = loadRecordPlanSchedulePartRows(ctx, access, root.ID)
		if err == nil {
			snapshot.calendar, err = loadTenantWorkCalendarWithHolidays(ctx, access.tx, draft.holidays, access.actor.TenantID)
		}
	}
	if err != nil {
		return snapshot, err
	}
	if direction == "" || access.writing {
		if err := projectRecordPlanTaskEditAccess(ctx, access, snapshot.rows, access.writing); err != nil {
			return snapshot, err
		}
	}
	return snapshot, draft.requireStoredRows(ctx, snapshot, head.cells)
}

func (draft recordPlanDraftAccess) requireStoredRows(ctx context.Context, snapshot recordPlanScheduleSnapshot, cells []recordPlanDraftCell) error {
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	var pin *taskTemplateOwnerNodeWorkflow
	var nodeRows []string
	for _, cell := range cells {
		row, found := rows[cell.Edit.RowID]
		if !found {
			return incompleteRecordPlanScheduleScope()
		}
		if row.Kind == "node" {
			if pin == nil {
				current, err := loadTaskTemplateOwnerNodeWorkflow(ctx, draft.access, draft.root.ID)
				if err != nil {
					return err
				}
				pin = &current
			}
			if cell.Pin == nil || *cell.Pin != *pin || row.IsMilestone {
				return incompleteRecordPlanScheduleScope()
			}
			nodeRows = append(nodeRows, row.ID)
		}
	}
	return snapshot.requireAutoContainmentAccess(ctx, draft.access, restrictedRecordPlanScheduleNodeIDs(snapshot.scheduleFlow, nodeRows))
}

func (draft recordPlanDraftAccess) requireEdit(ctx context.Context, row RecordPlanRow, duration bool) error {
	if row.Kind == "task" {
		if !row.CanEditTaskDependencies {
			return recordActionForbidden()
		}
		return nil
	}
	if row.IsMilestone {
		return invalid("invalid_record_milestone_schedule", "请在计划表编辑里程碑截止日")
	}
	if duration || len(restrictedRecordPlanScheduleNodeIDs(draft.flow, []string{row.ID})) > 0 {
		return (recordPlanScheduleSnapshot{root: draft.root}).requireAutoContainmentAccess(ctx, draft.access, []string{row.NodeID})
	}
	return nil
}

type recordPlanDraftProposal struct {
	items        []RecordPlanScheduleItem
	details      map[string]RecordPlanDraftEdit
	dependencies []recordPlanDraftDependencyChange
	hash         string
}

func (draft recordPlanDraftAccess) preview(ctx context.Context, snapshot recordPlanScheduleSnapshot, head recordPlanDraftHead, direction, expectedHash string) (recordPlanDraftProposal, error) {
	proposal := recordPlanDraftProposal{items: []RecordPlanScheduleItem{}}
	rows := indexBy(snapshot.rows, func(row RecordPlanRow) string { return row.ID })
	for _, cell := range head.cells {
		if err := draft.requireEdit(ctx, rows[cell.Edit.RowID], cell.Edit.PlannedDuration != nil); err != nil {
			return proposal, err
		}
	}
	edits := head.edits()
	var err error
	proposal.details, err = draft.readDetails(ctx, snapshot, edits, true)
	if err != nil {
		return proposal, err
	}
	if err := requireLiveRecordPlanDraftBases(head.cells, rows, proposal.details); err != nil {
		return proposal, err
	}
	if _, err := draft.planDraftDeliverableChanges(ctx, rows, edits); err != nil {
		return proposal, err
	}
	proposal.dependencies, err = draft.overlayDraftDependencies(ctx, &snapshot, edits, direction != "")
	if err != nil {
		return proposal, err
	}
	var pairs []recordPlanAutoContainmentPair
	if snapshot.autoContainment != nil {
		pairs = snapshot.autoContainment.Pairs
	}
	var scheduleEdits []RecordPlanDraftEdit
	for _, edit := range edits {
		if edit.hasSchedule() {
			scheduleEdits = append(scheduleEdits, edit)
		}
	}
	if len(scheduleEdits) != 0 {
		scope, err := selectRecordPlanDraftScheduleScope(snapshot.rows, snapshot.edges, pairs, scheduleEdits, direction)
		if err != nil {
			return proposal, err
		}
		if err := snapshot.requireAutoContainmentAccess(ctx, draft.access, restrictedRecordPlanScheduleNodeIDs(snapshot.scheduleFlow, scope.relevantRowIDs)); err != nil {
			return proposal, err
		}
	}
	proposal.hash, err = draft.fingerprint(snapshot, edits, head.revision, direction, proposal.details)
	if err != nil {
		return proposal, err
	}
	if expectedHash != "" && proposal.hash != expectedHash {
		return proposal, conflict("stale_record_plan_draft_preview", "草稿预览已失效，请重新预览后发布")
	}
	if len(scheduleEdits) == 0 {
		return proposal, nil
	}
	proposal.items, err = planRecordPlanDraft(ctx, snapshot.calendar, snapshot.rows, snapshot.edges, pairs, scheduleEdits, direction)
	if err != nil {
		return proposal, err
	}
	for _, item := range proposal.items {
		if item.Changed && rows[item.RowID].Kind == "task" && !rows[item.RowID].CanEditTaskDependencies {
			return proposal, recordActionForbidden()
		}
	}
	return proposal, validateRecordPlanMilestoneTaskChanges(ctx, draft.access, snapshot.rows, proposal.items)
}

func (draft recordPlanDraftAccess) fingerprint(snapshot recordPlanScheduleSnapshot, edits []RecordPlanDraftEdit, revision int64, direction string,
	details map[string]RecordPlanDraftEdit) (string, error) {
	hash, err := snapshot.fingerprint(draft.access, draft.configRevision, RecordPlanScheduleInput{Direction: direction}, recordPlanScheduleAlgorithmVersion)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(struct {
		Snapshot string
		Revision int64
		Edits    []RecordPlanDraftEdit
		Details  map[string]RecordPlanDraftEdit `json:",omitempty"`
	}{hash, revision, edits, details})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}
