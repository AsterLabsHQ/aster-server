package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/workitemkit"
)

// RecordCreation is the work item's transaction-bound contribution to the
// create use case. The use case sequences these operations with planning.
type RecordCreation struct {
	service                *Service
	access                 recordAccess
	configRevision         int64
	input                  CreateWorkItemInput
	options                recordCreationOptions
	dateRules              workitemkit.DateRulePlan
	dateRuleProjectsLocked bool

	creation     recordCreation
	initialLinks []Link
}

// RecordCreationCommand coordinates creation on a caller-provided transaction.
type RecordCreationCommand interface {
	Create(context.Context, *RecordCreationRequest) (Record, error)
	Execute(context.Context, *RecordCreation) (Record, string, error)
}

func WithRecordCreation(command RecordCreationCommand) Option {
	return func(s *Service) {
		s.recordCreation = command
	}
}

func (s *Service) runRecordCreation(ctx context.Context, access recordAccess, configRevision int64,
	input CreateWorkItemInput, opts recordCreationOptions, dateRules workitemkit.DateRulePlan, dateRuleProjectsLocked bool,
) (Record, string, error) {
	if s.recordCreation == nil {
		return Record{}, "", errors.New("work item creation use case not configured")
	}
	return s.recordCreation.Execute(ctx, &RecordCreation{
		service: s, access: access, configRevision: configRevision, input: input, options: opts,
		dateRules: dateRules, dateRuleProjectsLocked: dateRuleProjectsLocked,
	})
}

func (c *RecordCreation) Stage(ctx context.Context) (Record, error) {
	if automationExecutionForActor(ctx, c.access.actor) != nil {
		return Record{}, automationkit.AuthorityUnavailable()
	}
	var err error
	c.creation, c.initialLinks, err = c.service.stageRecordWithInitialLinks(ctx, c.access.tx, c.access, c.access.actor,
		c.access.projectID, c.configRevision, c.input, c.options)
	return c.creation.Record, err
}

func (c *RecordCreation) SelectTaskTemplate(ctx context.Context, record Record) (workitemkit.SelectedTaskTemplate, error) {
	selectTemplate := c.service.planningHooks.PlanDeliverableAndSchedule.SelectCreateTaskTemplate
	if selectTemplate == nil {
		return workitemkit.SelectedTaskTemplate{}, nil
	}
	a := c.access
	return selectTemplate(ctx, a.tx, a.actor, a.projectID, a.admin, a.writing, c.configRevision, record, c.input.TaskTemplate)
}

func (c *RecordCreation) Finish(ctx context.Context, holdInitialNode bool) error {
	c.creation.holdInitialNode = holdInitialNode && c.creation.flow != nil && c.creation.flow.NodeFlow != nil
	return c.service.finishRecordWithInitialLinks(ctx, c.access, c.creation, c.initialLinks)
}

func (c *RecordCreation) ApplyTaskTemplate(ctx context.Context, record Record, selected workitemkit.SelectedTaskTemplate,
) (*workitemkit.CreatedTaskTemplateApplication, string, error) {
	apply := c.service.planningHooks.PlanDeliverableAndSchedule.ApplyCreateTaskTemplate
	if apply == nil {
		return nil, "", nil
	}
	a := c.access
	application, err := apply(ctx, a.tx, a.actor, a.projectID, a.admin, a.writing, c.configRevision, record, selected, c.input.TaskTemplate)
	return application, selected.SelectorFieldID, err
}

func (c *RecordCreation) ApplyDateRules(ctx context.Context, record Record) (Record, error) {
	apply := c.service.planningHooks.RecordPendingDateRuleOnCreate.Apply
	if apply == nil || c.creation.flow == nil || c.creation.flow.NodeFlow == nil {
		return record, nil
	}
	a := c.access
	return apply(ctx, a.tx, a.actor, a.projectID, a.admin, a.writing, record, c.creation.flow.NodeFlow, c.dateRules, c.dateRuleProjectsLocked)
}

func (c *RecordCreation) ReconcileAutomaticNodes(ctx context.Context, seeds []string) (bool, error) {
	a := c.access
	changed, err := c.service.reconcileDeliverableAutomaticNodes(ctx, a.tx, a.actor, a.projectID, seeds...)
	return len(changed) != 0, err
}

func (c *RecordCreation) Reload(ctx context.Context, id string) (Record, error) {
	a := c.access
	return findFullRecord(ctx, a.tx, a.actor.TenantID(), a.projectID, id)
}

// RecordCreationRequest holds the validated public command and idempotency scope.
type RecordCreationRequest struct {
	service             *Service
	actor               Actor
	projectID           string
	input               CreateWorkItemInput
	public              bool
	guardedInitialLinks bool
	viewAnchorProject   string
	dateRules           workitemkit.DateRulePlan
	dateRuleProjects    []string
	receiptScope        idempotencyReceiptScope
	digest              [sha256.Size]byte
}

func (r *RecordCreationRequest) LockScope(ctx context.Context, tx *sql.Tx) (RecordCreationScope, error) {
	return r.service.lockRecordCreationScope(ctx, tx, r.actor, r.projectID, r.input.CrossSpaceFieldValues, r.viewAnchorProject, r.dateRuleProjects)
}

func (r *RecordCreationRequest) Authorize(ctx context.Context, locked RecordCreationScope) (*RecordCreation, *Record, error) {
	tx := locked.tx
	access, err := loadRecordWriteAccess(ctx, tx, r.actor, r.projectID)
	if err != nil {
		return nil, nil, err
	}
	if (r.public || r.guardedInitialLinks || r.input.CrossSpaceRelatedView != nil) && r.actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, r.actor, applicationScopeWorkItemsRead, r.public); err != nil {
			return nil, nil, err
		}
	}
	if r.receiptScope.key != "" {
		replay, err := r.replay(ctx, access)
		if err != nil || replay != nil {
			return nil, replay, err
		}
	}
	if r.input.ExpectedConfigRevision != nil && *r.input.ExpectedConfigRevision != locked.revision {
		return nil, nil, conflict("stale_config_revision", "项目配置已更新，请重新加载创建表单后再提交")
	}
	if err := access.checkExpectedRoleDefaultsRevision(ctx, r.input.ExpectedRoleDefaultsRevision); err != nil {
		return nil, nil, err
	}
	if !locked.targetsLocked {
		return nil, nil, crossSpaceLinkUnavailable()
	}
	var opts recordCreationOptions
	if guard := r.input.CrossSpaceRelatedView; guard != nil {
		opts.crossSpaceViewAttachment, err = resolveCrossSpaceViewAttachment(ctx, access, locked.revision, r.input.TypeID, *guard)
		if err != nil {
			return nil, nil, err
		}
	}
	return &RecordCreation{
		service: r.service, access: access, configRevision: locked.revision, input: r.input, options: opts,
		dateRules: r.dateRules, dateRuleProjectsLocked: locked.dateRulesLocked,
	}, nil, nil
}

func (r *RecordCreationRequest) replay(ctx context.Context, access recordAccess) (*Record, error) {
	accepted, err := lookupIdempotencyReceipt(ctx, access.tx, r.receiptScope)
	if err != nil || accepted == nil {
		return nil, err
	}
	var previous createRecordReceipt
	if err := json.Unmarshal(accepted.response, &previous); err != nil {
		return nil, err
	}
	record, err := r.service.projectRecordReplay(ctx, access.tx, access, r.actor.TenantID(), r.projectID, previous.Record, false, previous.TaskTemplateSelectorFieldID)
	if err != nil {
		return nil, err
	}
	if err := accepted.requireHash(r.digest, idempotencyConflictMessage); err != nil {
		return nil, err
	}
	if r.public && !previous.WorkItemRevision.Valid() {
		return nil, errors.New("create work item receipt has no scoped revision")
	}
	record.WorkItemRevision = previous.WorkItemRevision
	return &record, nil
}

func (r *RecordCreationRequest) Complete(ctx context.Context, creation *RecordCreation, record Record, selectorFieldID string) (Record, error) {
	access := creation.access
	result, err := access.projectRecord(ctx, record)
	if err != nil {
		return Record{}, err
	}
	if r.public || r.receiptScope.key != "" {
		result.WorkItemRevision, err = access.workItemRevision(ctx, result.ID, authzsql.NotDeleted)
		if err != nil {
			return Record{}, err
		}
	}
	if r.receiptScope.key != "" {
		receipt := createRecordReceipt{
			Record: recordReceipt(result, record.Values), WorkItemRevision: result.WorkItemRevision, TaskTemplateSelectorFieldID: selectorFieldID,
		}
		if err := saveIdempotencyReceipt(ctx, access.tx, r.receiptScope, r.digest, receipt); err != nil {
			return Record{}, err
		}
	}
	return result, nil
}
