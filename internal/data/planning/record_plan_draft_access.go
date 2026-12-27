package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

func (s *Service) readRecordPlanDraft(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, includeArchived bool, run func(recordPlanDraftAccess) error) error {
	return s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := recordAuthorizationContext(tx, actor, projectID, "record_plan_draft.read")
		if err != nil {
			return err
		}
		form, err := authorizeRecordFormAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), scope.Permission().InstallationScope, false)
		if err != nil {
			return err
		}
		access := newPlanAccess(scope.Transaction(), actor, scope.ProjectID(), s.workItemWriter(), s.projectEvents, s.automationDates)
		access.admin = form.role == "admin"
		access.projectEditor = form.role == "editor"
		authority, err := loadRecordPlanDraftAccess(ctx, scope, access, form.revision, recordID, form.canEdit, includeArchived)
		if err != nil {
			return err
		}
		return run(authority)
	})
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
	edits    []planningbiz.RecordPlanDraftEdit
	revision planningbiz.RecordPlanDraftRevision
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

func (s *Service) writeRecordPlanDraft(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, revision planningbiz.RecordPlanDraftRevision,
	command planDraftCommand, run func(context.Context, recordPlanDraftAccess, recordPlanDraftState) error,
) error {
	if err := planningbiz.ValidateRecordPlanDraftWriter(actor, revision); err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		ctx, draft, state, err := s.loadRecordPlanDraftWrite(ctx, tx, actor, projectID, recordID, revision, command)
		if err != nil {
			return err
		}
		return run(ctx, draft, state)
	})
}

func (s *Service) loadRecordPlanDraftWrite(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, recordID string,
	revision planningbiz.RecordPlanDraftRevision, command planDraftCommand,
) (context.Context, recordPlanDraftAccess, recordPlanDraftState, error) {
	failure := func(err error) (context.Context, recordPlanDraftAccess, recordPlanDraftState, error) {
		return ctx, recordPlanDraftAccess{}, recordPlanDraftState{}, err
	}
	if err := planningbiz.ValidateRecordPlanDraftWriter(actor, revision); err != nil {
		return failure(err)
	}
	subject := actor.Subject
	const permissionID = "record_plan_draft.edit"
	edit, ok := authz.PermissionByID(permissionID)
	if !ok || edit.InstallationScope == "" || edit.AdditionalInstallationScope == "" {
		return failure(authz.ErrInvalidContext)
	}
	var configRevision int64
	var access planAccess
	var err error
	if command == publishPlanDraft && subject.Kind() == authz.Member {
		ctx, access, configRevision, err = s.lockPlanTopologyProject(ctx, tx, actor, projectID, recordPlanDraftPublishForbidden())
	} else {
		configRevision, err = lockPlanProjectRevision(ctx, tx, actor, projectID, edit.InstallationScope, true)
	}
	if err != nil {
		return failure(err)
	}
	scope, err := authz.NewProjectContext(tx, subject, actor.TenantID(), projectID, permissionID)
	if err != nil {
		return failure(err)
	}
	switch {
	case command == publishPlanDraft && subject.Kind() == authz.Member:
		// Complete topology authority is already locked above.
	case subject.Kind() == authz.Installation:
		if err := appInstallationAccess(ctx, tx, actor, scope.Permission().AdditionalInstallationScope, false); err != nil {
			return failure(err)
		}
		access = newPlanAccess(scope.Transaction(), actor, scope.ProjectID(), s.workItemWriter(), s.projectEvents, s.automationDates)
		access.writing = true
	default:
		access, err = s.loadPlanWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
		if err != nil {
			return failure(err)
		}
	}
	if command == savePlanDraft {
		if err := access.lockPlanDraftPermissionGroups(ctx); err != nil {
			return failure(err)
		}
	}
	draft, err := loadRecordPlanDraftAccess(ctx, scope, access, configRevision, recordID, true, false)
	if err != nil {
		return failure(err)
	}
	if err := requireRecordMutable(draft.root); err != nil {
		return failure(err)
	}
	switch command {
	case publishPlanDraft:
		if err := draft.requireDraftAdminCommand("record_plan_draft.publish", recordPlanDraftPublishForbidden()); err != nil {
			return failure(err)
		}
		if err := requirePlanTopology(ctx, scope.Transaction(), scope.Subject().TenantID()); err != nil {
			return failure(err)
		}
	case resetPlanDraft:
		if err := draft.requireDraftAdminCommand("record_plan_draft.reset", recordPlanDraftEditForbidden()); err != nil {
			return failure(err)
		}
	default:
		if !draft.canEdit {
			return failure(recordPlanDraftEditForbidden())
		}
	}
	state, err := draft.loadDraftState(ctx, command != savePlanDraft)
	if err != nil {
		return failure(err)
	}
	if err := state.requireRevision(revision); err != nil {
		return failure(err)
	}
	return ctx, draft, state, nil
}

func loadRecordPlanDraftAccess(ctx context.Context, scope authz.Context[sql.Tx], access planAccess, configRevision int64, rootID string, canWrite, includeArchived bool) (recordPlanDraftAccess, error) {
	result := recordPlanDraftAccess{authorization: scope, access: access, configRevision: configRevision}
	if err := access.requireRecordVisibility(ctx, rootID, !includeArchived); err != nil {
		return result, err
	}
	root, err := lookupRecord(ctx, access.tx, access.tenantID(), access.projectID, rootID, includeArchived)
	if err != nil {
		return result, err
	}
	result.root = root
	if !canWrite || configRevision == 0 || root.ArchivedAt != nil || root.Termination != nil || root.Freeze != nil {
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
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return result, err
	}
	result.flow, err = reader.RecordNodeFlowTx(ctx, access.tx, access.tenantID(), access.projectID, rootID)
	if err != nil {
		return result, err
	}
	result.canEdit, _, err = recordPlanDraftPermissions(ctx, access, root, result.flow)
	if err != nil {
		return result, err
	}
	result.canReset = result.canEdit && access.admin
	if !result.canReset {
		return result, nil
	}
	err = requireTenantAdminTx(ctx, access.tx, access.actor.Subject)
	var denied *errs.Error
	if errors.As(err, &denied) && denied.Code == "tenant_admin_required" {
		return result, nil
	}
	result.canPublish = err == nil
	return result, err
}

func (draft recordPlanDraftAccess) requireDraftAdminCommand(permissionID string, denied error) error {
	if !draft.canEdit {
		return denied
	}
	scope := draft.authorization
	_, err := authz.NewProjectContext(scope.Transaction(), scope.Subject(), scope.Subject().TenantID(), scope.ProjectID(), permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return denied
	}
	if err != nil {
		return err
	}
	if !draft.canReset {
		return denied
	}
	return nil
}

func (draft recordPlanDraftAccess) snapshot(ctx context.Context, head recordPlanDraftHead, direction string) (recordPlanScheduleSnapshot, error) {
	access, root := draft.access, draft.root
	if err := requirePlanTopology(ctx, access.tx, access.tenantID()); err != nil {
		return recordPlanScheduleSnapshot{}, err
	}
	var snapshot recordPlanScheduleSnapshot
	var err error
	if direction != "" {
		snapshot, err = loadRecordPlanScheduleSnapshot(ctx, access, draft.configRevision, root.ID, planningbiz.RecordPlanScheduleInput{Direction: direction})
	} else {
		snapshot, snapshot.scheduleFlow, err = loadRecordPlanSchedulePartRows(ctx, access, root.ID)
		if err == nil {
			snapshot.calendar, err = loadTenantWorkCalendarTx(ctx, access.tx, access.tenantID())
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
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
	var pin *planningmodel.TaskTemplateOwnerNodeWorkflow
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

func (draft recordPlanDraftAccess) requireEdit(ctx context.Context, row planningbiz.RecordPlanRow, duration bool) error {
	if row.Kind == "task" {
		if !row.CanEditTaskDependencies {
			return recordActionForbidden()
		}
		return nil
	}
	if row.IsMilestone {
		return planningbiz.Invalid("invalid_record_milestone_schedule", "请在计划表编辑里程碑截止日")
	}
	if duration || len(restrictedRecordPlanScheduleNodeIDs(draft.flow, []string{row.ID})) > 0 {
		return (recordPlanScheduleSnapshot{root: draft.root}).requireAutoContainmentAccess(ctx, draft.access, []string{row.NodeID})
	}
	return nil
}

type recordPlanDraftProposal struct {
	items        []RecordPlanScheduleItem
	details      map[string]planningbiz.RecordPlanDraftEdit
	dependencies []recordPlanDraftDependencyChange
	hash         string
}

func (draft recordPlanDraftAccess) preview(ctx context.Context, snapshot recordPlanScheduleSnapshot, head recordPlanDraftHead, direction, expectedHash string) (recordPlanDraftProposal, error) {
	proposal := recordPlanDraftProposal{items: []RecordPlanScheduleItem{}}
	rows := indexBy(snapshot.rows, func(row planningbiz.RecordPlanRow) string { return row.ID })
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
	var scheduleEdits []planningbiz.RecordPlanDraftEdit
	for _, edit := range edits {
		if edit.HasSchedule() {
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

func (draft recordPlanDraftAccess) fingerprint(snapshot recordPlanScheduleSnapshot, edits []planningbiz.RecordPlanDraftEdit, revision int64, direction string,
	details map[string]planningbiz.RecordPlanDraftEdit) (string, error) {
	hash, err := snapshot.fingerprint(draft.access, draft.configRevision, planningbiz.RecordPlanScheduleInput{Direction: direction}, true)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(struct {
		Snapshot string
		Revision int64
		Edits    []planningbiz.RecordPlanDraftEdit
		Details  map[string]planningbiz.RecordPlanDraftEdit `json:",omitempty"`
	}{hash, revision, edits, details})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}
