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

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const (
	crossSpaceFlowPrerequisiteUnmetCode = "cross_space_flow_prerequisite_unmet"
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
	link             crossspacemodel.CreateCrossSpaceRecordLinkInput
	viewID           string
	relationRevision int64
	filter           *crossspacemodel.CrossSpaceRelatedViewFilter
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

func (view crossSpaceResolvedRelatedView) checkGuard(anchor crossSpaceLinkReadAnchor, guard crossspacemodel.CrossSpaceRelatedViewGuard) error {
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
	view, err := findConfiguredDetailLinkView(ctx, access, anchor.ID, anchor.configRevision, viewID, anchor.archived)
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
	_, err := crossSpaceUpdateRecord(ctx, access, recordID)
	return err
}

func crossSpaceUpdateRecord(ctx context.Context, access recordAccess, recordID string) (workitembiz.Record, error) {
	record, err := findFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID)
	if err != nil {
		return workitembiz.Record{}, err
	}
	policy, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return workitembiz.Record{}, err
	}
	if policy.policy.Update != nil {
		if err := policy.require(ctx, access, record, policy.policy.Update, access.writing); err != nil {
			return workitembiz.Record{}, err
		}
	}
	return record, requireRecordMutable(record)
}

func writableCrossSpaceLinkRecord(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, recordID string, fresh bool) (crossSpaceLinkRecord, error) {
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossSpaceLinkRecord{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return crossSpaceLinkRecord{}, err
	}
	if fresh {
		// New anchors have no update check. Include their stored values in
		// the existing endpoint read.
		return queryCrossSpaceLinkRecord(ctx, tx, actor.TenantID(), projectID, recordID, true, false)
	}
	record, err := crossSpaceUpdateRecord(ctx, access, recordID)
	if err != nil {
		return crossSpaceLinkRecord{}, err
	}
	endpoint, err := loadCrossSpaceLinkRecord(ctx, tx, actor.TenantID(), projectID, recordID, false)
	endpoint.values = record.Values
	return endpoint, err
}

func resolveCrossSpaceViewAttachment(ctx context.Context, access recordAccess, _ int64, typeID string,
	input crossspacemodel.CreateRecordCrossSpaceRelatedView,
) (*resolvedCrossSpaceViewAttachment, error) {
	tx, actor := access.tx, access.actor
	if _, _, err := authorizeRecordForm(ctx, tx, actor, input.AnchorProjectID, true); err != nil {
		return nil, maskCrossSpaceLinkMissing(err)
	}
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, input.AnchorProjectID, input.AnchorRecordID, true)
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
		link:             crossspacemodel.CreateCrossSpaceRecordLinkInput{RelationID: view.relation.ID, TargetProjectID: anchor.ProjectID, TargetRecordID: anchor.ID},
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
	sharedProject   bool
}

func lockRecordCreationScope(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string,
	values map[string][]workitemmodel.CrossSpaceFieldValue, viewAnchorProject string, dateRuleProjects []string, sharedProject bool,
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
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return RecordCreationScope{}, err
	}
	if actor.Kind() == authz.Member {
		if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID()); err != nil {
			return RecordCreationScope{}, err
		}
	}
	if len(targets) == 0 && len(dateRuleProjects) == 0 {
		if sharedProject {
			revision, err := lockSharedRecordCreationProjectRevision(ctx, tx, actor, projectID)
			return RecordCreationScope{tx: tx, revision: revision, targetsLocked: true, dateRulesLocked: true, sharedProject: true}, err
		}
		revision, err := lockProjectWriteRevision(ctx, tx, actor, projectID, applicationScopeWorkItemsWrite, false)
		return RecordCreationScope{tx: tx, revision: revision, targetsLocked: true, dateRulesLocked: true}, err
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return RecordCreationScope{}, applicationOperationForbidden()
	}
	locked, err := lockRecordCreationProjects(ctx, tx, actor, projectID, targets, dateRuleProjects, false, false)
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

func lockSharedRecordCreationProjectRevision(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (int64, error) {
	var revision int64
	var err error
	switch actor.Kind() {
	case authz.Installation:
		revision, err = applicationProjectRevisionWithLock(ctx, tx, actor, projectID, applicationScopeWorkItemsWrite, applicationWriteShared)
	case authz.Member:
		var role string
		revision, role, err = authzread.ShareProjectRoleAccess(ctx, tx, actor.Subject, projectID)
		if err == nil && role == "viewer" {
			err = forbidden("project_read_only", "当前成员没有项目写权限")
		}
	default:
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return revision, nil
}

const (
	sqlLockCreationProjectsMember = `WITH ` + sqlCrossSpaceMemberProjectsCTE + `
		SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND p.deleted_at IS NULL
		AND ($2 = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL))`
	sqlLockCreationProjectsApp = `WITH ` + sqlCrossSpaceAppProjectsCTE + `
		SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND p.deleted_at IS NULL`
	sqlLockImportProjectsAnchor = ` SELECT p.id FROM projects p LEFT JOIN accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND project_scope_is_active(p.tenant_id, p.id)`
	sqlLockImportProjectsMember = `WITH ` + sqlCrossSpaceMemberProjectsCTE + sqlLockImportProjectsAnchor + `
		AND ($2 = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL))`
	sqlLockImportProjectsApp   = `WITH ` + sqlCrossSpaceAppProjectsCTE + sqlLockImportProjectsAnchor
	sqlLockCreationProjectRole = ` AND (p.id = $4 OR (peer.id IS NOT NULL AND (NOT $5::boolean OR peer.editor)))
		ORDER BY p.id COLLATE "C"`
	sqlLockCreationProjectShare  = sqlLockCreationProjectRole + ` FOR SHARE OF p`
	sqlLockCreationProjectUpdate = sqlLockCreationProjectRole + ` FOR UPDATE OF p`
)

func lockRecordCreationProjects(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, anchorProjectID string,
	targets map[string]bool, dateSources []string, importBatch, sharedProject bool,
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
	application := actor.IsApplication()
	identity := actor.MemberID()
	if application {
		identity = actor.InstallationID()
	}
	locked := make(map[string]bool, len(ids))
	for start := 0; start < len(ids); {
		write := writeLocks[ids[start]]
		end := start + 1
		for end < len(ids) && writeLocks[ids[end]] == write {
			end++
		}
		exclusive := write && !sharedProject
		args := []any{actor.TenantID(), identity, ids[start:end], anchorProjectID, write}
		var rows *sql.Rows
		var err error
		switch {
		case importBatch && application && exclusive:
			rows, err = tx.QueryContext(ctx, sqlLockImportProjectsApp+sqlLockCreationProjectUpdate, args...)
		case importBatch && application:
			rows, err = tx.QueryContext(ctx, sqlLockImportProjectsApp+sqlLockCreationProjectShare, args...)
		case importBatch && exclusive:
			rows, err = tx.QueryContext(ctx, sqlLockImportProjectsMember+sqlLockCreationProjectUpdate, args...)
		case importBatch:
			rows, err = tx.QueryContext(ctx, sqlLockImportProjectsMember+sqlLockCreationProjectShare, args...)
		case application && exclusive:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsApp+sqlLockCreationProjectUpdate, args...)
		case application:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsApp+sqlLockCreationProjectShare, args...)
		case exclusive:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsMember+sqlLockCreationProjectUpdate, args...)
		default:
			rows, err = tx.QueryContext(ctx, sqlLockCreationProjectsMember+sqlLockCreationProjectShare, args...)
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
	// A date default can attach a new incident rule to the existing source
	// plan. Fence only admitted sources before this transaction stages rows.
	var admittedDateSources []string
	for _, projectID := range dateSources {
		if _, admitted := locked[projectID]; admitted {
			admittedDateSources = append(admittedDateSources, projectID)
		}
	}
	if len(admittedDateSources) > 0 {
		if _, err := tx.ExecContext(ctx, planningtx.ScheduleGraphWriteLockSQL, actor.TenantID(), admittedDateSources); err != nil {
			return nil, err
		}
	}
	return locked, nil
}

func hasRequiredCrossSpaceField(kind configmodel.ProjectWorkItemType, workflowID string) bool {
	return slices.ContainsFunc(kind.CrossSpaceFields, func(field crossspacemodel.ProjectCrossSpaceFieldDefinition) bool {
		return field.RequiredOnCreate && field.Applies("create", workflowID)
	})
}

func prepareCrossSpaceFieldLinks(ctx context.Context, access recordAccess, kind configmodel.ProjectWorkItemType, workflowID string,
	values map[string][]workitemmodel.CrossSpaceFieldValue, expectedRevision *int64, attachment *resolvedCrossSpaceViewAttachment,
) ([]crossspacemodel.CreateCrossSpaceRecordLinkInput, error) {
	var links []crossspacemodel.CreateCrossSpaceRecordLinkInput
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
	fields := indexBy(kind.CrossSpaceFields, func(field crossspacemodel.ProjectCrossSpaceFieldDefinition) string { return field.ID })
	bindings := crossspacemodel.FieldRelationIDs(snapshot.Bindings, kind.ID)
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
			links = append(links, crossspacemodel.CreateCrossSpaceRecordLinkInput{RelationID: relationID, TargetProjectID: target.ProjectID, TargetRecordID: target.RecordID})
		}
	}
	if len(links) > crossspacemodel.MaxCreateFieldValues {
		return nil, crossspacemodel.InvalidFieldValues()
	}
	slices.SortStableFunc(links, func(a, b crossspacemodel.CreateCrossSpaceRecordLinkInput) int {
		return strings.Compare(a.RelationID, b.RelationID)
	})
	return links, nil
}

func requireCrossSpaceRelatedViewFilterMatch(ctx context.Context, access recordAccess,
	filter *crossspacemodel.CrossSpaceRelatedViewFilter, recordID string,
) error {
	matches, err := crossSpaceRelatedViewFilterMatches(ctx, access, filter, recordID)
	if err == nil && !matches {
		return conflict("cross_space_related_view_filter_mismatch", "工作项不符合此跨空间关联视图的筛选条件，或当前身份无权读取筛选字段")
	}
	return err
}

func crossSpaceRelatedViewFilterMatches(ctx context.Context, access recordAccess,
	filter *crossspacemodel.CrossSpaceRelatedViewFilter, recordID string,
) (bool, error) {
	if filter == nil {
		return true, nil
	}
	filterJSON, err := compilePortableFilterNodes(filter)
	if err != nil {
		return false, err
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
	return matches, err
}

func requireCrossSpaceRelatedViewWriteFilter(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, recordID, viewID string, targets []workitembiz.RelatedViewAttachTarget) error {
	anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID, true)
	if err != nil {
		return err
	}
	anchor.access.writing = true
	view, err := findConfiguredDetailLinkView(ctx, anchor.access, recordID, anchor.configRevision, viewID, false)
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
	SourceEndpoint, TargetEndpoint     crossspacemodel.CrossSpaceRelationEndpoint
	SourceDefinition, TargetDefinition crossSpacePrerequisiteDefinition
	Grant                              crossspacemodel.CrossSpaceFlowGrant      `json:"grant"`
	GrantWorkflows                     []crossspacemodel.CrossSpaceFlowWorkflow `json:"grantWorkflows"`
	RuleGrantRevision                  int64                                    `json:"ruleGrantRevision"`
	Rule                               crossspacemodel.CrossSpaceFlowRule       `json:"rule"`
	ReceiverAdopted                    configmodel.ProjectWorkflow              `json:"receiverAdopted"`
	ReceiverPinned                     *recordFlowSnapshot                      `json:"receiverPinned"`
	Origins                            []crossSpacePrerequisiteOrigin           `json:"origins"`
}

func crossSpaceFlowPinnedDefinition(pinned *recordFlowSnapshot, workflowID string) configmodel.ProjectWorkflow {
	if pinned == nil {
		return configmodel.ProjectWorkflow{}
	}
	return configmodel.ProjectWorkflow{ID: workflowID, Statuses: pinned.Statuses, Transitions: pinned.Transitions, NodeFlow: pinned.NodeFlow}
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
	sourceCatalog := configengine.ProjectCrossSpaceFlowCatalog(snapshot.SourceDefinition.Revision, snapshot.SourceDefinition.Snapshot, sourceKind, snapshot.SourceEndpoint)
	targetCatalog := configengine.ProjectCrossSpaceFlowCatalog(snapshot.TargetDefinition.Revision, snapshot.TargetDefinition.Snapshot, targetKind, snapshot.TargetEndpoint)
	grant := snapshot.Grant
	grant.Workflows = snapshot.GrantWorkflows
	if !crossspacemodel.CrossSpaceFlowRuleValid(snapshot.Rule, grant, sourceCatalog, targetCatalog) {
		return false
	}
	target := snapshot.Rule.Target
	if !crossspacemodel.CrossSpaceFlowPrerequisiteTargetAllowed(target, []crossspacemodel.CrossSpaceFlowWorkflow{
		configengine.ProjectCrossSpaceFlowPrerequisiteTarget(snapshot.ReceiverAdopted),
	}) || !crossspacemodel.CrossSpaceFlowPrerequisiteTargetAllowed(target, []crossspacemodel.CrossSpaceFlowWorkflow{
		configengine.ProjectCrossSpaceFlowPrerequisiteTarget(crossSpaceFlowPinnedDefinition(snapshot.ReceiverPinned, target.WorkflowID)),
	}) {
		return false
	}
	for _, origin := range snapshot.Origins {
		if !origin.Ready || !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(snapshot.Rule, []crossspacemodel.CrossSpaceFlowWorkflow{
			configengine.ProjectCrossSpaceFlowWorkflow(origin.Adopted, false),
		}) || !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(snapshot.Rule, []crossspacemodel.CrossSpaceFlowWorkflow{
			configengine.ProjectCrossSpaceFlowWorkflow(crossSpaceFlowPinnedDefinition(origin.Pinned, snapshot.Rule.Source.WorkflowID), false),
		}) {
			return false
		}
	}
	return true
}

const projectDefinitionVersionSQL = `(revision = 1 OR definition_draft_revision IS NOT NULL)`

func checkCrossSpaceFlowPrerequisites(ctx context.Context, access recordAccess, recordID string, target crossspacemodel.CrossSpaceFlowTarget,
	collectCause bool,
) (automationmodel.Cause, error) {
	return checkCrossSpaceFlowPrerequisitesForFlow(ctx, access, recordID, "", target, collectCause)
}

func checkCrossSpaceFlowPrerequisitesForFlow(ctx context.Context, access recordAccess, recordID, targetFlowKey string, target crossspacemodel.CrossSpaceFlowTarget,
	collectCause bool,
) (automationmodel.Cause, error) {
	key := gateKey(recordID, target)
	if !collectCause && targetFlowKey == "" && access.facts != nil && access.facts.gates != nil {
		return access.facts.gates[key].result()
	}
	gates, err := access.readFlowGates(ctx, []string{recordID}, targetFlowKey, &target, collectCause)
	if err != nil {
		return automationmodel.Cause{}, err
	}
	return gates[key].result()
}

type flowGateKey struct{ record, from, to, node string }

func gateKey(id string, target crossspacemodel.CrossSpaceFlowTarget) flowGateKey {
	if target.NodeID != "" {
		return flowGateKey{record: id, node: target.NodeID}
	}
	return flowGateKey{record: id, from: target.FromStatusID, to: target.ToStatusID}
}

type flowGate struct {
	gated, linked, blocked bool
	cause                  automationmodel.Cause
}

func (gate flowGate) result() (automationmodel.Cause, error) {
	if gate.blocked || gate.gated && !gate.linked {
		return automationmodel.Cause{}, crossSpaceFlowPrerequisiteUnmet()
	}
	return gate.cause, nil
}

// A nil target selects all pinned transitions and nodes in the read set.
func (access recordAccess) readFlowGates(ctx context.Context, ids []string, targetFlowKey string, target *crossspacemodel.CrossSpaceFlowTarget, collectCause bool) (map[flowGateKey]flowGate, error) {
	all := target == nil
	if all {
		target = &crossspacemodel.CrossSpaceFlowTarget{}
	}
	rows, err := access.tx.QueryContext(ctx, `WITH receiver AS MATERIALIZED (
	SELECT r.project_id, r.id, r.type_id, COALESCE(NULLIF($8::text, ''), r.flow_key) AS flow_key, project.space_id, project.current_config_revision, flow.snapshot AS pinned_flow
	FROM records r JOIN projects project ON (project.tenant_id,project.id)=(r.tenant_id,r.project_id)
	LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND r.archived_at IS NULL AND r.deleted_at IS NULL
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
	AND ($9::boolean OR ($6 <> '' AND configured.rule#>>'{target,nodeId}'=$6)
		OR ($6='' AND COALESCE(configured.rule#>>'{target,nodeId}','')=''
			AND (configured.rule#>>'{target,fromStatusId}',configured.rule#>>'{target,toStatusId}')=($4,$5)))
)
SELECT gate.id, jsonb_build_object(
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
		AND (edge.tenant_id,edge.relation_id,edge.target_project_id,edge.target_record_id)=($1,gate.relation_id,$2,gate.id)
		UNION ALL
		SELECT edge.target_project_id, edge.target_record_id
		FROM cross_space_record_links edge WHERE gate.direction='target_to_source'
		AND (edge.tenant_id,edge.relation_id,edge.source_project_id,edge.source_record_id)=($1,gate.relation_id,$2,gate.id)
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
		ids, target.FromStatusID, target.ToStatusID, target.NodeID, collectCause, targetFlowKey, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gates := make(map[flowGateKey]flowGate)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var snapshot crossSpacePrerequisiteSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return nil, err
		}
		key := gateKey(id, snapshot.Rule.Target)
		gate := gates[key]
		gate.gated = true
		if len(snapshot.Origins) > 0 {
			gate.linked = true
			gate.blocked = gate.blocked || !snapshot.satisfied()
			if collectCause {
				for _, origin := range snapshot.Origins {
					gate.cause = automationmodel.MergeCause(gate.cause, automationmodel.Cause{ProjectID: origin.AutomationProjectID, RunID: origin.AutomationRunID})
				}
			}
		}
		gates[key] = gate
	}
	return gates, rows.Err()
}
