package workitem

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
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

const (
	copyRecordOperation          = "copy_record"
	copySubtaskLimitExceededCode = "copy_subtask_limit_exceeded"

	copySubtaskTreeHead = `WITH RECURSIVE subtask_tree(id, owner_id, rank_key, path) AS (
		SELECT r.id, t.owner_id, COALESCE(r.manual_rank, r.id::text) COLLATE "C", ARRAY[r.id]
		FROM tasks t
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = (t.tenant_id, t.project_id, t.id)
		WHERE (t.tenant_id, t.project_id, t.owner_id) = ($1, $2, $3) AND r.id <> $3 AND `
	copySubtaskTreeMid = `
		UNION ALL
		SELECT r.id, t.owner_id, COALESCE(r.manual_rank, r.id::text) COLLATE "C", subtask_tree.path || r.id
		FROM subtask_tree
		JOIN tasks t ON (t.tenant_id, t.project_id, t.owner_id) = ($1, $2, subtask_tree.id)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = (t.tenant_id, t.project_id, t.id)
		WHERE NOT (r.id = ANY(subtask_tree.path)) AND cardinality(subtask_tree.path) < $6 AND `
	copySubtaskTreeTail = `
	) SELECT id::text, owner_id::text, rank_key FROM subtask_tree LIMIT $7`
)

type copyRecordDroppedRef struct {
	RecordID string `json:"recordId"`
	FieldID  string `json:"fieldId"`
}

type copyRecordReceipt struct {
	createRecordReceipt
	DroppedFields []copyRecordDroppedRef `json:"droppedFields,omitempty"`
}

type recordCopyFieldAccess struct {
	readable bool
	writable bool
}

type recordCopyContext struct {
	definition          configmodel.ProjectDefinition
	kind                configmodel.ProjectWorkItemType
	admin               bool
	fieldAccess         map[string]recordCopyFieldAccess
	activeMembers       map[string]bool
	businessLineActive  bool
	businessLineRouting string
	ownerID             string
	titleOverride       *string
}

type recordCopyPlan struct {
	input           workitembiz.CreateWorkItemInput
	droppedFieldIDs []string
}

type copiedSubtaskEntry struct {
	id      string
	ownerID string
	rankKey string
	record  workitembiz.Record
}

// CopyWorkItem duplicates one work item (and optionally its readable subtask
// tree) inside the same project through the standard creation use case.
func (s *Service) CopyWorkItem(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.CopyWorkItemInput, key string,
) (workitembiz.CopyWorkItemResult, error) {
	if actor.IsApplication() {
		return workitembiz.CopyWorkItemResult{}, applicationOperationForbidden()
	}
	if len(key) > 128 {
		return workitembiz.CopyWorkItemResult{}, invalid("invalid_idempotency_key", "幂等键最多 128 字节")
	}
	var normalizedTitle *string
	if input.Title != nil {
		title, err := workitemmodel.NormalizeTitle(*input.Title)
		if err != nil {
			return workitembiz.CopyWorkItemResult{}, err
		}
		normalizedTitle = &title
	}
	digestBody, err := json.Marshal(struct {
		SourceRecordID  string  `json:"sourceRecordId"`
		Title           *string `json:"title,omitempty"`
		IncludeSubtasks bool    `json:"includeSubtasks,omitempty"`
	}{
		SourceRecordID:  recordID,
		Title:           normalizedTitle,
		IncludeSubtasks: input.IncludeSubtasks,
	})
	if err != nil {
		return workitembiz.CopyWorkItemResult{}, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	if s.recordCreation == nil {
		return workitembiz.CopyWorkItemResult{}, errors.New("work item creation use case not configured")
	}
	scope := newIdempotencyReceiptScope(actor, projectID, copyRecordOperation, key)
	digest := sha256.Sum256(digestBody)

	// Copying subtasks touches multiple items and number series, so start with
	// the exclusive project lock. A single-item copy tries shared first.
	allowShared := !input.IncludeSubtasks
	result, err := s.copyWorkItemTx(ctx, actor, projectID, recordID, normalizedTitle, input.IncludeSubtasks, scope, digest, allowShared)
	if allowShared && errors.Is(err, workitembiz.ErrRecordCreationNeedsExclusiveProject) {
		return s.copyWorkItemTx(ctx, actor, projectID, recordID, normalizedTitle, input.IncludeSubtasks, scope, digest, false)
	}
	return result, err
}

func (s *Service) copyWorkItemTx(ctx context.Context, actor workitembiz.Actor, projectID, sourceID string,
	titleOverride *string, includeSubtasks bool, scope idempotencyReceiptScope, digest [sha256.Size]byte, allowShared bool,
) (workitembiz.CopyWorkItemResult, error) {
	var result workitembiz.CopyWorkItemResult
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if _, err := recordAuthorizationContext(tx, actor, projectID, "work_item.copy"); err != nil {
			return err
		}
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID()); err != nil {
			return err
		}
		var revision int64
		var err error
		if allowShared {
			revision, err = lockSharedRecordCreationProjectRevision(ctx, tx, actor, projectID)
		} else {
			revision, err = lockProjectWriteRevision(ctx, tx, actor, projectID, "", false)
		}
		if err != nil {
			return err
		}
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)
		if scope.key != "" {
			if err := lockIdempotencyReceiptScope(ctx, tx, scope); err != nil {
				return err
			}
			replay, err := s.replayCopyRecord(ctx, access, scope, digest)
			if err != nil || replay != nil {
				if replay != nil {
					result = *replay
				}
				return err
			}
		}
		if err := access.lockRecordForCopy(ctx, sourceID); err != nil {
			return err
		}
		if err := access.requireRecordVisibility(ctx, sourceID, false); err != nil {
			return err
		}
		source, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, sourceID)
		if err != nil {
			return err
		}
		// Check root create authority before probing or reading any subtasks.
		if err := access.loadCreatableRecordType(ctx, source.TypeID, true); err != nil {
			return err
		}

		var subtasks []copiedSubtaskEntry
		if includeSubtasks {
			subtasks, err = access.loadCopyableSubtasks(ctx, source.ID, source.ArchivedAt != nil)
			if err != nil {
				return err
			}
		}

		definition, err := access.projectDefinitions.load(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		rootKind, err := configuredProjectType(definition, source.TypeID)
		if err != nil {
			return err
		}

		allSources := make([]workitembiz.Record, 0, 1+len(subtasks))
		allSources = append(allSources, source)
		for _, sub := range subtasks {
			allSources = append(allSources, sub.record)
		}
		activeMembers, err := loadActiveProjectMembersForCopy(ctx, tx, actor.TenantID(), projectID, definition, allSources)
		if err != nil {
			return err
		}
		activeLines, err := loadActiveBusinessLinesForCopy(ctx, tx, actor.TenantID(), projectID, allSources)
		if err != nil {
			return err
		}

		rootFieldAccess, err := access.loadCopyFieldAccess(ctx, source, rootKind)
		if err != nil {
			return err
		}
		rootLineRouting, rootLineActive := activeLines[source.BusinessLineID]
		rootPlan := planRecordCopy(source, recordCopyContext{
			definition:          definition,
			kind:                rootKind,
			admin:               access.admin,
			fieldAccess:         rootFieldAccess,
			activeMembers:       activeMembers,
			businessLineActive:  rootLineActive,
			businessLineRouting: effectiveCopyBusinessLineRouting(rootKind, source.BusinessLineID, rootLineActive, rootLineRouting),
			titleOverride:       titleOverride,
		})
		if allowShared {
			if len(rootPlan.input.RoleAssignments) > 0 {
				return workitembiz.ErrRecordCreationNeedsExclusiveProject
			}
			share, err := canShareRecordCreationProjectTx(ctx, tx, actor.TenantID(), projectID, revision, source.TypeID, true)
			if err != nil {
				return err
			}
			if !share {
				return workitembiz.ErrRecordCreationNeedsExclusiveProject
			}
		}

		normalizedRoot, err := s.normalizeCreateRecordInput(actor, projectID, rootPlan.input)
		if err != nil {
			return err
		}
		createdRoot, _, err := s.runRecordCreation(ctx, access, revision, normalizedRoot, recordCreationOptions{}, nil, false)
		if err != nil {
			return err
		}

		droppedRefs := make([]copyRecordDroppedRef, 0, len(rootPlan.droppedFieldIDs))
		for _, fid := range rootPlan.droppedFieldIDs {
			droppedRefs = append(droppedRefs, copyRecordDroppedRef{RecordID: createdRoot.ID, FieldID: fid})
		}

		if len(subtasks) > 0 {
			copiedIDs := make(map[string]string, 1+len(subtasks))
			copiedIDs[source.ID] = createdRoot.ID
			for _, sub := range subtasks {
				subKind, err := configuredProjectType(definition, sub.record.TypeID)
				if err != nil {
					return err
				}
				subFieldAccess, err := access.loadCopyFieldAccess(ctx, sub.record, subKind)
				if err != nil {
					return err
				}
				subLineRouting, subLineActive := activeLines[sub.record.BusinessLineID]
				subPlan := planRecordCopy(sub.record, recordCopyContext{
					definition:          definition,
					kind:                subKind,
					admin:               access.admin,
					fieldAccess:         subFieldAccess,
					activeMembers:       activeMembers,
					businessLineActive:  subLineActive,
					businessLineRouting: effectiveCopyBusinessLineRouting(subKind, sub.record.BusinessLineID, subLineActive, subLineRouting),
					ownerID:             copiedIDs[sub.ownerID],
				})
				normalizedSub, err := s.normalizeCreateRecordInput(actor, projectID, subPlan.input)
				if err != nil {
					return err
				}
				createdSub, _, err := s.runRecordCreation(ctx, access, revision, normalizedSub, recordCreationOptions{}, nil, false)
				if err != nil {
					return err
				}
				copiedIDs[sub.id] = createdSub.ID
				for _, fid := range subPlan.droppedFieldIDs {
					droppedRefs = append(droppedRefs, copyRecordDroppedRef{RecordID: createdSub.ID, FieldID: fid})
				}
			}
			createdRoot, err = findFullRecord(ctx, tx, actor.TenantID(), projectID, createdRoot.ID)
			if err != nil {
				return err
			}
		}

		projected, err := access.projectRecord(ctx, createdRoot)
		if err != nil {
			return err
		}
		projected.WorkItemRevision, err = access.workItemRevision(ctx, projected.ID, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		droppedIDs := uniqueDroppedFieldIDs(droppedRefs)
		if scope.key != "" {
			receipt := copyRecordReceipt{
				createRecordReceipt: createRecordReceipt{
					Record:           recordReceipt(projected, createdRoot.Values),
					WorkItemRevision: projected.WorkItemRevision,
				},
				DroppedFields: droppedRefs,
			}
			if err := saveIdempotencyReceipt(ctx, tx, scope, digest, receipt); err != nil {
				return err
			}
		}
		result = workitembiz.CopyWorkItemResult{
			Record:          projected,
			Revision:        projected.WorkItemRevision,
			DroppedFieldIDs: droppedIDs,
		}
		return nil
	})
	if err != nil {
		return workitembiz.CopyWorkItemResult{}, err
	}
	return result, nil
}

func (access recordAccess) lockRecordForCopy(ctx context.Context, recordID string) error {
	if !workitembiz.ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var id string
	err := access.tx.QueryRowContext(ctx, `SELECT r.id FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+
		` FOR SHARE OF r`, access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	return err
}

func (access recordAccess) loadCopyableSubtasks(ctx context.Context, rootID string, includeArchived bool) ([]copiedSubtaskEntry, error) {
	limit := workitembiz.MaxCopySubtasks + 1
	var rows *sql.Rows
	var err error
	if includeArchived {
		rows, err = access.tx.QueryContext(ctx, copySubtaskTreeHead+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+
			copySubtaskTreeMid+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+
			copySubtaskTreeTail,
			access.actor.TenantID(), access.projectID, rootID, access.memberID(), access.admin, limit, limit)
	} else {
		rows, err = access.tx.QueryContext(ctx, copySubtaskTreeHead+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+
			copySubtaskTreeMid+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+
			copySubtaskTreeTail,
			access.actor.TenantID(), access.projectID, rootID, access.memberID(), access.admin, limit, limit)
	}
	discovered, err := scanRows(rows, err, func(row scanner) (copiedSubtaskEntry, error) {
		var entry copiedSubtaskEntry
		err := row.Scan(&entry.id, &entry.ownerID, &entry.rankKey)
		return entry, err
	})
	if err != nil {
		return nil, err
	}
	if len(discovered) > workitembiz.MaxCopySubtasks {
		return nil, invalid(copySubtaskLimitExceededCode, "包含子任务复制时最多支持 100 条子任务")
	}
	if len(discovered) == 0 {
		return nil, nil
	}

	ids := make([]string, len(discovered))
	for i, item := range discovered {
		ids[i] = item.id
	}
	// Lock all source subtasks in ID order so concurrent mutations cannot skew
	// the copied snapshot or invert lock order with ordinary record writes.
	lockRows, err := access.tx.QueryContext(ctx, `SELECT r.id::text FROM records r
		WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id = ANY($3::uuid[])
		ORDER BY r.id FOR SHARE OF r`, access.actor.TenantID(), access.projectID, ids)
	lockedIDs, err := scanRows(lockRows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	visible := make(map[string]bool, len(lockedIDs))
	activeOnly := !includeArchived
	for _, id := range lockedIDs {
		if err := access.requireRecordVisibility(ctx, id, activeOnly); err != nil {
			if errs.HasCode(err, "record_not_found") {
				continue
			}
			return nil, err
		}
		visible[id] = true
	}

	var recRows *sql.Rows
	if includeArchived {
		recRows, err = access.tx.QueryContext(ctx, recordQuery+
			` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND `+
			authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.NotDeleted),
			access.actor.TenantID(), access.projectID, lockedIDs)
	} else {
		recRows, err = access.tx.QueryContext(ctx, recordQuery+
			` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND `+
			authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active),
			access.actor.TenantID(), access.projectID, lockedIDs)
	}
	loaded, err := scanRows(recRows, err, scanFullRecord)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]workitembiz.Record, len(loaded))
	for _, rec := range loaded {
		if visible[rec.ID] {
			byID[rec.ID] = rec
		}
	}

	byParent := make(map[string][]copiedSubtaskEntry)
	for _, item := range discovered {
		rec, ok := byID[item.id]
		if !ok {
			continue
		}
		item.record = rec
		byParent[item.ownerID] = append(byParent[item.ownerID], item)
	}
	ordered := make([]copiedSubtaskEntry, 0, len(byID))
	var visit func(parentID string)
	visit = func(parentID string) {
		children := byParent[parentID]
		slices.SortFunc(children, func(a, b copiedSubtaskEntry) int {
			return cmp.Or(strings.Compare(a.rankKey, b.rankKey), strings.Compare(a.id, b.id))
		})
		for _, child := range children {
			ordered = append(ordered, child)
			visit(child.id)
		}
	}
	visit(rootID)
	return ordered, nil
}

func (s *Service) replayCopyRecord(ctx context.Context, access recordAccess, scope idempotencyReceiptScope, digest [sha256.Size]byte) (*workitembiz.CopyWorkItemResult, error) {
	accepted, err := lookupIdempotencyReceipt(ctx, access.tx, scope)
	if err != nil || accepted == nil {
		return nil, err
	}
	var previous copyRecordReceipt
	if err := json.Unmarshal(accepted.response, &previous); err != nil {
		return nil, err
	}
	record, err := s.projectRecordReplay(ctx, access.tx, access, access.actor.TenantID(), access.projectID, previous.Record, false, previous.TaskTemplateSelectorFieldID)
	if err != nil {
		return nil, err
	}
	if err := accepted.requireHash(digest, idempotencyConflictMessage); err != nil {
		return nil, err
	}
	if !previous.WorkItemRevision.Valid() {
		return nil, errors.New("copy work item receipt has no scoped revision")
	}
	record.WorkItemRevision = previous.WorkItemRevision
	droppedIDs, err := access.projectCopyReplayDroppedFields(ctx, previous.DroppedFields)
	if err != nil {
		return nil, err
	}
	return &workitembiz.CopyWorkItemResult{
		Record:          record,
		Revision:        record.WorkItemRevision,
		DroppedFieldIDs: droppedIDs,
	}, nil
}

func (access recordAccess) projectCopyReplayDroppedFields(ctx context.Context, refs []copyRecordDroppedRef) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if access.admin {
		return uniqueDroppedFieldIDs(refs), nil
	}
	byRecord := make(map[string][]string)
	for _, ref := range refs {
		byRecord[ref.RecordID] = append(byRecord[ref.RecordID], ref.FieldID)
	}
	var visible []string
	for _, recID := range slices.Sorted(maps.Keys(byRecord)) {
		if err := access.checkRecordVisibility(ctx, recID, authzsql.NotDeleted); err != nil {
			if errs.HasCode(err, "record_not_found") {
				continue
			}
			return nil, err
		}
		rec, err := findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, recID)
		if err != nil {
			if errs.HasCode(err, "record_not_found") {
				continue
			}
			return nil, err
		}
		fieldIDs := byRecord[recID]
		policies, err := access.fieldPoliciesFor(ctx, rec.TypeID, fieldIDs)
		if err != nil {
			return nil, err
		}
		for _, fid := range fieldIDs {
			policy, exists := policies[fid]
			if !exists {
				continue
			}
			allowed, err := access.allowsRecordField(ctx, rec, policy.read, false)
			if err != nil {
				return nil, err
			}
			if allowed {
				visible = append(visible, fid)
			}
		}
	}
	slices.Sort(visible)
	return slices.Compact(visible), nil
}

func (access recordAccess) loadCopyFieldAccess(ctx context.Context, source workitembiz.Record, kind configmodel.ProjectWorkItemType) (map[string]recordCopyFieldAccess, error) {
	if access.admin || len(source.Values) == 0 {
		return nil, nil
	}
	policies, err := access.fieldPoliciesFor(ctx, source.TypeID, mapKeys(source.Values))
	if err != nil {
		return nil, err
	}
	bound := make(map[string]bool, len(kind.FieldBindings))
	for _, b := range kind.FieldBindings {
		bound[b.FieldID] = true
	}
	// Non-admin callers cannot pass RoleAssignments at creation, so create-time
	// field write checks run against an empty role roster.
	createProbe := workitembiz.Record{TypeID: source.TypeID}
	result := make(map[string]recordCopyFieldAccess, len(source.Values))
	for id := range source.Values {
		policy, exists := policies[id]
		if !exists {
			continue
		}
		readable, err := access.allowsRecordField(ctx, source, policy.read, access.writing)
		if err != nil {
			return nil, err
		}
		if !readable {
			continue
		}
		var writable bool
		if bound[id] {
			writable, err = access.allowsRecordFieldWrite(ctx, createProbe, policy, access.writing)
			if err != nil {
				return nil, err
			}
		}
		result[id] = recordCopyFieldAccess{readable: true, writable: writable}
	}
	return result, nil
}

func loadActiveProjectMembersForCopy(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	definition configmodel.ProjectDefinition, records []workitembiz.Record,
) (map[string]bool, error) {
	candidates := make(map[string]struct{})
	for _, rec := range records {
		for _, id := range rec.AssigneeIDs {
			candidates[id] = struct{}{}
		}
		for _, members := range rec.RoleAssignments {
			for _, id := range members {
				candidates[id] = struct{}{}
			}
		}
		if kind, err := configuredProjectType(definition, rec.TypeID); err == nil {
			fields := projectTypeFields(definition, kind)
			for fieldID, raw := range rec.Values {
				if field, ok := fields[fieldID]; ok {
					collectNewFieldMembers(candidates, field, nil, raw)
				}
			}
		}
	}
	if len(candidates) == 0 {
		return map[string]bool{}, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
		WHERE (pm.tenant_id, pm.project_id) = ($1, $2) AND pm.member_id = ANY($3::text[])
		AND m.disabled_at IS NULL`, tenantID, projectID, slices.Collect(maps.Keys(candidates)))
	ids, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	active := make(map[string]bool, len(ids))
	for _, id := range ids {
		active[id] = true
	}
	return active, nil
}

func loadActiveBusinessLinesForCopy(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	records []workitembiz.Record,
) (map[string]string, error) {
	seen := make(map[string]struct{})
	for _, rec := range records {
		if rec.BusinessLineID != "" {
			seen[rec.BusinessLineID] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return map[string]string{}, nil
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		tenantID, projectID).Scan(&spaceID); err != nil {
		return nil, err
	}
	dirRev, err := readCreateBusinessLineDirectoryRevision(ctx, tx, tenantID, spaceID, true)
	if err != nil || dirRev == 0 {
		return map[string]string{}, err
	}
	active := make(map[string]string, len(seen))
	for _, lineID := range slices.Sorted(maps.Keys(seen)) {
		routing, _, err := readActiveBusinessLineRouting(ctx, tx, tenantID, spaceID, lineID)
		if err != nil {
			if errs.HasCode(err, "invalid_business_line") {
				continue
			}
			return nil, err
		}
		active[lineID] = routing.key
	}
	return active, nil
}

func effectiveCopyBusinessLineRouting(kind configmodel.ProjectWorkItemType, sourceLineID string, active bool, routing string) string {
	if kind.BusinessLineForm != nil && kind.BusinessLineForm.CreateMode == projectBusinessLineCreateHidden {
		return kind.BusinessLineForm.DefaultRoutingKey
	}
	if sourceLineID != "" && active {
		return routing
	}
	if kind.BusinessLineForm != nil {
		return kind.BusinessLineForm.DefaultRoutingKey
	}
	return ""
}

func uniqueDroppedFieldIDs(refs []copyRecordDroppedRef) []string {
	if len(refs) == 0 {
		return nil
	}
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.FieldID
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// planRecordCopy builds the CreateWorkItemInput for one copied record and lists
// caller-readable field IDs whose values were dropped or could not be copied.
func planRecordCopy(source workitembiz.Record, cfg recordCopyContext) recordCopyPlan {
	title := source.Title
	if cfg.titleOverride != nil {
		title = *cfg.titleOverride
	}
	input := workitembiz.CreateWorkItemInput{
		TypeID:       source.TypeID,
		Title:        title,
		OwnerID:      cfg.ownerID,
		TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
	}
	if source.Schedule != nil {
		copied := *source.Schedule
		if source.Schedule.EstimateMinutes != nil {
			minutes := *source.Schedule.EstimateMinutes
			copied.EstimateMinutes = &minutes
		}
		input.Schedule = &copied
	}
	for _, memberID := range source.AssigneeIDs {
		if cfg.activeMembers[memberID] {
			input.AssigneeIDs = append(input.AssigneeIDs, memberID)
		}
	}
	if source.BusinessLineID != "" && cfg.businessLineActive &&
		(cfg.kind.BusinessLineForm == nil || cfg.kind.BusinessLineForm.CreateMode != projectBusinessLineCreateHidden) {
		input.BusinessLineID = source.BusinessLineID
	}
	if len(cfg.kind.WorkflowSelectionRules) == 0 && source.WorkflowID != "" && slices.Contains(cfg.kind.WorkflowIDs, source.WorkflowID) {
		input.WorkflowID = source.WorkflowID
	}

	currentFields := projectTypeFields(cfg.definition, cfg.kind)
	values := make(map[string]json.RawMessage)
	var dropped []string

	for _, fieldID := range slices.Sorted(maps.Keys(source.Values)) {
		raw := source.Values[fieldID]
		if len(raw) == 0 || recordValueCleared(raw) {
			continue
		}
		access := cfg.fieldAccess[fieldID]
		if !cfg.admin && !access.readable {
			continue
		}
		field, bound := currentFields[fieldID]
		if !bound {
			dropped = append(dropped, fieldID)
			continue
		}
		if field.Kind == formulaFieldKind {
			continue
		}
		if !cfg.admin && !access.writable {
			continue
		}
		if field.Kind == attachmentFieldKind {
			// File bindings are unique per file_id in the project, so attachments
			// cannot be shared across two work items without copying bytes.
			if ids, err := parseAttachmentFieldIDs(raw); err != nil || len(ids) > 0 {
				dropped = append(dropped, fieldID)
			}
			continue
		}
		sanitized, keep, wasDropped := sanitizeCopyFieldValue(field, raw, cfg.activeMembers)
		if keep {
			values[fieldID] = sanitized
		}
		if wasDropped {
			dropped = append(dropped, fieldID)
		}
	}
	if len(values) > 0 {
		input.Values = values
	}

	// Only project administrators can pass explicit RoleAssignments at creation.
	if cfg.admin && len(source.RoleAssignments) > 0 {
		effectiveValues := maps.Clone(values)
		if effectiveValues == nil {
			effectiveValues = make(map[string]json.RawMessage)
		}
		for _, binding := range cfg.kind.FieldBindings {
			if _, ok := effectiveValues[binding.FieldID]; !ok && binding.DefaultValue != nil {
				effectiveValues[binding.FieldID] = binding.DefaultValue
			}
		}
		roleDefs := indexBy(projectWorkflowRoleDefinitions(cfg.definition, cfg.kind), func(r configmodel.ProjectRoleDefinition) string { return r.ID })
		roleAssignments := make(map[string][]string)
		var roleOverrides map[string]bool
		for _, roleID := range cfg.kind.RoleIDs {
			srcMembers := source.RoleAssignments[roleID]
			if len(srcMembers) == 0 {
				continue
			}
			var active []string
			for _, m := range srcMembers {
				if cfg.activeMembers[m] {
					active = append(active, m)
				}
			}
			if len(active) == 0 {
				continue
			}
			if roleDef := roleDefs[roleID]; !roleDef.Multiple && len(active) > 1 {
				active = active[:1]
			}
			policy := cfg.kind.RoleAppearancePolicies[roleID]
			if !roleAppearsByDefault(policy, cfg.businessLineRouting, effectiveValues) {
				if !canOverrideRecordRoleAppearance(policy) {
					continue
				}
				if roleOverrides == nil {
					roleOverrides = make(map[string]bool)
				}
				roleOverrides[roleID] = true
			}
			roleAssignments[roleID] = active
		}
		if len(roleAssignments) > 0 {
			input.RoleAssignments = roleAssignments
		}
		if len(roleOverrides) > 0 {
			input.RoleAppearanceOverrides = roleOverrides
		}
	}

	return recordCopyPlan{input: input, droppedFieldIDs: dropped}
}

func sanitizeCopyFieldValue(field configmodel.Field, raw json.RawMessage, activeMembers map[string]bool) (json.RawMessage, bool, bool) {
	switch field.Kind {
	case "select":
		var id string
		if json.Unmarshal(raw, &id) != nil {
			return nil, false, true
		}
		if slices.ContainsFunc(field.Options, func(opt configmodel.Option) bool { return opt.ID == id }) {
			return raw, true, false
		}
		return nil, false, true

	case "multi_select":
		ids, err := parseFieldIDList(raw)
		if err != nil {
			return nil, false, true
		}
		if len(ids) == 0 {
			return nil, false, false
		}
		valid := make([]string, 0, len(ids))
		for _, id := range ids {
			if slices.ContainsFunc(field.Options, func(opt configmodel.Option) bool { return opt.ID == id }) {
				valid = append(valid, id)
			}
		}
		if len(valid) == len(ids) {
			return raw, true, false
		}
		if len(valid) == 0 {
			return nil, false, true
		}
		encoded, _ := json.Marshal(valid)
		return encoded, true, true

	case "member":
		var id string
		if json.Unmarshal(raw, &id) != nil || !workitembiz.ConfigIdentifier.MatchString(id) || !activeMembers[id] {
			return nil, false, true
		}
		return raw, true, false

	case "multi_member":
		ids, err := parseFieldIDList(raw)
		if err != nil {
			return nil, false, true
		}
		if len(ids) == 0 {
			return nil, false, false
		}
		valid := make([]string, 0, len(ids))
		for _, id := range ids {
			if activeMembers[id] {
				valid = append(valid, id)
			}
		}
		if len(valid) == len(ids) {
			return raw, true, false
		}
		if len(valid) == 0 {
			return nil, false, true
		}
		encoded, _ := json.Marshal(valid)
		return encoded, true, true

	case compoundFieldKind:
		rows, err := parseCompoundFieldRows(raw)
		if err != nil {
			return nil, false, true
		}
		if len(rows) == 0 {
			return nil, false, false
		}
		children := indexBy(field.Children, func(c configmodel.CompoundFieldChild) string { return c.ID })
		dropped := false
		out := make([]map[string]json.RawMessage, 0, len(rows))
		for _, row := range rows {
			nextRow := make(map[string]json.RawMessage, len(row))
			for _, childID := range slices.Sorted(maps.Keys(row)) {
				child, exists := children[childID]
				if !exists {
					dropped = true
					continue
				}
				cell, keepCell, cellDropped := sanitizeCopyFieldValue(child.AsField(), row[childID], activeMembers)
				if cellDropped {
					dropped = true
				}
				if keepCell {
					nextRow[childID] = cell
				}
			}
			rowValid := len(nextRow) > 0
			for _, child := range field.Children {
				if child.Required && nextRow[child.ID] == nil {
					rowValid = false
					break
				}
			}
			if !rowValid {
				dropped = true
				continue
			}
			out = append(out, nextRow)
		}
		if len(out) == 0 {
			return nil, false, true
		}
		if !dropped {
			return raw, true, false
		}
		encoded, _ := json.Marshal(out)
		return encoded, true, true

	case attachmentFieldKind:
		return nil, false, true

	default:
		relaxed := field
		relaxed.Required = false
		if validateSnapshotFieldValue(relaxed, raw) != nil {
			return nil, false, true
		}
		if field.Required && validateSnapshotFieldValue(field, raw) != nil {
			return nil, false, false
		}
		return raw, true, false
	}
}
