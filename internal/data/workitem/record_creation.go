package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// RecordCreation is the work item's transaction-bound contribution to the
// create use case. The use case sequences these operations with planning.
type RecordCreation struct {
	service                *Service
	access                 recordAccess
	configRevision         int64
	input                  workitembiz.CreateWorkItemInput
	options                recordCreationOptions
	dateRules              workitemmodel.DateRulePlan
	dateRuleProjectsLocked bool

	creation     recordCreation
	initialLinks []workitembiz.Link
}

func WithRecordCreation(command *workitembiz.CreationUsecase) Option {
	return func(s *Service) { s.recordCreation = command }
}

func (s *Service) runRecordCreation(ctx context.Context, access recordAccess, configRevision int64,
	input workitembiz.CreateWorkItemInput, opts recordCreationOptions, dateRules workitemmodel.DateRulePlan, dateRuleProjectsLocked bool,
) (workitembiz.Record, string, error) {
	if s.recordCreation == nil {
		return workitembiz.Record{}, "", errors.New("work item creation use case not configured")
	}
	return s.recordCreation.Execute(ctx, &RecordCreation{
		service: s, access: access, configRevision: configRevision, input: input, options: opts,
		dateRules: dateRules, dateRuleProjectsLocked: dateRuleProjectsLocked,
	})
}

func (c *RecordCreation) Stage(ctx context.Context) (workitembiz.Record, error) {
	if automationExecutionForActor(ctx, c.access.actor) != nil {
		return workitembiz.Record{}, automationmodel.AuthorityUnavailable()
	}
	var err error
	c.creation, c.initialLinks, err = c.service.stageRecordWithInitialLinks(ctx, c.access.tx, c.access, c.access.actor,
		c.access.projectID, c.configRevision, c.input, c.options)
	return c.creation.Record, err
}

func (c *RecordCreation) SelectTaskTemplate(ctx context.Context, record workitembiz.Record) (workitemmodel.SelectedTaskTemplate, error) {
	selectTemplate := c.service.planningHooks.PlanDeliverableAndSchedule.SelectCreateTaskTemplate
	if selectTemplate == nil {
		return workitemmodel.SelectedTaskTemplate{}, nil
	}
	a := c.access
	return selectTemplate(ctx, a.tx, a.actor, a.projectID, a.admin, a.writing, c.configRevision, record, c.input.TaskTemplate)
}

func (c *RecordCreation) Finish(ctx context.Context, holdInitialNode bool) error {
	c.creation.holdInitialNode = holdInitialNode && c.creation.flow != nil && c.creation.flow.NodeFlow != nil
	return c.service.finishRecordWithInitialLinks(ctx, c.access, c.creation, c.initialLinks)
}

func (c *RecordCreation) ApplyTaskTemplate(ctx context.Context, record workitembiz.Record, selected workitemmodel.SelectedTaskTemplate,
) (*workitemmodel.CreatedTaskTemplateApplication, string, error) {
	apply := c.service.planningHooks.PlanDeliverableAndSchedule.ApplyCreateTaskTemplate
	if apply == nil {
		return nil, "", nil
	}
	a := c.access
	application, err := apply(ctx, a.tx, a.actor, a.projectID, a.admin, a.writing, c.configRevision, record, selected, c.input.TaskTemplate)
	return application, selected.SelectorFieldID, err
}

func (c *RecordCreation) ApplyDateRules(ctx context.Context, record workitembiz.Record) (workitembiz.Record, error) {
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

func (c *RecordCreation) Reload(ctx context.Context, id string) (workitembiz.Record, error) {
	a := c.access
	return findFullRecord(ctx, a.tx, a.actor.TenantID(), a.projectID, id)
}

// RecordCreationRequest holds the validated public command and idempotency scope.
type RecordCreationRequest struct {
	service             *Service
	actor               workitembiz.Actor
	projectID           string
	input               workitembiz.CreateWorkItemInput
	public              bool
	guardedInitialLinks bool
	viewAnchorProject   string
	dateRules           workitemmodel.DateRulePlan
	dateRuleProjects    []string
	receiptScope        idempotencyReceiptScope
	digest              [sha256.Size]byte
}

func (r *RecordCreationRequest) LockScope(ctx context.Context, tx *sql.Tx, allowShared bool) (RecordCreationScope, error) {
	// Explicit role assignments need the exclusive project lock up front
	// so the configuration administrator check cannot upgrade a shared lock.
	shared := allowShared && len(r.input.RoleAssignments) == 0 &&
		r.input.OwnerID == "" && len(r.input.InitialLinks) == 0 &&
		len(r.input.CrossSpaceFieldValues) == 0 && r.input.CrossSpaceRelatedView == nil &&
		len(r.dateRuleProjects) == 0 && (r.input.TaskTemplate == nil || r.input.TaskTemplate.Skip)
	return lockRecordCreationScope(ctx, tx, r.actor, r.projectID, r.input.CrossSpaceFieldValues, r.viewAnchorProject, r.dateRuleProjects, shared)
}

func (r *RecordCreationRequest) Authorize(ctx context.Context, locked RecordCreationScope) (*RecordCreation, *workitembiz.Record, error) {
	tx := locked.tx
	access, err := loadRecordWriteAccess(ctx, tx, r.actor, r.projectID)
	if err != nil {
		return nil, nil, err
	}
	if (r.public || r.guardedInitialLinks || r.input.CrossSpaceRelatedView != nil) && r.actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, r.actor, applicationScopeWorkItemsRead, r.public && !locked.sharedProject); err != nil {
			return nil, nil, err
		}
	}
	if r.receiptScope.key != "" {
		if err := lockIdempotencyReceiptScope(ctx, tx, r.receiptScope); err != nil {
			return nil, nil, err
		}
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
	if locked.sharedProject {
		share, err := canShareRecordCreationProjectTx(ctx, tx, r.actor.TenantID(), r.projectID, locked.revision, r.input.TypeID,
			r.input.TaskTemplate != nil && r.input.TaskTemplate.Skip)
		if err != nil {
			return nil, nil, err
		}
		if !share {
			return nil, nil, workitembiz.ErrRecordCreationNeedsExclusiveProject
		}
	}
	input := r.input
	var opts recordCreationOptions
	if input.PresetID != "" {
		// Replay must survive edits and deletion of the preset.
		access.projectDefinitions = make(recordProjectDefinitions)
		input, opts.initialValues, err = access.applyRecordPreset(ctx, locked.revision, input)
		if err != nil {
			return nil, nil, err
		}
	}
	if guard := input.CrossSpaceRelatedView; guard != nil {
		opts.crossSpaceViewAttachment, err = resolveCrossSpaceViewAttachment(ctx, access, locked.revision, input.TypeID, *guard)
		if err != nil {
			return nil, nil, err
		}
	}
	return &RecordCreation{
		service: r.service, access: access, configRevision: locked.revision, input: input, options: opts,
		dateRules: r.dateRules, dateRuleProjectsLocked: locked.dateRulesLocked,
	}, nil, nil
}

// canShareRecordCreationProjectTx checks the pinned revision before the first
// number allocation. Templates, generated deliverables, and automatic node
// reconciliation can acquire additional number, record, or recipient locks.
func canShareRecordCreationProjectTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	revision int64, typeID string, skipTaskTemplate bool,
) (bool, error) {
	var shared bool
	err := tx.QueryRowContext(ctx, `SELECT
		($5 OR NOT jsonb_path_exists(config.snapshot,
			'$.taskTemplates[*] ? (@.parentTypeId == $type && (@.defaultOnCreate == true || exists(@.createCondition)))',
			jsonb_build_object('type', $4::text)))
		AND NOT EXISTS (
			SELECT 1
			FROM jsonb_path_query(config.definition, '$.types[*] ? (@.id == $type)',
				jsonb_build_object('type', $4::text)) AS kind(value)
			WHERE kind.value @? '$.planDeliverables.generate[0]'
			OR EXISTS (
				SELECT 1 FROM jsonb_path_query(config.definition, '$.workflows[*]') AS flow(value)
				CROSS JOIN LATERAL jsonb_path_query(flow.value, '$.nodeFlow.nodes[*]') AS node(value)
				WHERE (kind.value->'workflowIds') ? (flow.value->>'id')
				AND (node.value @? '$ ? (@.autoCompleteOnDeliverables == true || exists(@.planDeliverables.generate[0]))'
					OR EXISTS (
						SELECT 1 FROM jsonb_path_query(config.definition, '$.nodeResources[*]') AS resource(value)
						WHERE resource.value->>'id' = node.value->>'resourceId'
						AND resource.value @? '$.planDeliverables.generate[0]'
					))
			)
		)
		FROM project_config_revisions config
		WHERE (config.tenant_id, config.project_id, config.revision) = ($1, $2, $3)`,
		tenantID, projectID, revision, typeID, skipTaskTemplate).Scan(&shared)
	if errors.Is(err, sql.ErrNoRows) {
		return false, missing("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	return shared, err
}

func (r *RecordCreationRequest) replay(ctx context.Context, access recordAccess) (*workitembiz.Record, error) {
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

func (r *RecordCreationRequest) Complete(ctx context.Context, creation *RecordCreation, record workitembiz.Record, selectorFieldID string) (workitembiz.Record, error) {
	access := creation.access
	result, err := access.projectRecord(ctx, record)
	if err != nil {
		return workitembiz.Record{}, err
	}
	if r.public || r.receiptScope.key != "" {
		result.WorkItemRevision, err = access.workItemRevision(ctx, result.ID, authzsql.NotDeleted)
		if err != nil {
			return workitembiz.Record{}, err
		}
	}
	if r.receiptScope.key != "" {
		receipt := createRecordReceipt{
			Record: recordReceipt(result, record.Values), WorkItemRevision: result.WorkItemRevision, TaskTemplateSelectorFieldID: selectorFieldID,
		}
		if err := saveIdempotencyReceipt(ctx, access.tx, r.receiptScope, r.digest, receipt); err != nil {
			return workitembiz.Record{}, err
		}
	}
	return result, nil
}

func (request *RecordCreationRequest) WithinCreation(ctx context.Context, allowShared bool, run func(context.Context, workitembiz.Creation) (workitembiz.Record, string, error)) (workitembiz.Record, error) {
	var result workitembiz.Record
	err := request.service.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		locked, err := request.LockScope(ctx, tx, allowShared)
		if err != nil {
			return err
		}
		creation, replay, err := request.Authorize(ctx, locked)
		if err != nil {
			return err
		}
		if replay != nil {
			result = *replay
			return nil
		}
		record, selectorFieldID, err := run(ctx, creation)
		if err != nil {
			return err
		}
		result, err = request.Complete(ctx, creation, record, selectorFieldID)
		return err
	})
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}
