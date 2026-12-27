package workitem

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	typeChangeRequiresAdminCode         = "type_change_requires_administrator"
	typeChangeBlockedCode               = "record_type_change_blocked"
	typeChangeStalePreviewCode          = "stale_workflow_migration_preview"
	typeChangeInvalidPreviewCode        = "invalid_workflow_migration_preview"
	typeChangeBoundTaskCode             = "record_type_change_bound_task"
	typeChangeHasPlanCode               = "record_type_change_has_plan"
	typeChangeReviewDeliverableCode     = "record_type_change_review_deliverable"
	typeChangeOpenReviewIssuesCode      = "record_type_change_open_review_issues"
	typeChangeCrossSpaceLinksCode       = "record_type_change_has_cross_space_links"
	typeChangeMetricSnapshotsCode       = "record_type_change_anchors_metric_snapshots"
	typeChangePlanDependenciesCode      = "record_type_change_plan_dependencies"
	typeChangePlanDateRulesCode         = "record_type_change_plan_date_rules"
	typeChangeActiveAgentRunCode        = "record_type_change_active_agent_run"
	typeChangeArchivedLinkCode          = "record_type_change_archived_link"
	typeChangeWorkTimeIncompatibleCode  = "record_type_change_work_time_incompatible"
	typeChangeMissingRequiredFieldsCode = "record_type_change_missing_required_fields"
	typeChangeBusinessLineRequiredCode  = "record_type_change_business_line_required"
	typeChangeInvalidWorkflowCode       = "invalid_workflow"
	typeChangeDeliverablesBlockedCode   = "record_type_change_deliverables_blocked"
)

type recordTypeChangeExistingLink struct {
	link         workitembiz.Link
	oldRel       configmodel.Relation
	outgoing     bool
	peerID       string
	peerTypeID   string
	peerArchived bool
	peerDeleted  bool
	peerValues   map[string]json.RawMessage
}

type recordTypeChangeLinkMove struct {
	link       workitembiz.Link
	definition configmodel.Relation
	peer       eventmodel.RecordFacts
}

type recordTypeChangePlan struct {
	preview             workitembiz.RecordTypeChangePreview
	blockedErr          error
	collapsedStateBlock bool
	configRevision      int64
	before              workitembiz.Record
	after               workitembiz.Record
	targetKind          configmodel.ProjectWorkItemType
	targetFlow          recordFlowSnapshot
	nodeState           recordNodeState
	nodeAssignees       map[string][]string
	businessLineChanged bool
	businessLineSpaceID string
	attachmentClaims    map[string][]string
	changedFieldIDs     []string
	droppedFieldIDs     []string
	oldLinks            []workitembiz.Link
	movedLinks          []recordTypeChangeLinkMove
}

func newRecordTypeChangePlan(configRevision int64) recordTypeChangePlan {
	return recordTypeChangePlan{
		configRevision: configRevision,
		preview: workitembiz.RecordTypeChangePreview{
			Action:             "blocked",
			AvailableWorkflows: []workitemmodel.RecordWorkflowMigrationOption{},
			AvailableStatuses:  []configmodel.WorkflowStatus{},
			Fields:             []workitemmodel.RecordTypeChangeFieldMappingPreview{},
			MissingFieldIDs:    []string{},
			DroppedLinks:       []workitemmodel.RecordTypeChangeDroppedLink{},
			Issues:             []configmodel.ConfigurationIssue{},
		},
	}
}

func (p *recordTypeChangePlan) block(code, message string) {
	p.preview.Issues = append(p.preview.Issues, configmodel.ConfigurationIssue{Code: code, Message: message})
	if p.blockedErr == nil {
		p.blockedErr = conflict(code, message)
	}
}

// Non-administrators receive one uniform dependency blocker so hidden tasks,
// links, deliverables, or review issues cannot be distinguished by error code.
func (p *recordTypeChangePlan) blockState(admin bool, code, message string) {
	if admin {
		p.block(code, message)
		return
	}
	if !p.collapsedStateBlock {
		p.collapsedStateBlock = true
		p.block(typeChangeBlockedCode, "此工作项当前存在依赖或状态限制，暂时无法变更类型")
	}
}

// PreviewRecordTypeChange dry-runs changing one work item to another type in the same project.
func (s *Service) PreviewRecordTypeChange(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.RecordTypeChangeInput,
) (workitembiz.RecordTypeChangePreview, error) {
	if err := validateRecordTypeChangeActorAndInput(ctx, actor, recordID, input, "", false); err != nil {
		return workitembiz.RecordTypeChangePreview{}, err
	}
	var preview workitembiz.RecordTypeChangePreview
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return err
		}
		if !human {
			return forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
		}
		if role == "viewer" {
			return forbidden("project_read_only", "当前成员没有项目写权限")
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		access := newRecordAccess(tx, actor, projectID)
		access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", false
		plan, err := s.planRecordTypeChange(ctx, access, revision, recordID, input)
		if err != nil {
			return err
		}
		preview = plan.preview
		return nil
	})
	if err != nil {
		return workitembiz.RecordTypeChangePreview{}, err
	}
	return preview, nil
}

// ChangeRecordType changes one work item to another type in the same project after verifying its preview hash.
func (s *Service) ChangeRecordType(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.RecordTypeChangeInput, previewHash string,
) (workitembiz.Record, error) {
	if err := validateRecordTypeChangeActorAndInput(ctx, actor, recordID, input, previewHash, true); err != nil {
		return workitembiz.Record{}, err
	}
	var result workitembiz.Record
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Follow the package lock order: tenant directory, member identities, then project.
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID()); err != nil {
			return err
		}
		revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		access := newRecordAccess(tx, actor, projectID)
		access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", true
		plan, err := s.planRecordTypeChange(ctx, access, revision, recordID, input)
		if err != nil {
			return err
		}
		if plan.blockedErr != nil {
			return plan.blockedErr
		}
		if plan.preview.PreviewHash != previewHash {
			return conflict(typeChangeStalePreviewCode, "类型变更预览已过期，请重新预览")
		}
		result, err = s.applyRecordTypeChange(ctx, access, plan)
		return err
	})
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

func validateRecordTypeChangeActorAndInput(ctx context.Context, actor workitembiz.Actor, recordID string,
	input workitembiz.RecordTypeChangeInput, previewHash string, requireHash bool,
) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return automationmodel.AuthorityUnavailable()
	}
	if actor.Kind() != authz.Member {
		return forbidden("tenant_membership_required", "需要组织成员权限")
	}
	if err := workitemmodel.ValidateTypeChangeInput(recordID, input); err != nil {
		return err
	}
	if requireHash {
		raw, err := hex.DecodeString(previewHash)
		if len(previewHash) != workflowMigrationDigestLength || err != nil || hex.EncodeToString(raw) != previewHash {
			return invalid(typeChangeInvalidPreviewCode, "请提供有效的类型变更预览摘要")
		}
	}
	return nil
}

func (s *Service) planRecordTypeChange(ctx context.Context, access recordAccess, configRevision int64, recordID string,
	input workitembiz.RecordTypeChangeInput,
) (recordTypeChangePlan, error) {
	plan := newRecordTypeChangePlan(configRevision)
	before, isDeleted, err := loadRecordForTypeChange(ctx, access, recordID)
	if err != nil {
		return plan, err
	}
	plan.before = before
	plan.after = before

	action, err := access.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return plan, err
	}
	if isDeleted && !access.admin {
		canSeeDeleted, err := action.allowsRemoval(ctx, access, before, action.policy.Delete, access.writing)
		if err != nil {
			return plan, err
		}
		if !canSeeDeleted {
			return plan, invisibleRecord()
		}
	}
	if err := action.require(ctx, access, before, action.policy.Update, access.writing); err != nil {
		return plan, err
	}
	if err := requireRecordMutable(before); err != nil {
		return plan, err
	}

	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, configRevision)
	if err != nil {
		return plan, err
	}
	kinds := indexBy(definition.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID })
	flows := indexBy(definition.Workflows, func(flow configmodel.ProjectWorkflow) string { return flow.ID })

	targetKind, targetExists := kinds[input.TargetTypeID]
	if targetExists {
		if err := requireTargetTypeCreateAccess(ctx, access, targetKind); err != nil {
			return plan, err
		}
		for _, id := range targetKind.WorkflowIDs {
			plan.preview.AvailableWorkflows = append(plan.preview.AvailableWorkflows, workitemmodel.RecordWorkflowMigrationOption{
				ID: id, Name: flows[id].Name,
			})
		}
	}

	if !isDeleted {
		currentRev, err := access.workItemRevision(ctx, before.ID, authzsql.NotDeleted)
		if err != nil {
			return plan, err
		}
		if input.ExpectedRevision != currentRev {
			return plan, conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
	}

	for _, blocker := range workitemmodel.TypeChangeBlockers(before, isDeleted, input.TargetTypeID, kinds) {
		plan.block(blocker.Code, blocker.Message)
	}
	if plan.blockedErr != nil {
		return plan, nil
	}

	sourceKind := kinds[before.TypeID]
	plan.targetKind = targetKind
	plan.after.TypeID = targetKind.ID

	workflowID := workitemmodel.TypeChangeWorkflowID(input, targetKind)
	targetFlow, err := workitemmodel.BuildRecordFlow(definition, targetKind, workflowID, defaultWorkflow())
	if err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) {
			plan.block(typeChangeInvalidWorkflowCode, domain.Message)
			return plan, nil
		}
		return plan, err
	}
	plan.targetFlow = targetFlow
	plan.preview.TargetWorkflowID = workflowID
	plan.preview.AvailableStatuses = targetFlow.Statuses
	if !targetFlow.WorkTimeCompatible(targetKind.WorkTimeTracking) {
		plan.block(typeChangeWorkTimeIncompatibleCode, "目标工作项类型未开放节点工时登记，不能变更为要求实际工时的流程")
	}

	targetStatusID, statusErr := workitemmodel.ResolveTypeChangeStatus(before.Status, targetFlow, input.TargetStatusID)
	if statusErr != nil {
		plan.block(statusErr.Code, statusErr.Message)
	} else {
		plan.preview.TargetStatusID = targetStatusID
		plan.after.Status = targetStatusID
	}

	sourceFields := projectTypeFields(definition, sourceKind)
	targetFields := projectTypeFields(definition, targetKind)

	_, sourceFlow, err := recordWorkflowMigrationOrigin(ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID)
	if err != nil {
		return plan, err
	}
	activeMembers, err := loadActiveProjectMembersForCopy(ctx, access.tx, access.actor.TenantID(), access.projectID, definition, []workitembiz.Record{before})
	if err != nil {
		return plan, err
	}

	// For non-administrators, check schema-level source field/relation policies
	// and caller-referenced target fields before running kind or value validation
	// so unreadable fields or links are never disclosed via existence or type oracles.
	var targetPolicies map[string]recordFieldAccess
	if !access.admin {
		targetPolicies, err = requireNonAdminTypeChangeSchemaAccess(
			ctx, access, before, targetKind, targetFlow, kinds, definition.Relations,
			sourceFields, targetFields, input.FieldMappings, input.Values, activeMembers,
		)
		if err != nil {
			return plan, err
		}
	}

	fields, err := workitemmodel.PlanTypeChangeFields(before, input, sourceKind, targetKind, sourceFields, targetFields, activeMembers)
	if err != nil {
		return plan, err
	}
	finalValues := fields.Values
	plan.after.Values = finalValues
	plan.preview.Fields = fields.Previews
	plan.droppedFieldIDs = fields.DroppedFieldIDs

	blID, blSpaceID, blRoutingKey, blChanged, blErr, err := resolveTypeChangeBusinessLine(ctx, access, before, targetKind, finalValues)
	if err != nil {
		return plan, err
	}
	if blErr != nil {
		plan.block(blErr.Code, blErr.Message)
	}
	plan.after.BusinessLineID = blID
	plan.businessLineSpaceID = blSpaceID
	plan.businessLineChanged = blChanged

	inactiveRoles := workitemmodel.InactiveRolesForTargetType(targetKind, sourceFlow, before, blRoutingKey, finalValues)
	plan.after.SetInactiveRoleIDs(inactiveRoles)
	plan.after.RoleAssignments = workitemmodel.RetainedTypeChangeRoles(before, workitemmodel.ActiveRecordRoles(targetFlow.Roles, inactiveRoles), activeMembers)

	existingLinks, err := loadRecordLinksForTypeChange(ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID)
	if err != nil {
		return plan, err
	}
	movedLinks, droppedLinks, hasArchivedLink, err := planTypeChangeLinks(
		ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID,
		targetKind.ID, finalValues, definition.Relations, existingLinks,
	)
	if err != nil {
		return plan, err
	}
	plan.oldLinks = make([]workitembiz.Link, 0, len(existingLinks))
	for _, item := range existingLinks {
		plan.oldLinks = append(plan.oldLinks, item.link)
	}
	plan.movedLinks = movedLinks
	plan.preview.DroppedLinks = droppedLinks

	if !access.admin {
		if err := s.checkNonAdminTypeChangeTargetAccess(
			ctx, access, configRevision, plan.after, targetPolicies,
			fields.Targets, input.Values, existingLinks, movedLinks, &plan,
		); err != nil {
			return plan, err
		}
	}

	if err := validateTypeChangeCallerValues(ctx, access, targetFields, input.Values, fields.RetainedAttachments, finalValues, &plan); err != nil {
		return plan, err
	}

	form := definitionRecordForm(definition, targetKind.CreateFormID)
	if err := workitemmodel.ValidateRecordFormWrites(form, fields.InitialValues, finalValues, input.Values); err != nil {
		return plan, access.describeFieldError(ctx, plan.after, nil, err)
	}
	missingFieldIDs := workitemmodel.MissingTypeChangeFields(form, targetKind, targetFields, finalValues)
	if !access.admin {
		for _, id := range missingFieldIDs {
			policy, ok := targetPolicies[id]
			if !ok {
				return plan, typeChangeRequiresAdmin()
			}
			allowed, err := access.allowsRecordFieldWrite(ctx, plan.after, policy, access.writing)
			if err != nil {
				return plan, err
			}
			if !allowed {
				return plan, typeChangeRequiresAdmin()
			}
		}
	}
	plan.preview.MissingFieldIDs = missingFieldIDs
	if len(missingFieldIDs) > 0 {
		plan.block(typeChangeMissingRequiredFieldsCode, "目标类型还有必填字段未填写")
	}

	if hasArchivedLink {
		plan.blockState(access.admin, typeChangeArchivedLinkCode, "关联包含已归档工作项，请先恢复或解除关联后再变更类型")
	}

	if err := checkRecordTypeChangeStateBlockers(ctx, access, before.ID, &plan); err != nil {
		return plan, err
	}

	if statusErr == nil {
		if err := s.checkTypeChangeStatusPrerequisites(ctx, access, before, targetFlow, targetStatusID, &plan); err != nil {
			return plan, err
		}
	}

	nodeState, err := planTypeChangeNodeState(ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID, sourceFlow, targetFlow)
	if err != nil {
		return plan, err
	}
	plan.nodeState = nodeState

	if targetFlow.NodeFlow != nil {
		plan.nodeAssignees, err = access.planRecordNodeAssigneeDefaults(ctx, targetFlow, plan.after, blRoutingKey)
		if err != nil {
			return plan, err
		}
	}

	if !access.admin {
		if err := access.checkProspectiveRecordAudience(ctx, plan.after); err != nil {
			return plan, err
		}
	}

	changedIDs := make([]string, 0)
	for _, fieldID := range slices.Sorted(maps.Keys(targetFields)) {
		if targetFields[fieldID].Kind == formulaFieldKind {
			continue
		}
		if !jsonValuesEqual(before.Values[fieldID], finalValues[fieldID]) {
			changedIDs = append(changedIDs, fieldID)
		}
	}
	plan.changedFieldIDs = changedIDs

	targetFlow.Apply(&plan.after, workflowID)
	plan.after.Revision = before.Revision + 1

	if src, needed := typeChangeDeliverableSource(plan); needed && len(plan.preview.Issues) == 0 {
		if validate := s.planningHooks.PlanDeliverableAndSchedule.ValidatePlanDeliverableGeneration; validate != nil {
			remaining := maxGeneratedPlanDeliverables
			if err := validate(ctx, access.tx, access.actor, access.projectID, access.admin, access.writing, src, &remaining, false); err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) {
					plan.blockState(access.admin, typeChangeDeliverablesBlockedCode, domain.Message)
				} else {
					return plan, err
				}
			}
		}
	}

	if len(plan.preview.Issues) == 0 {
		plan.preview.Action = "change"
		hash, err := computeRecordTypeChangePreviewHash(access, configRevision, before, input, plan)
		if err != nil {
			return plan, err
		}
		plan.preview.PreviewHash = hash
	}
	return plan, nil
}

func loadRecordForTypeChange(ctx context.Context, access recordAccess, recordID string) (workitembiz.Record, bool, error) {
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM records
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, recordID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.Record{}, false, invisibleRecord()
	}
	if err != nil {
		return workitembiz.Record{}, false, err
	}
	rec, err := access.loadRecordRecycleTarget(ctx, recordID, deleted)
	return rec, deleted, err
}

func requireTargetTypeCreateAccess(ctx context.Context, access recordAccess, target configmodel.ProjectWorkItemType) error {
	if access.admin {
		return nil
	}
	readable, err := access.canReadTypeGroups(ctx, target.ReadGroupIDs, access.writing)
	if err != nil {
		return err
	}
	if !readable {
		return forbidden("record_type_access_forbidden", "当前身份无法访问此工作项类型")
	}
	var createRule *configmodel.WorkItemActionRule
	if target.ActionPolicy != nil {
		createRule = target.ActionPolicy.Create
	}
	allowed, err := access.allowsCreateAction(ctx, createRule, access.writing)
	if err != nil {
		return err
	}
	if !allowed {
		return recordActionForbidden()
	}
	return nil
}

func validateTypeChangeCallerValues(
	ctx context.Context,
	access recordAccess,
	targetFields map[string]configmodel.Field,
	callerValues map[string]json.RawMessage,
	attachmentRetained map[string]map[string]bool,
	finalValues map[string]json.RawMessage,
	plan *recordTypeChangePlan,
) error {
	members := make(map[string]struct{})
	for _, fieldID := range slices.Sorted(maps.Keys(callerValues)) {
		raw := callerValues[fieldID]
		if recordValueCleared(raw) {
			continue
		}
		collectNewFieldMembers(members, targetFields[fieldID], nil, raw)
	}
	if err := validateNewFieldMembers(ctx, access.tx, access.actor.TenantID(), access.projectID, members); err != nil {
		return err
	}

	claims := make(map[string][]string)
	seenFile := make(map[string]bool)
	for _, fieldID := range slices.Sorted(maps.Keys(targetFields)) {
		field := targetFields[fieldID]
		if field.Kind != attachmentFieldKind {
			continue
		}
		raw := finalValues[fieldID]
		if len(raw) == 0 || recordValueCleared(raw) {
			continue
		}
		ids, err := parseAttachmentFieldIDs(raw)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if seenFile[id] {
				return invalidAttachmentReference()
			}
			seenFile[id] = true
		}
		if _, supplied := callerValues[fieldID]; supplied {
			if err := previewRecordTypeChangeAttachments(ctx, access.tx, access.actor, access.projectID, attachmentRetained[fieldID], ids); err != nil {
				return err
			}
		}
		claims[fieldID] = ids
	}
	plan.attachmentClaims = claims
	return nil
}

func resolveTypeChangeBusinessLine(
	ctx context.Context,
	access recordAccess,
	before workitembiz.Record,
	targetKind configmodel.ProjectWorkItemType,
	values map[string]json.RawMessage,
) (lineID, spaceID, routingKey string, changed bool, blocked *errs.Error, err error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	policy := targetKind.BusinessLineForm
	hiddenDefault := policy != nil && policy.CreateMode == projectBusinessLineCreateHidden

	// Keep the current business line when active and allowed by the target type.
	if before.BusinessLineID != "" && !hiddenDefault {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(r.business_line_space_id, '')
			FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`,
			tenantID, projectID, before.ID).Scan(&spaceID)
		if err != nil {
			return "", "", "", false, nil, err
		}
		if spaceID != "" {
			if access.writing {
				if _, lockErr := readCreateBusinessLineDirectoryRevision(ctx, tx, tenantID, spaceID, true); lockErr != nil {
					return "", "", "", false, nil, lockErr
				}
			}
			routing, _, rErr := readActiveBusinessLineRouting(ctx, tx, tenantID, spaceID, before.BusinessLineID)
			if rErr == nil {
				return before.BusinessLineID, spaceID, routing.key, false, nil, nil
			}
			if !errs.HasCode(rErr, "invalid_business_line") {
				return "", "", "", false, nil, rErr
			}
		}
	}

	if policy == nil {
		return "", "", "", before.BusinessLineID != "", nil, nil
	}

	if policy.DefaultRoutingKey != "" {
		selection, selErr := resolveProjectCreateBusinessLine(ctx, tx, tenantID, projectID, policy, values, createBusinessLineChoice{}, access.writing)
		if selErr == nil {
			return selection.id, selection.spaceID, selection.routingKey, selection.id != before.BusinessLineID, nil, nil
		}
		var domain *errs.Error
		if errors.As(selErr, &domain) {
			return "", "", "", before.BusinessLineID != "", domain, nil
		}
		return "", "", "", false, nil, selErr
	}

	if projectBusinessLineFormRequired(policy, values) {
		return "", "", "", before.BusinessLineID != "", &errs.Error{Code: typeChangeBusinessLineRequiredCode, Message: "目标类型要求设置业务线"}, nil
	}
	return "", "", "", before.BusinessLineID != "", nil, nil
}

func loadRecordLinksForTypeChange(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]recordTypeChangeExistingLink, error) {
	rows, err := tx.QueryContext(ctx, `SELECT
		l.relation_id, l.source_id, l.target_id,
		d.id, d.name, d.reverse_name, d.source_type_id, d.target_type_id,
		COALESCE(d.target_field_id, ''), COALESCE(d.target_option_id, ''), d.source_max, d.target_max, d.hierarchy,
		l.source_id = $3,
		peer.id, peer.type_id, peer.archived_at IS NOT NULL, peer.deleted_at IS NOT NULL, peer.attributes
	FROM record_links l
	JOIN relation_defs d ON (d.tenant_id, d.project_id, d.id) = (l.tenant_id, l.project_id, l.relation_id)
	JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) =
		(l.tenant_id, l.project_id, CASE WHEN l.source_id = $3 THEN l.target_id ELSE l.source_id END)
	WHERE (l.tenant_id, l.project_id) = ($1, $2)
	  AND (l.source_id = $3 OR l.target_id = $3)
	ORDER BY l.relation_id, l.source_id, l.target_id`, tenantID, projectID, recordID)
	return scanRows(rows, err, func(row scanner) (recordTypeChangeExistingLink, error) {
		var item recordTypeChangeExistingLink
		var rawAttrs []byte
		err := row.Scan(
			&item.link.RelationID, &item.link.SourceID, &item.link.TargetID,
			&item.oldRel.ID, &item.oldRel.Name, &item.oldRel.ReverseName, &item.oldRel.SourceTypeID, &item.oldRel.TargetTypeID,
			&item.oldRel.TargetFieldID, &item.oldRel.TargetOptionID, &item.oldRel.SourceMax, &item.oldRel.TargetMax, &item.oldRel.Hierarchy,
			&item.outgoing,
			&item.peerID, &item.peerTypeID, &item.peerArchived, &item.peerDeleted, &rawAttrs,
		)
		if err == nil && len(rawAttrs) > 0 {
			err = json.Unmarshal(rawAttrs, &item.peerValues)
		}
		if item.peerValues == nil {
			item.peerValues = map[string]json.RawMessage{}
		}
		return item, err
	})
}

func planTypeChangeLinks(
	ctx context.Context,
	tx *sql.Tx,
	tenantID, projectID, recordID, targetTypeID string,
	afterValues map[string]json.RawMessage,
	relations []configmodel.Relation,
	existing []recordTypeChangeExistingLink,
) ([]recordTypeChangeLinkMove, []workitemmodel.RecordTypeChangeDroppedLink, bool, error) {
	if len(existing) == 0 {
		return nil, []workitemmodel.RecordTypeChangeDroppedLink{}, false, nil
	}
	moved := make([]recordTypeChangeLinkMove, 0, len(existing))
	droppedCounts := make(map[string]int)
	hasArchivedLink := false

	type countKey struct {
		relationID string
		endpointID string
	}
	sourceCounts := make(map[countKey]int)
	targetCounts := make(map[countKey]int)
	seenTargetLinks := make(map[workitembiz.Link]bool)
	hierarchyTargetParents := make(map[string]bool)

	loadSourceCount := func(relID, sourceID string) (int, error) {
		key := countKey{relID, sourceID}
		if count, loaded := sourceCounts[key]; loaded {
			return count, nil
		}
		var count int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_links
			WHERE (tenant_id, project_id, relation_id, source_id) = ($1, $2, $3, $4)
			  AND source_id <> $5 AND target_id <> $5`,
			tenantID, projectID, relID, sourceID, recordID).Scan(&count)
		if err != nil {
			return 0, err
		}
		sourceCounts[key] = count
		return count, nil
	}
	loadTargetCount := func(relID, targetID string) (int, error) {
		key := countKey{relID, targetID}
		if count, loaded := targetCounts[key]; loaded {
			return count, nil
		}
		var count int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_links
			WHERE (tenant_id, project_id, relation_id, target_id) = ($1, $2, $3, $4)
			  AND source_id <> $5 AND target_id <> $5`,
			tenantID, projectID, relID, targetID, recordID).Scan(&count)
		if err != nil {
			return 0, err
		}
		targetCounts[key] = count
		return count, nil
	}
	hasOtherHierarchyParent := func(targetID string) (bool, error) {
		if hierarchyTargetParents[targetID] {
			return true, nil
		}
		var exists bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_links
			WHERE (tenant_id, project_id, target_id) = ($1, $2, $3) AND hierarchy
			  AND source_id <> $4 AND target_id <> $4)`,
			tenantID, projectID, targetID, recordID).Scan(&exists)
		if err == nil && exists {
			hierarchyTargetParents[targetID] = true
		}
		return exists, err
	}

	for _, item := range existing {
		if item.peerArchived && !item.peerDeleted {
			hasArchivedLink = true
		}
		if item.peerDeleted {
			droppedCounts[item.link.RelationID]++
			continue
		}
		var matches []configmodel.Relation
		for _, candidate := range relations {
			if candidate.Name != item.oldRel.Name || candidate.Hierarchy != item.oldRel.Hierarchy {
				continue
			}
			if item.outgoing && candidate.SourceTypeID == targetTypeID && candidate.TargetTypeID == item.peerTypeID ||
				!item.outgoing && candidate.SourceTypeID == item.peerTypeID && candidate.TargetTypeID == targetTypeID {
				matches = append(matches, candidate)
			}
		}
		if len(matches) != 1 {
			droppedCounts[item.link.RelationID]++
			continue
		}
		targetRel := matches[0]
		newLink := workitembiz.Link{RelationID: targetRel.ID, SourceID: item.link.SourceID, TargetID: item.link.TargetID}

		if targetRel.TargetFieldID != "" {
			targetVals := item.peerValues
			if !item.outgoing {
				targetVals = afterValues
			}
			var option string
			if json.Unmarshal(targetVals[targetRel.TargetFieldID], &option) != nil || option != targetRel.TargetOptionID {
				droppedCounts[item.link.RelationID]++
				continue
			}
		}
		if seenTargetLinks[newLink] {
			droppedCounts[item.link.RelationID]++
			continue
		}
		if targetRel.SourceMax != nil {
			count, err := loadSourceCount(targetRel.ID, newLink.SourceID)
			if err != nil {
				return nil, nil, false, err
			}
			if count >= *targetRel.SourceMax {
				droppedCounts[item.link.RelationID]++
				continue
			}
		}
		if targetRel.TargetMax != nil {
			count, err := loadTargetCount(targetRel.ID, newLink.TargetID)
			if err != nil {
				return nil, nil, false, err
			}
			if count >= *targetRel.TargetMax {
				droppedCounts[item.link.RelationID]++
				continue
			}
		}
		if targetRel.Hierarchy {
			taken, err := hasOtherHierarchyParent(newLink.TargetID)
			if err != nil {
				return nil, nil, false, err
			}
			if taken {
				droppedCounts[item.link.RelationID]++
				continue
			}
			hierarchyTargetParents[newLink.TargetID] = true
		}

		seenTargetLinks[newLink] = true
		sourceCounts[countKey{targetRel.ID, newLink.SourceID}]++
		targetCounts[countKey{targetRel.ID, newLink.TargetID}]++
		moved = append(moved, recordTypeChangeLinkMove{link: newLink, definition: targetRel,
			peer: eventmodel.RecordFacts{ProjectID: projectID, ID: item.peerID, TypeID: item.peerTypeID, Archived: item.peerArchived, Values: item.peerValues},
		})
	}

	dropped := make([]workitemmodel.RecordTypeChangeDroppedLink, 0, len(droppedCounts))
	for _, relID := range slices.Sorted(maps.Keys(droppedCounts)) {
		dropped = append(dropped, workitemmodel.RecordTypeChangeDroppedLink{
			RelationID: relID, Count: droppedCounts[relID],
		})
	}
	return moved, dropped, hasArchivedLink, nil
}

func typeChangeRequiresAdmin() error {
	return conflict(typeChangeRequiresAdminCode, "变更此工作项的类型涉及受限字段或关联，需要项目管理员操作")
}

// Checking source field and relation policies at the schema level prevents a
// non-administrator from probing whether a restricted field is populated or
// whether a link to a restricted peer exists.
func requireNonAdminTypeChangeSchemaAccess(
	ctx context.Context,
	access recordAccess,
	before workitembiz.Record,
	targetKind configmodel.ProjectWorkItemType,
	targetFlow recordFlowSnapshot,
	kinds map[string]configmodel.ProjectWorkItemType,
	relations []configmodel.Relation,
	sourceFields, targetFields map[string]configmodel.Field,
	mappings []workitemmodel.RecordTypeChangeFieldMapping,
	callerValues map[string]json.RawMessage,
	activeMembers map[string]bool,
) (map[string]recordFieldAccess, error) {
	sourcePolicies, err := access.allFieldPolicies(ctx, before.TypeID)
	if err != nil {
		return nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(sourcePolicies)) {
		if sourceFields[id].Kind == formulaFieldKind {
			continue
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, before, sourcePolicies[id], access.writing)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, typeChangeRequiresAdmin()
		}
	}
	for id, raw := range before.Values {
		if len(raw) == 0 || recordValueCleared(raw) || sourceFields[id].Kind == formulaFieldKind {
			continue
		}
		if _, exists := sourcePolicies[id]; !exists {
			return nil, typeChangeRequiresAdmin()
		}
	}

	for _, rel := range relations {
		if rel.SourceTypeID != before.TypeID && rel.TargetTypeID != before.TypeID {
			continue
		}
		peerTypeID := rel.TargetTypeID
		if rel.TargetTypeID == before.TypeID {
			peerTypeID = rel.SourceTypeID
		}
		peerKind, ok := kinds[peerTypeID]
		if !ok || (peerKind.Visibility != "" && peerKind.Visibility != "project") || len(peerKind.VisibilityRules) > 0 {
			return nil, typeChangeRequiresAdmin()
		}
		canReadPeer, err := access.canReadTypeGroups(ctx, peerKind.ReadGroupIDs, access.writing)
		if err != nil {
			return nil, err
		}
		if !canReadPeer {
			return nil, typeChangeRequiresAdmin()
		}
		if rel.TargetFieldID != "" {
			policies, err := access.fieldPoliciesFor(ctx, rel.TargetTypeID, []string{rel.TargetFieldID})
			if err != nil {
				return nil, err
			}
			policy, exists := policies[rel.TargetFieldID]
			if !exists {
				return nil, typeChangeRequiresAdmin()
			}
			if rel.TargetTypeID == before.TypeID {
				allowed, err := access.allowsRecordField(ctx, before, policy.read, access.writing)
				if err != nil {
					return nil, err
				}
				if !allowed {
					return nil, typeChangeRequiresAdmin()
				}
			} else if len(policy.read.roles) > 0 {
				return nil, typeChangeRequiresAdmin()
			} else if len(policy.read.groups) > 0 {
				matched, err := access.matchesGroups(ctx, policy.read.groups, access.writing)
				if err != nil {
					return nil, err
				}
				if !matched {
					return nil, typeChangeRequiresAdmin()
				}
			}
		}
	}

	targetPolicies, err := access.allFieldPolicies(ctx, targetKind.ID)
	if err != nil {
		return nil, err
	}
	provisional := workitembiz.Record{
		TypeID:          targetKind.ID,
		RoleAssignments: workitemmodel.RetainedTypeChangeRoles(before, targetFlow.Roles, activeMembers),
	}
	for _, mapping := range mappings {
		if _, ok := sourceFields[mapping.SourceFieldID]; !ok {
			continue
		}
		dstPolicy, ok := targetPolicies[mapping.TargetFieldID]
		if !ok {
			return nil, workitemmodel.InvalidTypeChangeFieldMapping()
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, provisional, dstPolicy, access.writing)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, workitemmodel.InvalidTypeChangeFieldMapping()
		}
	}
	for _, fieldID := range slices.Sorted(maps.Keys(callerValues)) {
		if _, exists := targetFields[fieldID]; !exists {
			continue
		}
		dstPolicy, ok := targetPolicies[fieldID]
		if !ok {
			continue
		}
		readable, err := access.allowsRecordField(ctx, provisional, dstPolicy.read, access.writing)
		if err != nil {
			return nil, err
		}
		if !readable {
			return nil, unknownRecordField()
		}
		writable, err := access.allowsRecordField(ctx, provisional, dstPolicy.write, access.writing)
		if err != nil {
			return nil, err
		}
		if !writable {
			return nil, fieldWriteForbidden()
		}
	}
	return targetPolicies, nil
}

func (s *Service) checkNonAdminTypeChangeTargetAccess(
	ctx context.Context,
	access recordAccess,
	configRevision int64,
	targetProbe workitembiz.Record,
	targetPolicies map[string]recordFieldAccess,
	fieldTargets map[string]string,
	callerValues map[string]json.RawMessage,
	existingLinks []recordTypeChangeExistingLink,
	movedLinks []recordTypeChangeLinkMove,
	plan *recordTypeChangePlan,
) error {
	for _, srcID := range slices.Sorted(maps.Keys(fieldTargets)) {
		dstID := fieldTargets[srcID]
		if dstID == "" {
			continue
		}
		dstPolicy, ok := targetPolicies[dstID]
		if !ok {
			return typeChangeRequiresAdmin()
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, targetProbe, dstPolicy, access.writing)
		if err != nil {
			return err
		}
		if !allowed {
			return typeChangeRequiresAdmin()
		}
	}
	for _, fieldID := range slices.Sorted(maps.Keys(callerValues)) {
		dstPolicy, ok := targetPolicies[fieldID]
		if !ok {
			continue
		}
		readable, err := access.allowsRecordField(ctx, targetProbe, dstPolicy.read, access.writing)
		if err != nil {
			return err
		}
		if !readable {
			return unknownRecordField()
		}
		writable, err := access.allowsRecordField(ctx, targetProbe, dstPolicy.write, access.writing)
		if err != nil {
			return err
		}
		if !writable {
			return fieldWriteForbidden()
		}
	}

	for _, item := range existingLinks {
		if item.peerDeleted {
			plan.blockState(false, typeChangeRequiresAdminCode, "")
			continue
		}
		if err := access.checkRecordVisibility(ctx, item.peerID, authzsql.NotDeleted); err != nil {
			if errs.HasCode(err, "record_not_found") {
				plan.blockState(false, typeChangeRequiresAdminCode, "")
				continue
			}
			return err
		}
		if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, item.link); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) {
				plan.blockState(false, domain.Code, domain.Message)
				continue
			}
			return err
		}
	}
	for _, move := range movedLinks {
		if move.definition.Hierarchy || move.definition.SourceMax != nil || move.definition.TargetMax != nil {
			return typeChangeRequiresAdmin()
		}
		if move.definition.TargetFieldID != "" {
			if move.link.TargetID == targetProbe.ID {
				policy, ok := targetPolicies[move.definition.TargetFieldID]
				if !ok {
					return typeChangeRequiresAdmin()
				}
				allowed, err := access.allowsRecordField(ctx, targetProbe, policy.read, access.writing)
				if err != nil {
					return err
				}
				if !allowed {
					return typeChangeRequiresAdmin()
				}
			} else {
				peerFull, err := findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, move.link.TargetID)
				if err != nil {
					if errs.HasCode(err, "record_not_found") {
						plan.blockState(false, typeChangeRequiresAdminCode, "")
						continue
					}
					return err
				}
				policies, err := access.fieldPoliciesFor(ctx, peerFull.TypeID, []string{move.definition.TargetFieldID})
				if err != nil {
					return err
				}
				policy, ok := policies[move.definition.TargetFieldID]
				if !ok {
					return typeChangeRequiresAdmin()
				}
				allowed, err := access.allowsRecordField(ctx, peerFull, policy.read, access.writing)
				if err != nil {
					return err
				}
				if !allowed {
					return typeChangeRequiresAdmin()
				}
			}
		}
		if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, move.link); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) {
				plan.blockState(false, domain.Code, domain.Message)
				continue
			}
			return err
		}
	}
	return nil
}

func checkRecordTypeChangeStateBlockers(ctx context.Context, access recordAccess, recordID string, plan *recordTypeChangePlan) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	var (
		boundTask         bool
		hasPlan           bool
		reviewDeliverable bool
		openReviewIssues  bool
		crossSpaceLinks   bool
		metricSnapshots   bool
		planDependencies  bool
		planDateRules     bool
		activeAgentRun    bool
	)
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM record_node_task_bindings b
			WHERE (b.tenant_id, b.project_id) = ($1, $2) AND (b.task_id = $3 OR b.owner_id = $3)),
		EXISTS (SELECT 1 FROM record_plan_drafts d
			WHERE (d.tenant_id, d.project_id, d.record_id) = ($1, $2, $3))
		OR EXISTS (SELECT 1 FROM records r
			JOIN LATERAL (
				SELECT p.flow_config_revision, p.flow_key, p.record_revision
				FROM record_plan_revisions p
				WHERE (p.tenant_id, p.project_id, p.record_id) = (r.tenant_id, r.project_id, r.id)
				ORDER BY p.revision DESC LIMIT 1
			) plan ON true
			WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)
			  AND ((plan.flow_config_revision IS NULL AND plan.flow_key IS NULL)
			    OR (plan.flow_config_revision, plan.flow_key) = (r.flow_config_revision, r.flow_key))
			  AND plan.record_revision >= `+workitemtx.RecordWorkflowEpochForRecordSQL+`)
		OR EXISTS (SELECT 1 FROM records r
			JOIN record_node_personal_plan_revisions p
			  ON (p.tenant_id, p.project_id, p.record_id) = (r.tenant_id, r.project_id, r.id)
			WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)
			  AND (p.type_id, p.flow_config_revision, p.flow_key, p.workflow_epoch)
			    = (r.type_id, r.flow_config_revision, r.flow_key, `+workitemtx.RecordWorkflowEpochForRecordSQL+`)),
		EXISTS (SELECT 1 FROM record_plan_generated_deliverables g
			WHERE (g.tenant_id, g.project_id) = ($1, $2) AND g.binding_state = 'attached'
			  AND (g.source_id = $3 OR g.deliverable_id = $3)),
		EXISTS (SELECT 1 FROM record_review_issues receipt
			JOIN records r ON (r.tenant_id, r.project_id, r.id) = (receipt.tenant_id, receipt.project_id, receipt.source_record_id)
			JOIN records issue ON (issue.tenant_id, issue.project_id, issue.id) = (receipt.tenant_id, receipt.project_id, receipt.issue_record_id)
			WHERE (receipt.tenant_id, receipt.project_id) = ($1, $2)
			  AND (receipt.source_record_id = $3 OR receipt.issue_record_id = $3)
			  AND r.deleted_at IS NULL AND `+reviewtx.CurrentReviewIssueSourceSQL+`
			  AND NOT `+reviewtx.ReviewIssueClosedSQL+`),
		EXISTS (SELECT 1 FROM cross_space_record_links edge
			WHERE edge.tenant_id = $1
			  AND ((edge.source_project_id, edge.source_record_id) = ($2, $3)
			    OR (edge.target_project_id, edge.target_record_id) = ($2, $3))),
		EXISTS (SELECT 1 FROM metric_chart_snapshot_streams stream
			WHERE (stream.tenant_id, stream.anchor_project_id, stream.anchor_record_id) = ($1, $2, $3)),
		EXISTS (SELECT 1 FROM record_plan_activity_dependencies d
			WHERE (d.tenant_id, d.project_id) = ($1, $2)
			  AND (d.root_record_id = $3 OR d.target_record_id = $3 OR d.predecessor_record_id = $3))
		OR EXISTS (SELECT 1 FROM cross_project_plan_dependencies d
			WHERE d.tenant_id = $1
			  AND ((d.target_project_id = $2 AND (d.target_record_id = $3 OR d.target_root_record_id = $3))
			    OR (d.predecessor_project_id = $2 AND (d.predecessor_record_id = $3 OR d.predecessor_root_record_id = $3)))),
		EXISTS (SELECT 1 FROM record_plan_pending_date_rules d
			WHERE (d.tenant_id, d.project_id, d.record_id) = ($1, $2, $3))
		OR EXISTS (SELECT 1 FROM record_plan_template_date_rules d
			WHERE (d.tenant_id, d.project_id) = ($1, $2)
			  AND (d.parent_id = $3 OR d.source_id = $3 OR d.target_id = $3))
		OR EXISTS (SELECT 1 FROM cross_project_plan_date_rules d
			WHERE d.tenant_id = $1
			  AND ((d.target_project_id = $2 AND (d.target_record_id = $3 OR d.target_root_record_id = $3))
			    OR (d.source_project_id = $2 AND (d.source_record_id = $3 OR d.source_root_record_id = $3)))),
		EXISTS (SELECT 1 FROM agent_runs run
			WHERE (run.tenant_id, run.project_id, run.record_id) = ($1, $2, $3)
			  AND run.ended_at IS NULL)`,
		tenantID, projectID, recordID).Scan(
		&boundTask, &hasPlan, &reviewDeliverable, &openReviewIssues,
		&crossSpaceLinks, &metricSnapshots, &planDependencies, &planDateRules, &activeAgentRun,
	)
	if err != nil {
		return err
	}
	if boundTask {
		plan.blockState(access.admin, typeChangeBoundTaskCode, "此工作项已作为节点任务绑定或包含节点绑定任务，无法变更类型")
	}
	if hasPlan {
		plan.blockState(access.admin, typeChangeHasPlanCode, "此工作项已有当前流程的计划表或草稿，无法变更类型")
	}
	if reviewDeliverable {
		plan.blockState(access.admin, typeChangeReviewDeliverableCode, "此工作项是或包含已生成的评审或计划交付物，无法变更类型")
	}
	if openReviewIssues {
		plan.blockState(access.admin, typeChangeOpenReviewIssuesCode, "此工作项存在未关闭的评审问题门禁，无法变更类型")
	}
	if crossSpaceLinks {
		plan.blockState(access.admin, typeChangeCrossSpaceLinksCode, "此工作项存在跨空间关联，请先解除关联后再变更类型")
	}
	if metricSnapshots {
		plan.blockState(access.admin, typeChangeMetricSnapshotsCode, "此工作项已作为指标快照锚点，无法变更类型")
	}
	if planDependencies {
		plan.blockState(access.admin, typeChangePlanDependenciesCode, "存在依赖此工作项节点的计划活动依赖，请先解除后再变更类型")
	}
	if planDateRules {
		plan.blockState(access.admin, typeChangePlanDateRulesCode, "此工作项仍被计划日期规则引用，请先解除后再变更类型")
	}
	if activeAgentRun {
		plan.blockState(access.admin, typeChangeActiveAgentRunCode, "此工作项有正在执行的智能体任务，请待完成后再变更类型")
	}
	return nil
}

func (s *Service) checkTypeChangeStatusPrerequisites(
	ctx context.Context,
	access recordAccess,
	before workitembiz.Record,
	targetFlow recordFlowSnapshot,
	targetStatusID string,
	plan *recordTypeChangePlan,
) error {
	prior := statusCategory(before.Workflow, before.Status)
	next := workitemmodel.WorkflowStatusCategory(targetFlow.Statuses, targetStatusID)
	hooks := s.planningHooks.PlanDeliverableAndSchedule
	checkStart := prior == "todo" && next != "todo"
	checkFinish := prior != "done" && next == "done"
	if (checkStart || checkFinish) && len(before.PredecessorIDs) > 0 && hooks.LoadTaskDependencies != nil {
		dependencies, err := hooks.LoadTaskDependencies(ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID)
		if err != nil {
			return err
		}
		for _, dep := range dependencies {
			if !checkTaskDependencyKind(dep.Kind, checkStart, checkFinish) {
				continue
			}
			pred, err := findFullRecordIncludingArchived(ctx, access.tx, access.actor.TenantID(), access.projectID, dep.PredecessorID)
			if err != nil {
				var domain *errs.Error
				if errors.As(err, &domain) {
					plan.blockState(access.admin, domain.Code, domain.Message)
					break
				}
				return err
			}
			if pred.Termination == nil && statusCategory(pred.Workflow, pred.Status) != "done" {
				issue := incompleteTaskDependency(dep.Kind)
				plan.blockState(access.admin, issue.Code, issue.Message)
				break
			}
		}
	}
	if checkFinish && hooks.CheckTaskPlanDeliverablesCompleted != nil {
		if _, err := hooks.CheckTaskPlanDeliverablesCompleted(ctx, access.tx, access.actor.TenantID(), access.projectID, before, false); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) {
				plan.blockState(access.admin, domain.Code, domain.Message)
				return nil
			}
			return err
		}
	}
	return nil
}

func planTypeChangeNodeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	sourceFlow *recordFlowSnapshot, targetFlow recordFlowSnapshot,
) (recordNodeState, error) {
	var nodes []configmodel.ProjectWorkflowNode
	if sourceFlow != nil && sourceFlow.NodeFlow != nil {
		nodes = append(nodes, sourceFlow.NodeFlow.Nodes...)
	}
	if targetFlow.NodeFlow != nil {
		nodes = append(nodes, targetFlow.NodeFlow.Nodes...)
	}
	if len(nodes) == 0 {
		return recordNodeState{}, nil
	}
	existing, err := loadRecordNodeState(ctx, tx, tenantID, projectID, recordID, nodes)
	if err != nil {
		return recordNodeState{}, err
	}
	now := nodeActionTime()
	next := recordNodeState{Attempts: slices.Clone(existing.Attempts)}
	for i := range next.Attempts {
		if next.Attempts[i].InvalidatedAt == nil {
			next.Attempts[i].InvalidatedAt = &now
			next.Attempts[i].ArchivedByWorkflowMigration = true
		}
	}
	if targetFlow.NodeFlow != nil {
		next.OpenAttempt(targetFlow.NodeFlow.StartNodeID, nodeActive, now)
	}
	return next, nil
}

func typeChangeDeliverableSource(plan recordTypeChangePlan) (workitemmodel.DeliverableSource, bool) {
	if !flowHasMigrationDeliverables(plan.targetFlow.NodeFlow) &&
		(plan.targetKind.PlanDeliverables == nil || len(plan.targetKind.PlanDeliverables.Generate) == 0) {
		return workitemmodel.DeliverableSource{}, false
	}
	return workitemmodel.DeliverableSource{
		Record:         plan.after,
		ConfigRevision: plan.configRevision,
		NodeFlow:       plan.targetFlow.NodeFlow,
	}, true
}

func computeRecordTypeChangePreviewHash(access recordAccess, configRevision int64, before workitembiz.Record,
	input workitembiz.RecordTypeChangeInput, plan recordTypeChangePlan,
) (string, error) {
	moved := make([]workitembiz.Link, 0, len(plan.movedLinks))
	for _, move := range plan.movedLinks {
		moved = append(moved, move.link)
	}
	return workflowMigrationHash(struct {
		Tenant           string
		Member           string
		Project          string
		RecordID         string
		ConfigRevision   int64
		RecordRevision   int64
		BeforeTypeID     string
		Input            workitembiz.RecordTypeChangeInput
		TargetWorkflowID string
		TargetStatusID   string
		Fields           []workitemmodel.RecordTypeChangeFieldMappingPreview
		MissingFieldIDs  []string
		DroppedLinks     []workitemmodel.RecordTypeChangeDroppedLink
		MovedLinks       []workitembiz.Link
		OldLinks         []workitembiz.Link
		FinalValues      map[string]json.RawMessage
		Roles            map[string][]string
		InactiveRoleIDs  []string
		NodeAssignees    map[string][]string
		BusinessLineID   string
	}{
		Tenant:           access.actor.TenantID(),
		Member:           access.actor.MemberID(),
		Project:          access.projectID,
		RecordID:         before.ID,
		ConfigRevision:   configRevision,
		RecordRevision:   before.Revision,
		BeforeTypeID:     before.TypeID,
		Input:            input,
		TargetWorkflowID: plan.preview.TargetWorkflowID,
		TargetStatusID:   plan.preview.TargetStatusID,
		Fields:           plan.preview.Fields,
		MissingFieldIDs:  plan.preview.MissingFieldIDs,
		DroppedLinks:     plan.preview.DroppedLinks,
		MovedLinks:       moved,
		OldLinks:         plan.oldLinks,
		FinalValues:      plan.after.Values,
		Roles:            plan.after.RoleAssignments,
		InactiveRoleIDs:  plan.after.InactiveRoleIDs(),
		NodeAssignees:    plan.nodeAssignees,
		BusinessLineID:   plan.after.BusinessLineID,
	})
}

func (s *Service) applyRecordTypeChange(ctx context.Context, access recordAccess, plan recordTypeChangePlan) (workitembiz.Record, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	before, after := plan.before, plan.after

	// Remove old links before changing records.type_id because record_links
	// references records(tenant_id, project_id, type_id, id) without ON UPDATE.
	for _, oldLink := range plan.oldLinks {
		if err := s.deleteAuthorizedLinkInTransaction(ctx, access, oldLink, plan.configRevision); err != nil {
			return workitembiz.Record{}, err
		}
	}

	if err := s.pinRecordFlow(ctx, tx, actor.TenantID(), projectID, plan.configRevision, after, plan.targetFlow); err != nil {
		return workitembiz.Record{}, err
	}
	attributes, err := json.Marshal(after.Values)
	if err != nil {
		return workitembiz.Record{}, err
	}
	inactive, err := recordInactiveRoleIDsColumn(after.InactiveRoleIDs())
	if err != nil {
		return workitembiz.Record{}, err
	}
	row := workitemmodel.RecordTypeChangeRow{
		TenantID:             actor.TenantID(),
		ProjectID:            projectID,
		RecordID:             before.ID,
		TargetTypeID:         after.TypeID,
		TargetWorkflowID:     after.WorkflowID,
		TargetConfigRevision: plan.configRevision,
		TargetStatusID:       after.Status,
		Attributes:           string(attributes),
		BusinessLineChanged:  plan.businessLineChanged,
		BusinessLineID:       after.BusinessLineID,
		BusinessLineSpaceID:  plan.businessLineSpaceID,
		InactiveRoleIDs:      inactive,
		ExpectedRevision:     before.Revision,
		RecordRevision:       after.Revision,
	}
	if err := (recordWorkflowMigrationWriter{effects: s.recordWrites}).ChangeRecordTypeTx(ctx, tx, row); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return workitembiz.Record{}, conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
		return workitembiz.Record{}, err
	}

	if err := rebindRecordAttachmentsOnTypeChange(ctx, tx, actor.TenantID(), projectID, before.ID,
		actor.MemberID(), actor.InstallationID(), plan.attachmentClaims); err != nil {
		return workitembiz.Record{}, err
	}

	if changed := changedRecordRoles(before.RoleAssignments, after.RoleAssignments); len(changed) > 0 {
		if err := (recordAssignmentWriter{}).ReplaceRecordRoleAssignmentsTx(ctx, tx, actor.TenantID(), projectID, before.ID, "", after.RoleAssignments); err != nil {
			return workitembiz.Record{}, err
		}
	}

	if err := (recordNodeWriter{}).ClearRecordNodeAssigneesTx(ctx, tx, actor.TenantID(), projectID, before.ID); err != nil {
		return workitembiz.Record{}, err
	}
	if len(plan.nodeAssignees) > 0 {
		if _, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID(), projectID, before.ID, plan.nodeAssignees); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if len(plan.nodeState.Attempts) > 0 {
		if err := saveRecordNodeState(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, before.ID, plan.nodeState); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if plan.targetFlow.NodeFlow != nil && s.planningHooks.InsertNodePresetDependencies != nil {
		if err := s.planningHooks.InsertNodePresetDependencies(ctx, tx, actor.TenantID(), projectID, before.ID, *plan.targetFlow.NodeFlow); err != nil {
			return workitembiz.Record{}, err
		}
	}

	for _, move := range plan.movedLinks {
		edge := workitemmodel.LinkEvent{Link: move.link, Definition: move.definition, Source: eventRecord(projectID, after), Target: move.peer}
		if edge.SourceID != after.ID {
			edge.Source, edge.Target = edge.Target, edge.Source
		}
		if err := s.insertRecordLinkWithEvent(ctx, access, edge); err != nil {
			return workitembiz.Record{}, err
		}
	}

	if err := s.syncRecordSearchDocumentsBatch(ctx, tx, actor.TenantID(), projectID, []string{after.ID}); err != nil {
		return workitembiz.Record{}, err
	}

	// record_workflow_migrations is skipped because its foreign keys bind both
	// source and target flows to a single type_id column.
	category := statusCategory(after.Workflow, after.Status)
	if category == "" {
		category = workitemmodel.WorkflowStatusCategory(plan.targetFlow.Statuses, after.Status)
	}
	fieldIDs := sliceOrEmpty(plan.changedFieldIDs)
	droppedFieldIDs := sliceOrEmpty(plan.droppedFieldIDs)
	eventData := map[string]any{
		"previousTypeId":  before.TypeID,
		"typeId":          after.TypeID,
		"previousStatus":  before.Status,
		"status":          after.Status,
		"statusCategory":  category,
		"projectRevision": plan.configRevision,
		"fieldIds":        fieldIDs,
		"droppedFieldIds": droppedFieldIDs,
	}
	addEventWorkflows(eventData, before.WorkflowID, after.WorkflowID)
	changes := recordContentChanges(before, after, fieldIDs)
	if err := s.writeEvent(ctx, tx, actor, projectID, eventmodel.RecordTypeChangedEvent, recordResource(after), eventData, changes, nil, writtenRecord(projectID, after)); err != nil {
		return workitembiz.Record{}, err
	}
	if plan.targetFlow.NodeFlow != nil && len(plan.nodeState.Attempts) > 0 {
		started := plan.nodeState.Attempts[len(plan.nodeState.Attempts)-1]
		if started.InvalidatedAt == nil && started.State == nodeActive {
			if err := s.appendRecordNodeActivated(ctx, tx, actor, projectID, after, started, false); err != nil {
				return workitembiz.Record{}, err
			}
		}
	}

	revoked, err := revokePendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, after.ID, "", 0, "type_changed")
	if err != nil {
		return workitembiz.Record{}, err
	}
	if err := writeRevokedConsentNotices(ctx, tx, s.notifications, actor.TenantID(), revoked); err != nil {
		return workitembiz.Record{}, err
	}

	if src, needed := typeChangeDeliverableSource(plan); needed {
		if generate := s.planningHooks.PlanDeliverableAndSchedule.GenerateDeliverablesAtEpoch; generate != nil {
			var currentEpoch int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(record_revision), 0)
				FROM record_workflow_migrations
				WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)`,
				actor.TenantID(), projectID, after.ID).Scan(&currentEpoch); err != nil {
				return workitembiz.Record{}, err
			}
			if err := generate(ctx, tx, actor, projectID, access.admin, access.writing, src, currentEpoch); err != nil {
				return workitembiz.Record{}, err
			}
		}
	}

	hooks := s.planningHooks.PlanDeliverableAndSchedule
	if enteredRecordDone(before, after) && hooks.WakePlanNodeStarts != nil {
		if _, err := hooks.WakePlanNodeStarts(ctx, tx, actor, projectID, []string{after.ID}); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if _, err := s.reconcileDeliverableAutomaticNodes(ctx, tx, actor, projectID, after.ID); err != nil {
		return workitembiz.Record{}, err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, after.ID); err != nil {
		return workitembiz.Record{}, err
	}
	if !access.admin {
		// Recheck full row visibility post-write so participant-only target types
		// without visibility_rules cannot leave the caller unable to read the result.
		if err := access.requireWritableRecordVisibility(ctx, after.ID, authzsql.Active); err != nil {
			if errs.HasCode(err, "record_not_found") {
				return workitembiz.Record{}, recordAudienceForbidden()
			}
			return workitembiz.Record{}, err
		}
	}

	fresh, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, after.ID)
	if err != nil {
		return workitembiz.Record{}, err
	}
	result, err := access.projectRecord(ctx, fresh)
	if err != nil {
		return workitembiz.Record{}, err
	}
	result.WorkItemRevision, err = access.workItemRevision(ctx, fresh.ID, authzsql.Active)
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

// canChangeRecordType reports whether the caller has permission to update this
// work item and create at least one other enabled compatible type in the project.
func (access recordAccess) canChangeRecordType(ctx context.Context, configRevision int64, record workitembiz.Record, canUpdate bool) (bool, error) {
	if !canUpdate || access.actor.Kind() != authz.Member || access.actor.IsApplication() ||
		record.ArchivedAt != nil || record.Termination != nil || record.Freeze != nil || (!access.admin && !access.projectEditor) {
		return false, nil
	}
	human, err := authzread.IsHumanMemberTx(ctx, access.tx, access.actor.Subject)
	if err != nil {
		return false, err
	}
	if !human {
		return false, nil
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, configRevision)
	if err != nil {
		return false, err
	}
	var sourceKind *configmodel.ProjectWorkItemType
	for i := range definition.Types {
		if definition.Types[i].ID == record.TypeID {
			sourceKind = &definition.Types[i]
			break
		}
	}
	if sourceKind == nil {
		return false, nil
	}
	for _, candidate := range definition.Types {
		if candidate.ID == record.TypeID || candidate.Disabled || candidate.IsTask != sourceKind.IsTask {
			continue
		}
		if access.admin {
			return true, nil
		}
		readable, err := access.canReadTypeGroups(ctx, candidate.ReadGroupIDs, false)
		if err != nil {
			return false, err
		}
		if !readable {
			continue
		}
		var createRule *configmodel.WorkItemActionRule
		if candidate.ActionPolicy != nil {
			createRule = candidate.ActionPolicy.Create
		}
		creatable, err := access.allowsCreateAction(ctx, createRule, false)
		if err != nil {
			return false, err
		}
		if creatable {
			return true, nil
		}
	}
	return false, nil
}
