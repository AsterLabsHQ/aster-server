package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const recordBatchTransitionOperation = "batch_transition_records"

func prepareRecordBatchTransition(actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (recordBatchUpdatePlan, error) {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return recordBatchUpdatePlan{}, invalid("invalid_record_batch_transition", "须提供有效的配置修订号和 1 至 50 条工作项")
	}
	items := slices.Clone(input.Items)
	var placed []string
	if input.Placement != nil {
		for _, item := range items {
			placed = append(placed, item.ID)
		}
		if err := validateRecordPlacement(placed, *input.Placement); err != nil {
			return recordBatchUpdatePlan{}, err
		}
	}
	slices.SortFunc(items, func(a, b RecordBatchTransitionItem) int { return strings.Compare(a.ID, b.ID) })
	entries := make([]recordBatchUpdateEntry, 0, len(items))
	for i := range items {
		item := &items[i]
		if !item.Revision.Valid() || !workitembiz.ValidWorkItemID(item.ID) || (i != 0 && items[i-1].ID == item.ID) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_transition", "工作项标识须有效且不重复，须提供有效的工作项修订号")
		}
		if !workitembiz.ConfigIdentifier.MatchString(item.Status) {
			return recordBatchUpdatePlan{}, invalid("invalid_record_batch_transition", "请选择有效的目标状态")
		}
		if err := item.ValidateEdits(); err != nil {
			return recordBatchUpdatePlan{}, err
		}
		if len(item.TransitionValues) == 0 {
			item.TransitionValues = nil
		}
		update, err := normalizeRecordUpdateInput(actor, workitemtx.UpdateRecordTxInput{
			ExpectedConfigRevision: &input.ExpectedConfigRevision,
			Status:                 &item.Status,
			TransitionValues:       item.TransitionValues,
			Values:                 item.Values,
			AssigneeIDs:            item.AssigneeIDs,
		}, true)
		if err != nil {
			return recordBatchUpdatePlan{}, err
		}
		update.batch = true
		update.workItemRevision = item.Revision
		entries = append(entries, recordBatchUpdateEntry{id: item.ID, update: update})
	}
	payload, err := json.Marshal(struct {
		Operation, TenantID, ProjectID, MemberID string
		ConfigRevision                           int64
		Items                                    []RecordBatchTransitionItem
		Placement                                *workitembiz.RecordPlacement `json:",omitempty"`
		Placed                                   []string                     `json:",omitempty"`
	}{recordBatchTransitionOperation, actor.TenantID(), projectID, actor.MemberID(), input.ExpectedConfigRevision, items, input.Placement, placed})
	if err != nil {
		return recordBatchUpdatePlan{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	return recordBatchUpdatePlan{items: entries, configRevision: input.ExpectedConfigRevision,
		operation: recordBatchTransitionOperation, digest: sha256.Sum256(payload), placement: input.Placement, placed: placed}, nil
}

// PreviewRecordBatchTransition dry-runs a batch status transition.
func (s *Service) PreviewRecordBatchTransition(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.RecordBatchUpdatePreview, error) {
	if actor.IsApplication() {
		return workitembiz.RecordBatchUpdatePreview{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchTransition(actor, projectID, input)
	if err != nil {
		return workitembiz.RecordBatchUpdatePreview{}, err
	}
	return s.previewRecordBatchUpdate(ctx, actor, projectID, plan)
}

// ApplyRecordBatchTransition applies a previewed batch status transition.
func (s *Service) ApplyRecordBatchTransition(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchTransitionInput) (workitembiz.WorkItemBatchResult, error) {
	if actor.IsApplication() {
		return workitembiz.WorkItemBatchResult{}, applicationOperationForbidden()
	}
	plan, err := prepareRecordBatchTransition(actor, projectID, input)
	if err != nil {
		return workitembiz.WorkItemBatchResult{}, err
	}
	return s.applyRecordBatchUpdate(ctx, actor, projectID, plan, input.PreviewHash, input.IdempotencyKey)
}

// RecordTransitionTargets checks every direct transition of the selected work
// items without changing them, so that a board can mark the columns of a drag.
func (s *Service) RecordTransitionTargets(ctx context.Context, actor workitembiz.Actor, projectID string, recordIDs []string) (workitembiz.RecordTransitionTargets, error) {
	if actor.IsApplication() {
		return workitembiz.RecordTransitionTargets{}, applicationOperationForbidden()
	}
	if len(recordIDs) == 0 || len(recordIDs) > maxRecordBatchUpdateItems {
		return workitembiz.RecordTransitionTargets{}, invalid("invalid_record_transition_targets", "请选择 1 至 50 条工作项")
	}
	result := workitembiz.RecordTransitionTargets{Items: make([]workitembiz.RecordTransitionTargetItem, 0, len(recordIDs))}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access, err = access.loadRecordFacts(ctx, recordIDs, authzsql.Active, factRequest{targets: true, transitions: s.planningHooks.ReadTransitionGates})
		if err != nil {
			return err
		}
		checker := access.targetReader()
		result.ConfigRevision = revision
		for _, id := range recordIDs {
			item, err := checker.transitionItem(ctx, access, revision, id)
			if err != nil {
				return err
			}
			result.Items = append(result.Items, item)
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordTransitionTargets{}, err
	}
	return result, nil
}

func (s *Service) transitionItem(ctx context.Context, access recordAccess, revision int64, id string) (workitembiz.RecordTransitionTargetItem, error) {
	item := workitembiz.RecordTransitionTargetItem{ID: id, Targets: []workitembiz.RecordTransitionTarget{}}
	var err error
	item.Code, item.Message, err = rejectionReason(s.checkRecordTransitionTargets(ctx, access, revision, &item))
	return item, err
}

func (s *Service) checkRecordTransitionTargets(ctx context.Context, access recordAccess, configRevision int64, item *workitembiz.RecordTransitionTargetItem) error {
	if err := access.requireVisible(ctx, item.ID); err != nil {
		return err
	}
	record, err := access.fullRecord(ctx, item.ID)
	if err != nil {
		return err
	}
	item.Status = record.Status
	if !access.admin && !access.projectEditor {
		return forbidden("project_read_only", "当前成员没有项目写权限")
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	if err := action.require(ctx, access, record, action.policy.Transition, false); err != nil {
		return err
	}
	if err := requireRecordMutable(record); err != nil {
		return err
	}
	item.BatchAllowed, err = action.allows(ctx, access, record, action.policy.BatchUpdate, false)
	if err != nil {
		return err
	}
	if record.HasNodeFlow {
		item.NodeTargets, err = s.recordNodeTargets(ctx, access, configRevision, record)
		return err
	}
	if record.Workflow == nil {
		return nil
	}
	for _, edge := range record.Workflow.Transitions {
		if edge.From != record.Status || edge.To == record.Status ||
			slices.ContainsFunc(item.Targets, func(target workitembiz.RecordTransitionTarget) bool { return target.Status == edge.To }) {
			continue
		}
		var form *configmodel.RecordTransitionForm
		for _, flow := range record.FlowTransitions {
			if flow.From == edge.From && flow.To == edge.To {
				form = flow.Form
			}
		}
		target := workitembiz.RecordTransitionTarget{Status: edge.To, WillArchive: statusArchivesOnEnter(record.Workflow, edge.To), HasForm: form != nil}
		update, err := normalizeRecordUpdateInput(access.actor, workitemtx.UpdateRecordTxInput{
			ExpectedConfigRevision: &configRevision, Revision: record.Revision, Status: &edge.To}, true)
		if err == nil {
			_, err = s.updateRecordInTransaction(ctx, access, configRevision, record.ID, update, true)
		}
		target.Code, target.Message, err = rejectionReason(err)
		if err != nil {
			return err
		}
		if target.Code == "transition_required_field" {
			target.RequiresForm = true
			visibleForm, err := access.visibleTransitionForm(ctx, configRevision, record, form)
			if err != nil {
				return err
			}
			target.Code, target.Message, err = rejectionReason(access.checkMissingFormFields(ctx, record, visibleForm))
			if err != nil {
				return err
			}
		}
		target.Allowed = target.Code == ""
		item.Targets = append(item.Targets, target)
	}
	return nil
}

func (access recordAccess) visibleTransitionForm(ctx context.Context, revision int64, record workitembiz.Record, form *configmodel.RecordTransitionForm) (*configmodel.RecordTransitionForm, error) {
	if form == nil || revision <= 0 {
		return form, nil
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return nil, err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return nil, err
	}
	if !hasDetailFieldConditions(definition, kind.ID) {
		return form, nil
	}
	formID, err := access.facts.detailFormID(ctx, access.tx, access.actor.TenantID(), access.projectID, kind, access.memberID(), record)
	if err != nil {
		return nil, err
	}
	detail := definitionRecordForm(definition, formID)
	return workitemmodel.VisibleTransitionRequirements(form, workitemmodel.HiddenRecordFormFields(detail, record.Values)), nil
}

// checkMissingFormFields tells whether the caller may fill in the required
// fields that the work item does not hold yet.
func (access recordAccess) checkMissingFormFields(ctx context.Context, record workitembiz.Record, form *configmodel.RecordTransitionForm) error {
	return access.checkPinnedFieldWrites(ctx, record, form, missingFormFields(record, form))
}

func missingFormFields(record workitembiz.Record, form *configmodel.RecordTransitionForm) map[string]json.RawMessage {
	missing := make(map[string]json.RawMessage)
	for _, field := range form.Fields {
		if field.Required && !recordFormHasRequiredValue(field, record.Values[field.ID]) {
			missing[field.ID] = nil
		}
	}
	return missing
}

// rejectionReason splits a domain rejection from an error that ends the request.
func rejectionReason(err error) (string, string, error) {
	var domain *errs.Error
	if err == nil || !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
		return "", "", err
	}
	return domain.Code, domain.Message, nil
}

// A transition can reopen or archive a predecessor or a required deliverable.
// Preflight checks every candidate on the original graph. Before committing,
// re-read any dependent starts and finishes together under the same locks.
func (s *Service) recheckTransitionGates(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan) error {
	if plan.operation != recordBatchTransitionOperation || len(plan.items) < 2 {
		return nil
	}
	var changed bool
	var ids []string
	for _, item := range plan.items {
		before, after := access.facts.records[item.id], item.proposed
		if changed && (statusCategory(before.Workflow, before.Status) == "todo" || enteredRecordDone(before, after)) {
			ids = append(ids, item.id)
		}
		if after.ArchivedAt != nil || statusCategory(before.Workflow, before.Status) == "done" && statusCategory(after.Workflow, after.Status) != "done" {
			changed = true
		}
	}
	if len(ids) == 0 {
		return nil
	}
	tenant, project := access.actor.TenantID(), access.projectID
	checks, err := s.planningHooks.ReadTransitionGates(ctx, access.tx, tenant, project, ids, nil)
	if err != nil {
		return err
	}
	for _, item := range plan.items {
		if !slices.Contains(ids, item.id) {
			continue
		}
		before := access.facts.records[item.id]
		if _, err := checks.CheckRecordTransitionPredecessors(ctx, access.tx, tenant, project, before, item.proposed.Status, false); err != nil {
			return err
		}
		if enteredRecordDone(before, item.proposed) {
			if _, err := checks.CheckTaskPlanDeliverablesCompleted(ctx, access.tx, tenant, project, before, false); err != nil {
				return err
			}
		}
	}
	return nil
}
