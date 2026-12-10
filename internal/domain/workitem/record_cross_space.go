package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

const (
	crossSpaceFlowPrerequisiteUnmetCode = "cross_space_flow_prerequisite_unmet"
	nodeScheduleModeNodeTotal           = "node_total"
)

func crossSpaceLinkUnavailable() error {
	return missing("cross_space_link_not_found", "跨空间关联不存在或无法访问")
}

func crossSpaceSyncWriteDenied() error {
	return forbidden("cross_space_sync_update_forbidden", "跨空间联动操作超出本次任务授权范围")
}

func crossSpaceFlowPrerequisiteUnmet() error {
	return conflict(crossSpaceFlowPrerequisiteUnmetCode, "跨空间流程前置条件尚未满足")
}

func maskCrossSpaceLinkMissing(err error) error {
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Status == 404 {
		return crossSpaceLinkUnavailable()
	}
	return err
}

func staleCrossSpaceViewRelation() error {
	return conflict("stale_cross_space_relation_revision", "跨空间关系已变更，请重新打开关联视图")
}

type resolvedCrossSpaceViewAttachment struct {
	link             crossspacekit.CreateCrossSpaceRecordLinkInput
	viewID           string
	relationRevision int64
	filter           *crossspacekit.CrossSpaceRelatedViewFilter
	workflowIDs      []string
}

func (view crossSpaceResolvedRelatedView) scope(anchor crossSpaceLinkReadAnchor, operation, search string) string {
	scope := crossSpaceCursorScope(anchor.access.actor, anchor.ProjectID, anchor.ID, view.relation.ID, search,
		operation, view.configured.formID, view.configured.definition.ID, view.source.ID, strconv.FormatInt(anchor.configRevision, 10),
		string(view.configured.anchorRevision), strconv.FormatInt(view.bindingRevision, 10), strconv.FormatInt(view.relation.Revision, 10))
	if view.configured.anchorOperandState != "" {
		scope = recordQueryChecksum([]byte(scope + "\x00" + view.configured.anchorOperandState))
	}
	return scope
}

func (view crossSpaceResolvedRelatedView) checkGuard(anchor crossSpaceLinkReadAnchor, guard crossspacekit.CrossSpaceRelatedViewGuard) error {
	if guard.ExpectedConfigRevision != anchor.configRevision {
		return conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
	}
	if guard.ExpectedCrossSpaceFieldBindingsRevision != view.bindingRevision {
		return conflict("stale_cross_space_field_bindings_revision", "跨空间关联字段绑定已变更，请重新打开关联视图")
	}
	if guard.ExpectedRelationRevision != view.relation.Revision {
		return staleCrossSpaceViewRelation()
	}
	if guard.ViewID != view.configured.definition.ID || guard.SourceID != view.source.ID ||
		guard.Snapshot != view.scope(anchor, "detail_view_write", "") {
		return conflict("stale_cross_space_view", "工作项或关联视图已更新，请重新打开关联视图")
	}
	if view.selection.relationID == "" {
		return crossSpaceLinkUnavailable()
	}
	return nil
}

func resolveCrossSpaceRelatedView(ctx context.Context, anchor crossSpaceLinkReadAnchor, viewID, sourceID string) (crossSpaceResolvedRelatedView, error) {
	access := anchor.access
	view, err := findConfiguredDetailLinkView(ctx, access, anchor.ID, anchor.configRevision, viewID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	source, err := view.source(sourceID)
	if err != nil {
		return crossSpaceResolvedRelatedView{}, err
	}
	return resolveConfiguredCrossSpaceRelatedView(ctx, anchor, view, source)
}

func requireCrossSpaceLinkRecordUpdate(ctx context.Context, access recordAccess, recordID string) error {
	policy, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil || policy.policy.Update == nil {
		return err
	}
	record, err := findFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return err
	}
	return policy.require(ctx, access, record, policy.policy.Update, access.writing)
}

func writableCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string, fresh bool) (crossSpaceLinkRecord, error) {
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossSpaceLinkRecord{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return crossSpaceLinkRecord{}, err
	}
	if !fresh {
		if err := requireCrossSpaceLinkRecordUpdate(ctx, access, recordID); err != nil {
			return crossSpaceLinkRecord{}, err
		}
	}
	return loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID(), projectID, recordID)
}

func resolveCrossSpaceViewAttachment(ctx context.Context, access recordAccess, _ int64, typeID string,
	input crossspacekit.CreateRecordCrossSpaceRelatedView,
) (*resolvedCrossSpaceViewAttachment, error) {
	tx, actor := access.tx, access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, input.AnchorProjectID, true); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, input.AnchorProjectID, input.AnchorRecordID)
	if err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor.access.writing = true
	view, err := resolveCrossSpaceRelatedView(ctx, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return nil, err
	}
	if err := view.checkGuard(anchor, input.CrossSpaceRelatedViewGuard); err != nil {
		return nil, err
	}
	if anchor.typeDisabled {
		return nil, crossSpaceLinkUnavailable()
	}
	if _, err := writableCrossSpaceLinkRecord(ctx, tx, actor, anchor.ProjectID, anchor.ID, false); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	peer := view.peer
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM active_projects WHERE tenant_id = $1 AND id = $2`,
		actor.TenantID(), access.projectID).Scan(&spaceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, crossSpaceLinkUnavailable()
		}
		return nil, err
	}
	if spaceID != peer.SpaceID || access.projectID != peer.ProjectID || typeID != peer.TypeID {
		return nil, crossSpaceLinkUnavailable()
	}
	return &resolvedCrossSpaceViewAttachment{
		link:             crossspacekit.CreateCrossSpaceRecordLinkInput{RelationID: view.relation.ID, TargetProjectID: anchor.ProjectID, TargetRecordID: anchor.ID},
		viewID:           input.ViewID,
		relationRevision: input.ExpectedRelationRevision,
		filter:           view.source.CrossSpaceFilter,
		workflowIDs:      peer.WorkflowIDs,
	}, nil
}

// RecordCreationScope is the authorization lock result for an open create transaction.
type RecordCreationScope struct {
	tx              *sql.Tx
	revision        int64
	targetsLocked   bool
	dateRulesLocked bool
}

func (s *Service) lockRecordCreationScope(ctx context.Context, tx *sql.Tx, actor Actor, projectID string,
	values map[string][]workitemkit.CrossSpaceFieldValue, viewAnchorProject string, dateRuleProjects []string,
) (RecordCreationScope, error) {
	targets := make(map[string]bool)
	for _, endpoints := range values {
		for _, endpoint := range endpoints {
			targets[endpoint.ProjectID] = true
		}
	}
	if viewAnchorProject != "" {
		targets[viewAnchorProject] = true
	}
	if len(targets) == 0 && len(dateRuleProjects) == 0 {
		revision, err := lockProjectWriteRevision(ctx, tx, actor, projectID, applicationScopeWorkItemsWrite, true)
		return RecordCreationScope{tx: tx, revision: revision, targetsLocked: true, dateRulesLocked: true}, err
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return RecordCreationScope{}, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return RecordCreationScope{}, err
	}
	if len(dateRuleProjects) != 0 && s.planningHooks.RecordPendingDateRuleOnCreate.LockMemberAccount != nil {
		if err := s.planningHooks.RecordPendingDateRuleOnCreate.LockMemberAccount(ctx, tx, actor); err != nil {
			return RecordCreationScope{}, err
		}
	}
	locked, err := lockRecordCreationProjects(ctx, tx, actor, projectID, targets, dateRuleProjects)
	if err != nil {
		return RecordCreationScope{}, err
	}
	if !locked[projectID] {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return RecordCreationScope{}, err
		}
		if revision == 0 {
			return RecordCreationScope{}, conflict("project_unpublished", "项目配置尚未发布")
		}
		return RecordCreationScope{}, missing("project_not_found", "项目不存在或无法访问")
	}
	revision, err := lockProjectWriteRevision(ctx, tx, actor, projectID, applicationScopeWorkItemsWrite, false)
	if err != nil {
		return RecordCreationScope{}, err
	}
	fieldsLocked := true
	for peer := range targets {
		fieldsLocked = fieldsLocked && locked[peer]
	}
	dateRulesLocked := true
	for _, peer := range dateRuleProjects {
		_, admitted := locked[peer]
		dateRulesLocked = dateRulesLocked && admitted
	}
	return RecordCreationScope{tx: tx, revision: revision, targetsLocked: fieldsLocked, dateRulesLocked: dateRulesLocked}, nil
}

const (
	sqlLockCreationProjectsMemberWrite = `WITH ` + sqlCrossSpaceMemberProjectsCTE + `
		SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND p.deleted_at IS NULL
		AND (p.id = $4 OR peer.editor)
		AND ($2 = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL))
		ORDER BY p.id COLLATE "C" FOR UPDATE OF p`

	sqlLockCreationProjectsMemberShare = `WITH ` + sqlCrossSpaceMemberProjectsCTE + `
		SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND p.deleted_at IS NULL
		AND (p.id = $4 OR peer.editor OR peer.id IS NOT NULL)
		AND ($2 = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL))
		ORDER BY p.id COLLATE "C" FOR SHARE OF p`

	sqlLockCreationProjectsAppWrite = `WITH ` + sqlCrossSpaceAppProjectsCTE + `
		SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND p.deleted_at IS NULL
		AND (p.id = $4 OR peer.editor)
		ORDER BY p.id COLLATE "C" FOR UPDATE OF p`

	sqlLockCreationProjectsAppShare = `WITH ` + sqlCrossSpaceAppProjectsCTE + `
		SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND p.deleted_at IS NULL
		AND (p.id = $4 OR peer.editor OR peer.id IS NOT NULL)
		ORDER BY p.id COLLATE "C" FOR SHARE OF p`
)

func lockRecordCreationProjects(ctx context.Context, tx *sql.Tx, actor Actor, anchorProjectID string,
	targets map[string]bool, dateSources []string,
) (map[string]bool, error) {
	writeLocks := make(map[string]bool, len(targets)+len(dateSources)+1)
	for _, projectID := range dateSources {
		writeLocks[projectID] = false
	}
	for projectID := range targets {
		writeLocks[projectID] = true
	}
	writeLocks[anchorProjectID] = true
	ids := slices.Sorted(maps.Keys(writeLocks))
	identity := actor.MemberID()
	if actor.IsApplication() {
		identity = actor.InstallationID()
	}
	locked := make(map[string]bool, len(ids))
	for start := 0; start < len(ids); {
		write := writeLocks[ids[start]]
		end := start + 1
		for end < len(ids) && writeLocks[ids[end]] == write {
			end++
		}
		var rows *sql.Rows
		var err error
		switch {
		case actor.IsApplication() && write:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsAppWrite, actor.TenantID(), identity, ids[start:end], anchorProjectID)
		case actor.IsApplication() && !write:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsAppShare, actor.TenantID(), identity, ids[start:end], anchorProjectID)
		case write:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsMemberWrite, actor.TenantID(), identity, ids[start:end], anchorProjectID)
		default:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsMemberShare, actor.TenantID(), identity, ids[start:end], anchorProjectID)
		}
		admitted, err := scanRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		for _, id := range admitted {
			locked[id] = write
		}
		start = end
	}
	return locked, nil
}

func hasRequiredCrossSpaceField(kind configmodel.ProjectWorkItemType, workflowID string) bool {
	return slices.ContainsFunc(kind.CrossSpaceFields, func(field crossspacekit.ProjectCrossSpaceFieldDefinition) bool {
		return field.RequiredOnCreate && field.Applies("create", workflowID)
	})
}

func prepareCrossSpaceFieldLinks(ctx context.Context, access recordAccess, kind configmodel.ProjectWorkItemType, workflowID string,
	values map[string][]workitemkit.CrossSpaceFieldValue, expectedRevision *int64, attachment *resolvedCrossSpaceViewAttachment,
) ([]crossspacekit.CreateCrossSpaceRecordLinkInput, error) {
	var links []crossspacekit.CreateCrossSpaceRecordLinkInput
	if attachment != nil {
		if len(attachment.workflowIDs) != 0 && !slices.Contains(attachment.workflowIDs, workflowID) {
			return nil, crossSpaceLinkUnavailable()
		}
		links = append(links, attachment.link)
	}
	if len(values) == 0 && expectedRevision == nil && !hasRequiredCrossSpaceField(kind, workflowID) {
		return links, nil
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	if expectedRevision != nil && *expectedRevision != snapshot.Revision {
		return nil, conflict("stale_cross_space_field_bindings_revision", "跨空间关联字段绑定已变更，请刷新表单并重新选择")
	}
	fields := indexBy(kind.CrossSpaceFields, func(field crossspacekit.ProjectCrossSpaceFieldDefinition) string { return field.ID })
	bindings := crossspacekit.FieldRelationIDs(snapshot.Bindings, kind.ID)
	for id := range values {
		if field, ok := fields[id]; !ok || !field.Applies("create", workflowID) {
			return nil, invalid("invalid_cross_space_field", "跨空间关联字段未在当前创建表单或工作流中启用")
		}
	}
	for _, field := range kind.CrossSpaceFields {
		if !field.Applies("create", workflowID) {
			continue
		}
		targets := values[field.ID]
		if len(targets) == 0 && !field.RequiredOnCreate {
			continue
		}
		relationID := bindings[field.ID]
		if relationID == "" {
			return nil, conflict("cross_space_field_unbound", "跨空间关联字段缺少项目绑定，请联系项目管理员")
		}
		linkedFromView := attachment != nil && attachment.link.RelationID == relationID
		if len(targets) == 0 && !linkedFromView {
			return nil, invalid("cross_space_field_required", "请填写必填的跨空间关联字段")
		}
		for _, target := range targets {
			if linkedFromView && target.ProjectID == attachment.link.TargetProjectID && target.RecordID == attachment.link.TargetRecordID {
				continue
			}
			revision, _, err := authorizeRecordForm(ctx, access.tx, access.actor, target.ProjectID, true)
			var domain *errs.Error
			if (errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)) || (err == nil && revision == 0) {
				return nil, crossSpaceLinkUnavailable()
			}
			if err != nil {
				return nil, err
			}
			links = append(links, crossspacekit.CreateCrossSpaceRecordLinkInput{RelationID: relationID, TargetProjectID: target.ProjectID, TargetRecordID: target.RecordID})
		}
	}
	if len(links) > crossspacekit.MaxCreateFieldValues {
		return nil, crossspacekit.InvalidFieldValues()
	}
	slices.SortStableFunc(links, func(a, b crossspacekit.CreateCrossSpaceRecordLinkInput) int {
		return strings.Compare(a.RelationID, b.RelationID)
	})
	return links, nil
}

func requireCrossSpaceRelatedViewFilterMatch(ctx context.Context, access recordAccess,
	filter *crossspacekit.CrossSpaceRelatedViewFilter, recordID string,
) error {
	if filter == nil {
		return nil
	}
	filterJSON, err := compilePortableFilterNodes(filter)
	if err != nil {
		return err
	}
	var matches bool
	err = access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $5::uuid)
		AND $3::text IS NOT NULL AND $4::boolean IS NOT NULL
		AND r.archived_at IS NULL AND r.deleted_at IS NULL
		AND (`+sqlPortableFilterInlinePrefix+`$6::jsonb`+sqlPortableFilterInlineMid1+
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Param(3), authzsql.Param(4))+
		sqlPortableFilterInlineSuffix+`))`,
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, recordID, filterJSON).Scan(&matches)
	if err == nil && !matches {
		return conflict("cross_space_related_view_filter_mismatch", "工作项不符合此跨空间关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}

func requireCrossSpaceRelatedViewWriteFilter(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, viewID string, targets []RelatedViewAttachTarget) error {
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return err
	}
	anchor.access.writing = true
	view, err := findConfiguredDetailLinkView(ctx, anchor.access, recordID, anchor.configRevision, viewID)
	if err != nil {
		return err
	}
	return requireRelatedViewWriteFilter(ctx, anchor, view, targets)
}

type crossSpacePrerequisiteDefinition struct {
	Revision int64                         `json:"revision"`
	Snapshot configmodel.ProjectDefinition `json:"snapshot"`
}

type crossSpacePrerequisiteOrigin struct {
	Ready               bool                        `json:"ready"`
	Adopted             configmodel.ProjectWorkflow `json:"adopted"`
	Pinned              *recordFlowSnapshot         `json:"pinned"`
	AutomationProjectID string                      `json:"automationProjectId"`
	AutomationRunID     string                      `json:"automationRunId"`
}

type crossSpacePrerequisiteSnapshot struct {
	RelationState                      string `json:"state"`
	SourceEndpoint, TargetEndpoint     crossspacekit.CrossSpaceRelationEndpoint
	SourceDefinition, TargetDefinition crossSpacePrerequisiteDefinition
	Grant                              crossspacekit.CrossSpaceFlowGrant      `json:"grant"`
	GrantWorkflows                     []crossspacekit.CrossSpaceFlowWorkflow `json:"grantWorkflows"`
	RuleGrantRevision                  int64                                  `json:"ruleGrantRevision"`
	Rule                               crossspacekit.CrossSpaceFlowRule       `json:"rule"`
	ReceiverAdopted                    configmodel.ProjectWorkflow            `json:"receiverAdopted"`
	ReceiverPinned                     *recordFlowSnapshot                    `json:"receiverPinned"`
	Origins                            []crossSpacePrerequisiteOrigin         `json:"origins"`
}

func effectiveNodeScheduleMode(node configmodel.ProjectWorkflowNode) string {
	if node.DefaultScheduleMode == "" {
		return nodeScheduleModeNodeTotal
	}
	return node.DefaultScheduleMode
}

func validProjectAutomaticNode(node configmodel.ProjectWorkflowNode) bool {
	return node.Completion == automaticNodeCompletion && node.ResourceID == "" && node.FormID == "" && node.Conclusion == nil &&
		!node.Restricted && !node.Milestone && effectiveNodeAssigneeMode(node) == nodeAssigneeModeRoleLinked && node.AssigneeDefaults == nil &&
		effectiveNodeScheduleMode(node) == nodeScheduleModeNodeTotal && len(node.RoleIDs) == 0
}

func crossSpaceFlowAutomaticNode(node configmodel.ProjectWorkflowNode) bool {
	return !node.AutoCompleteOnDeliverables && validProjectAutomaticNode(node)
}

func crossSpaceFlowPinnedDefinition(pinned *recordFlowSnapshot, workflowID string) configmodel.ProjectWorkflow {
	if pinned == nil {
		return configmodel.ProjectWorkflow{}
	}
	return configmodel.ProjectWorkflow{ID: workflowID, Statuses: pinned.Statuses, Transitions: pinned.Transitions, NodeFlow: pinned.NodeFlow}
}

func projectCrossSpaceFlowWorkflow(workflow configmodel.ProjectWorkflow, target bool) crossspacekit.CrossSpaceFlowWorkflow {
	result := crossspacekit.CrossSpaceFlowWorkflow{ID: workflow.ID, Name: workflow.Name}
	if workflow.NodeFlow != nil {
		for _, node := range workflow.NodeFlow.Nodes {
			if crossSpaceFlowAutomaticNode(node) || (!target && !node.Restricted &&
				(node.Completion != automaticNodeCompletion || validProjectAutomaticNode(node))) {
				result.Nodes = append(result.Nodes, crossspacekit.CrossSpaceFlowItem{ID: node.ID, Name: node.Name, Automatic: node.Completion == automaticNodeCompletion})
			}
		}
		return result
	}
	statusIDs := make(map[string]bool, len(workflow.Statuses))
	for _, transition := range workflow.Transitions {
		if transition.From == transition.To || (target && (len(transition.RoleIDs) > 0 || transition.FormID != "")) {
			continue
		}
		result.Transitions = append(result.Transitions, crossspacekit.CrossSpaceFlowTransition{From: transition.From, To: transition.To})
		statusIDs[transition.From], statusIDs[transition.To] = true, true
	}
	for _, status := range workflow.Statuses {
		if statusIDs[status.ID] {
			result.Statuses = append(result.Statuses, crossspacekit.CrossSpaceFlowItem{ID: status.ID, Name: status.Name})
		}
	}
	return result
}

func projectCrossSpaceFlowPrerequisiteTarget(workflow configmodel.ProjectWorkflow) crossspacekit.CrossSpaceFlowWorkflow {
	if workflow.NodeFlow == nil {
		return projectCrossSpaceFlowWorkflow(workflow, false)
	}
	result := crossspacekit.CrossSpaceFlowWorkflow{ID: workflow.ID, Name: workflow.Name}
	for _, node := range workflow.NodeFlow.Nodes {
		result.Nodes = append(result.Nodes, crossspacekit.CrossSpaceFlowItem{ID: node.ID, Name: node.Name, Automatic: validProjectAutomaticNode(node)})
	}
	return result
}

func projectCrossSpaceFlowCatalog(revision int64, definition configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, endpoint crossspacekit.CrossSpaceRelationEndpoint) crossspacekit.FlowCatalog {
	if kind.ID == "" || kind.ID != endpoint.TypeID || kind.Disabled {
		return crossspacekit.FlowCatalog{}
	}
	catalog := crossspacekit.FlowCatalog{Revision: revision}
	workflows := indexBy(definition.Workflows, func(workflow configmodel.ProjectWorkflow) string { return workflow.ID })
	for _, id := range kind.WorkflowIDs {
		workflow, exists := workflows[id]
		if !exists || (len(endpoint.WorkflowIDs) > 0 && !slices.Contains(endpoint.WorkflowIDs, id)) {
			continue
		}
		if source := projectCrossSpaceFlowWorkflow(workflow, false); len(source.Transitions)+len(source.Nodes) > 0 {
			catalog.Workflows = append(catalog.Workflows, source)
		}
		if target := projectCrossSpaceFlowWorkflow(workflow, true); len(target.Transitions)+len(target.Nodes) > 0 {
			catalog.TargetWorkflows = append(catalog.TargetWorkflows, target)
		}
		if target := projectCrossSpaceFlowPrerequisiteTarget(workflow); len(target.Transitions)+len(target.Nodes) > 0 {
			catalog.PrerequisiteTargetWorkflows = append(catalog.PrerequisiteTargetWorkflows, target)
		}
	}
	return catalog
}

func (snapshot crossSpacePrerequisiteSnapshot) satisfied() bool {
	if snapshot.RelationState != crossSpaceRelationActive || !snapshot.Grant.Enabled ||
		snapshot.Grant.Revision != snapshot.RuleGrantRevision || len(snapshot.Origins) == 0 {
		return false
	}
	sourceKind, sourceErr := configuredProjectType(snapshot.SourceDefinition.Snapshot, snapshot.SourceEndpoint.TypeID)
	targetKind, targetErr := configuredProjectType(snapshot.TargetDefinition.Snapshot, snapshot.TargetEndpoint.TypeID)
	if sourceErr != nil || targetErr != nil {
		return false
	}
	sourceCatalog := projectCrossSpaceFlowCatalog(snapshot.SourceDefinition.Revision, snapshot.SourceDefinition.Snapshot, sourceKind, snapshot.SourceEndpoint)
	targetCatalog := projectCrossSpaceFlowCatalog(snapshot.TargetDefinition.Revision, snapshot.TargetDefinition.Snapshot, targetKind, snapshot.TargetEndpoint)
	grant := snapshot.Grant
	grant.Workflows = snapshot.GrantWorkflows
	if !crossspacekit.CrossSpaceFlowRuleValid(snapshot.Rule, grant, sourceCatalog, targetCatalog) {
		return false
	}
	target := snapshot.Rule.Target
	if !crossspacekit.CrossSpaceFlowPrerequisiteTargetAllowed(target, []crossspacekit.CrossSpaceFlowWorkflow{
		projectCrossSpaceFlowPrerequisiteTarget(snapshot.ReceiverAdopted),
	}) || !crossspacekit.CrossSpaceFlowPrerequisiteTargetAllowed(target, []crossspacekit.CrossSpaceFlowWorkflow{
		projectCrossSpaceFlowPrerequisiteTarget(crossSpaceFlowPinnedDefinition(snapshot.ReceiverPinned, target.WorkflowID)),
	}) {
		return false
	}
	for _, origin := range snapshot.Origins {
		if !origin.Ready || !crossspacekit.CrossSpaceFlowRuleSourceAllowed(snapshot.Rule, []crossspacekit.CrossSpaceFlowWorkflow{
			projectCrossSpaceFlowWorkflow(origin.Adopted, false),
		}) || !crossspacekit.CrossSpaceFlowRuleSourceAllowed(snapshot.Rule, []crossspacekit.CrossSpaceFlowWorkflow{
			projectCrossSpaceFlowWorkflow(crossSpaceFlowPinnedDefinition(origin.Pinned, snapshot.Rule.Source.WorkflowID), false),
		}) {
			return false
		}
	}
	return true
}

const projectDefinitionVersionSQL = `(revision = 1 OR definition_draft_revision IS NOT NULL)`

func checkCrossSpaceFlowPrerequisites(ctx context.Context, access recordAccess, recordID string, target crossspacekit.CrossSpaceFlowTarget,
	collectCause bool,
) (automationkit.Cause, error) {
	return checkCrossSpaceFlowPrerequisitesForFlow(ctx, access, recordID, "", target, collectCause)
}

func checkCrossSpaceFlowPrerequisitesForFlow(ctx context.Context, access recordAccess, recordID, targetFlowKey string, target crossspacekit.CrossSpaceFlowTarget,
	collectCause bool,
) (automationkit.Cause, error) {
	rows, err := access.tx.QueryContext(ctx, `WITH receiver AS MATERIALIZED (
	SELECT r.project_id, r.id, r.type_id, COALESCE(NULLIF($8::text, ''), r.flow_key) AS flow_key, project.space_id, project.current_config_revision, flow.snapshot AS pinned_flow
	FROM records r JOIN projects project ON (project.tenant_id,project.id)=(r.tenant_id,r.project_id)
	LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL AND r.deleted_at IS NULL
), gates AS MATERIALIZED (
	SELECT receiver.*, relation.id AS relation_id, relation.state, direction.direction, direction.grant_enabled,
		direction.grant_revision, direction.grant_workflow_ids, direction.grant_workflows, direction.rule_grant_revision,
		ep.*, configured.rule
	FROM receiver JOIN cross_space_relations relation ON relation.tenant_id=$1
		AND (relation.source_project_id=receiver.project_id OR relation.target_project_id=receiver.project_id)
	JOIN cross_space_flow_directions direction ON (direction.tenant_id,direction.relation_id)=($1,relation.id)
	CROSS JOIN LATERAL (SELECT
		CASE WHEN direction.direction='source_to_target' THEN relation.source_space_id ELSE relation.target_space_id END AS origin_space,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_type_id ELSE relation.target_type_id END AS origin_type,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_project_id ELSE relation.target_project_id END AS origin_project,
		CASE WHEN direction.direction='source_to_target' THEN relation.source_workflow_ids ELSE relation.target_workflow_ids END AS origin_workflows,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_space_id ELSE relation.source_space_id END AS target_space,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_type_id ELSE relation.source_type_id END AS target_type,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_project_id ELSE relation.source_project_id END AS target_project,
		CASE WHEN direction.direction='source_to_target' THEN relation.target_workflow_ids ELSE relation.source_workflow_ids END AS target_workflows) ep
	CROSS JOIN LATERAL jsonb_array_elements(direction.rules) configured(rule)
	WHERE (ep.target_space,ep.target_project,ep.target_type)=(receiver.space_id,receiver.project_id,receiver.type_id)
	AND direction.rule_enabled AND configured.rule->>'mode'='prerequisite'
	AND configured.rule#>>'{target,workflowId}'=receiver.flow_key
	AND (($6 <> '' AND configured.rule#>>'{target,nodeId}'=$6)
		OR ($6='' AND COALESCE(configured.rule#>>'{target,nodeId}','')=''
			AND (configured.rule#>>'{target,fromStatusId}',configured.rule#>>'{target,toStatusId}')=($4,$5)))
)
SELECT jsonb_build_object(
	'state', gate.state, 'rule', gate.rule, 'ruleGrantRevision', gate.rule_grant_revision,
	'grant', jsonb_build_object('enabled',gate.grant_enabled,'revision',gate.grant_revision,'workflowIds',gate.grant_workflow_ids),
	'grantWorkflows', gate.grant_workflows,
	'sourceEndpoint', jsonb_build_object('spaceId',gate.origin_space,'projectId',gate.origin_project,'typeId',gate.origin_type,'workflowIds',gate.origin_workflows),
	'targetEndpoint', jsonb_build_object('spaceId',gate.target_space,'projectId',gate.target_project,'typeId',gate.target_type,'workflowIds',gate.target_workflows),
	'sourceDefinition', source_definition, 'targetDefinition', target_definition,
	'receiverPinned', gate.pinned_flow, 'receiverAdopted', receiver_adopted.item,
	'origins', origins.proofs)
FROM gates gate
LEFT JOIN LATERAL (SELECT config.revision, config.definition AS snapshot FROM projects project
	JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision)
		=(project.tenant_id,project.id,COALESCE((SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = (project.tenant_id, project.id)
			AND revision <= project.current_config_revision AND `+projectDefinitionVersionSQL+`
			ORDER BY revision DESC LIMIT 1), 0))
	WHERE (project.tenant_id,project.space_id,project.id)=($1,gate.origin_space,gate.origin_project)) source_definition ON true
LEFT JOIN LATERAL (SELECT config.revision, config.definition AS snapshot FROM projects project
	JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision)
		=(project.tenant_id,project.id,COALESCE((SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = (project.tenant_id, project.id)
			AND revision <= project.current_config_revision AND `+projectDefinitionVersionSQL+`
			ORDER BY revision DESC LIMIT 1), 0))
	WHERE (project.tenant_id,project.space_id,project.id)=($1,gate.target_space,gate.target_project)) target_definition ON true
LEFT JOIN LATERAL (SELECT workflow.item FROM project_config_revisions config
	CROSS JOIN LATERAL jsonb_array_elements(config.definition->'types') kind(item)
	CROSS JOIN LATERAL jsonb_array_elements(config.definition->'workflows') workflow(item)
	WHERE (config.tenant_id,config.project_id,config.revision)=($1,gate.project_id,gate.current_config_revision)
	AND config.project_id=gate.target_project
	AND kind.item->>'id'=gate.target_type AND COALESCE(kind.item->>'disabled','false')='false'
	AND kind.item->'workflowIds' ? (gate.flow_key) AND workflow.item->>'id'=gate.flow_key) receiver_adopted ON true
CROSS JOIN LATERAL (
	SELECT jsonb_agg(DISTINCT jsonb_build_object('ready', proof.ready,
		'adopted', CASE WHEN proof.ready THEN source_adopted.item END, 'pinned', CASE WHEN proof.ready THEN source_flow.snapshot END,
		'automationProjectId', CASE WHEN $7::boolean AND proof.ready THEN COALESCE(motion.cause_project_id, node_event.cause_project_id) END,
		'automationRunId', CASE WHEN $7::boolean AND proof.ready THEN COALESCE(motion.cause_run_id, node_event.cause_run_id) END)) AS proofs
	FROM (
		SELECT edge.source_project_id AS project_id, edge.source_record_id AS record_id
		FROM cross_space_record_links edge WHERE gate.direction='source_to_target'
		AND (edge.tenant_id,edge.relation_id,edge.target_project_id,edge.target_record_id)=($1,gate.relation_id,$2,$3)
		UNION ALL
		SELECT edge.target_project_id, edge.target_record_id
		FROM cross_space_record_links edge WHERE gate.direction='target_to_source'
		AND (edge.tenant_id,edge.relation_id,edge.source_project_id,edge.source_record_id)=($1,gate.relation_id,$2,$3)
	) edge
	LEFT JOIN records origin ON (origin.tenant_id,origin.project_id,origin.id)=($1,edge.project_id,edge.record_id)
	LEFT JOIN projects source_project ON (source_project.tenant_id,source_project.id)=($1,edge.project_id)
	LEFT JOIN project_record_flows source_flow ON (source_flow.tenant_id,source_flow.project_id,source_flow.config_revision,source_flow.type_id,source_flow.flow_key)
		=($1,edge.project_id,origin.flow_config_revision,origin.type_id,origin.flow_key)
	LEFT JOIN LATERAL (SELECT workflow.item FROM project_config_revisions config
		CROSS JOIN LATERAL jsonb_array_elements(config.definition->'types') kind(item)
		CROSS JOIN LATERAL jsonb_array_elements(config.definition->'workflows') workflow(item)
		WHERE (config.tenant_id,config.project_id,config.revision)=($1,edge.project_id,source_project.current_config_revision)
		AND config.project_id=gate.origin_project
		AND kind.item->>'id'=gate.origin_type AND COALESCE(kind.item->>'disabled','false')='false'
		AND kind.item->'workflowIds' ? (origin.flow_key) AND workflow.item->>'id'=origin.flow_key) source_adopted ON true
	CROSS JOIN LATERAL (SELECT (gate.rule#>'{source}') AS source) trigger_rule
	LEFT JOIN LATERAL (SELECT node.attempt, node.snapshot->>'state' AS state FROM record_node_attempts node
		WHERE (node.tenant_id,node.project_id,node.record_id,node.current_node_id)=($1,origin.project_id,origin.id,trigger_rule.source->>'nodeId')
		AND node.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true') attempt ON true
	LEFT JOIN LATERAL (
		SELECT status_event.id, COALESCE(status_event.caused_by_automation_project_id,
			CASE WHEN status_event.actor_automation_run_id IS NOT NULL THEN status_event.project_id END, ''),
			COALESCE(status_event.caused_by_automation_run_id, status_event.actor_automation_run_id, '')
		FROM audit_events status_event
		WHERE trigger_rule.source->>'kind'='status_transition'
			AND (status_event.tenant_id,status_event.project_id,status_event.resource_id)=($1,origin.project_id,origin.id::text)
			AND status_event.resource_type='work_item' AND status_event.event_type='work_item.status_changed'
			AND status_event.resource_revision=origin.status_entered_revision
			AND status_event.details->>'previousStatus'=trigger_rule.source->>'fromStatusId'
			AND status_event.details->>'status'=trigger_rule.source->>'toStatusId'
		ORDER BY status_event.id LIMIT 1
	) motion(id,cause_project_id,cause_run_id) ON true
	LEFT JOIN LATERAL (
		SELECT COALESCE(node_audit.caused_by_automation_project_id,
			CASE WHEN node_audit.actor_automation_run_id IS NOT NULL THEN node_audit.project_id END, ''),
			COALESCE(node_audit.caused_by_automation_run_id, node_audit.actor_automation_run_id, '')
		FROM audit_events node_audit
		WHERE $7::boolean AND (node_audit.tenant_id,node_audit.project_id,node_audit.resource_id)=($1,origin.project_id,origin.id::text)
			AND node_audit.resource_type='work_item'
			AND node_audit.event_type IN ('work_item.node_activated', 'work_item.node_completed')
			AND node_audit.event_type=CASE trigger_rule.source->>'kind'
				WHEN 'node_activated' THEN 'work_item.node_activated' WHEN 'node_completed' THEN 'work_item.node_completed' END
			AND node_audit.details->>'workflowId'=origin.flow_key
			AND node_audit.details->>'nodeId'=trigger_rule.source->>'nodeId'
			AND node_audit.details->>'attempt'=attempt.attempt::text
			AND NOT EXISTS (SELECT 1 FROM audit_events migration
				WHERE (migration.tenant_id,migration.project_id,migration.resource_id)=($1,origin.project_id,origin.id::text)
				AND migration.resource_type='work_item' AND migration.event_type='work_item.workflow_migrated'
				AND migration.resource_revision>node_audit.resource_revision)
		ORDER BY node_audit.resource_revision DESC, node_audit.id DESC LIMIT 1
	) node_event(cause_project_id,cause_run_id) ON true
	CROSS JOIN LATERAL (SELECT COALESCE(origin.id IS NOT NULL AND origin.archived_at IS NULL
		AND project_scope_is_active(source_project.tenant_id, source_project.id)
		AND source_project.space_id=gate.origin_space AND source_project.id=gate.origin_project AND origin.type_id=gate.origin_type
		AND source_adopted.item IS NOT NULL AND source_flow.snapshot IS NOT NULL
		AND EXISTS (SELECT 1 FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.id)=($1,origin.project_id,origin.type_id)
			AND NOT kind.disabled)
		AND `+authzsql.RowVisible(authzsql.Table("origin"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted)+`
		AND CASE trigger_rule.source->>'kind'
			WHEN 'status_transition' THEN origin.status=trigger_rule.source->>'toStatusId' AND motion.id IS NOT NULL
			WHEN 'node_activated' THEN attempt.state IN ('active','completed')
			WHEN 'node_completed' THEN attempt.state='completed'
			ELSE false END, false) AS ready) proof
	WHERE origin.id IS NULL OR origin.flow_key=gate.rule#>>'{source,workflowId}'
) origins`, access.actor.TenantID(), access.projectID,
		recordID, target.FromStatusID, target.ToStatusID, target.NodeID, collectCause, targetFlowKey)
	if err != nil {
		return automationkit.Cause{}, err
	}
	defer rows.Close()
	var cause automationkit.Cause
	gated, linked := false, false
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return automationkit.Cause{}, err
		}
		var snapshot crossSpacePrerequisiteSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return automationkit.Cause{}, err
		}
		gated = true
		if len(snapshot.Origins) == 0 {
			continue
		}
		linked = true
		if !snapshot.satisfied() {
			return automationkit.Cause{}, crossSpaceFlowPrerequisiteUnmet()
		}
		if collectCause {
			for _, origin := range snapshot.Origins {
				cause = automationkit.MergeCause(cause, automationkit.Cause{ProjectID: origin.AutomationProjectID, RunID: origin.AutomationRunID})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return automationkit.Cause{}, err
	}
	if gated && !linked {
		return automationkit.Cause{}, crossSpaceFlowPrerequisiteUnmet()
	}
	return cause, nil
}
