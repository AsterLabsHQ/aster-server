package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
)

const createWorkTimeEntryOperation = "create_work_time_entry"

func workTimePrincipal(subject authz.Subject, requestID string) Principal {
	return Principal{
		TenantID:  subject.TenantID(),
		MemberID:  subject.MemberID(),
		RequestID: requestID,
	}
}

// AuthorizeWorkTimeRecordReadTx checks that subject is a member who can currently
// read the target work item (including archived items) inside tx.
func AuthorizeWorkTimeRecordReadTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) error {
	if subject.Kind() != authz.Member {
		return applicationOperationForbidden()
	}
	access, err := loadRecordAccess(ctx, tx, workTimePrincipal(subject, ""), projectID)
	if err != nil {
		return err
	}
	return access.requireRecordVisibility(ctx, recordID, false)
}

// AuthorizeWorkTimeSummaryReadTx verifies work-item visibility, explicit team
// work-time read policy, and optional manual node access inside tx, returning
// the work item's entity type ID.
func AuthorizeWorkTimeSummaryReadTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, nodeID string) (string, error) {
	if subject.Kind() != authz.Member {
		return "", applicationOperationForbidden()
	}
	actor := workTimePrincipal(subject, "")
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return "", err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return "", err
	}
	record, err := findRecordIncludingArchived(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return "", err
	}
	if err := access.requireTeamWorkTime(ctx, record); err != nil {
		return "", err
	}
	if nodeID != "" {
		if _, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, true); err != nil {
			return "", workTimeEntryNodeError(err)
		}
	}
	return record.TypeID, nil
}

// AuthorizeWorkTimeWriteTx acquires the shared tenant directory and project
// revision locks, verifies work_time.write_own and work-item update policy, and
// returns a post-idempotency callback that validates entity-type and node tracking.
func AuthorizeWorkTimeWriteTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (func(context.Context, string) error, error) {
	if subject.Kind() != authz.Member {
		return nil, applicationOperationForbidden()
	}
	actor := workTimePrincipal(subject, "")
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return nil, err
	}
	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, "", true)
	if err != nil {
		return nil, err
	}
	if revision == 0 {
		return nil, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := authorizeWorkTimeEntryWrite(ctx, tx, actor, projectID, recordID)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, nodeID string) error {
		if err := access.requireWorkTimeTracking(ctx, recordID, nodeID); err != nil {
			return err
		}
		if nodeID != "" {
			scope, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, false)
			if err != nil {
				return workTimeEntryNodeError(err)
			}
			if !scope.eligible[actor.MemberID] {
				return &Error{Code: "work_time_entry_node_forbidden", Message: "只有当前节点负责人可以登记实际工时", Status: 403}
			}
			if scope.node.TimeTrackingDisabled {
				return workTimeTrackingForbidden()
			}
		}
		return nil
	}, nil
}

// LookupWorkTimeIdempotencyTx reads an accepted create_work_time_entry receipt
// inside tx and verifies its request hash.
func LookupWorkTimeIdempotencyTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte) ([]byte, bool, error) {
	scope := newIdempotencyReceiptScope(workTimePrincipal(subject, ""), projectID, createWorkTimeEntryOperation, key)
	receipt, err := lookupIdempotencyReceipt(ctx, tx, scope)
	if err != nil || receipt == nil {
		return nil, false, err
	}
	if err := receipt.RequireHash(digest, "该幂等键已用于不同的登记请求"); err != nil {
		return nil, false, err
	}
	return receipt.Response, true, nil
}

// SaveWorkTimeIdempotencyTx persists a create_work_time_entry receipt inside tx.
func SaveWorkTimeIdempotencyTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error {
	scope := newIdempotencyReceiptScope(workTimePrincipal(subject, ""), projectID, createWorkTimeEntryOperation, key)
	return saveIdempotencyReceipt(ctx, tx, scope, digest, response)
}

// AppendWorkTimeEntryOutboxTx records a work_time_entry.* event in the project outbox/audit log.
func AppendWorkTimeEntryOutboxTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, recordID, entryID string, revision int64, eventType string) error {
	return appendEvent(ctx, tx, workTimePrincipal(subject, requestID), projectID, eventType,
		eventResource{Type: "work_time_entry", ID: entryID, Revision: revision},
		map[string]string{"workItemId": recordID})
}

// PlanningActor converts a legacy Principal into a planningkit.Actor preserving
// verified subject and installation bearer proofs.
func PlanningActor(principal Principal) planningkit.Actor {
	subject, _ := principal.AuthorizationSubject()
	bearer, _ := principal.InstallationBearer()
	return planningkit.Actor{
		Subject:   subject,
		Bearer:    bearer,
		RequestID: principal.RequestID,
	}
}

// PrincipalFromPlanningActor converts a planningkit.Actor back into a legacy
// Principal for transaction-bound read collaborators and event emission.
func PrincipalFromPlanningActor(actor planningkit.Actor) Principal {
	if actor.IsSystem() {
		return Principal{TenantID: actor.SystemTenantID, RequestID: actor.RequestID}
	}
	if actor.IsApplication() {
		if principal, err := PrincipalFromInstallationBearer(actor.Bearer); err == nil {
			principal.RequestID = actor.RequestID
			return principal
		}
		return Principal{
			TenantID:       actor.TenantID(),
			MemberID:       actor.MemberID(),
			AppID:          actor.ApplicationID(),
			InstallationID: actor.InstallationID(),
			RequestID:      actor.RequestID,
		}
	}
	if actor.Kind() == authz.Member {
		return Principal{
			TenantID:  actor.TenantID(),
			MemberID:  actor.MemberID(),
			RequestID: actor.RequestID,
		}
	}
	return Principal{RequestID: actor.RequestID}
}

// AppendPlanningProjectEventTx appends a project-scoped audit and outbox event
// inside the caller's write transaction.
func AppendPlanningProjectEventTx(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	return appendEvent(ctx, tx, PrincipalFromPlanningActor(actor), projectID, eventType,
		eventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
}

// VerifyCrossProjectDateRuleBindingEndpointTx verifies that a peer project plan
// activity endpoint exists, is published, and satisfies the actor's update
// policy inside tx without performing any SQL writes.
func VerifyCrossProjectDateRuleBindingEndpointTx(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, endpoint planningkit.CrossProjectPlanEndpoint, write bool) (planningkit.DateRuleBindingVersion, error) {
	return projectCrossProjectDateRuleBindingVersion(ctx, tx, PrincipalFromPlanningActor(actor), endpoint, write)
}

// LoadRecordNodePersonalPlanContextTx authorizes and loads read-only work-item,
// workflow-node, editability, baseline, and dynamic-allocation callbacks inside tx.
func LoadRecordNodePersonalPlanContextTx(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID, recordID, nodeID string, write bool) (planningkit.PersonalPlanContext, error) {
	principal := PrincipalFromPlanningActor(actor)
	var access recordAccess
	var err error
	if write {
		access, err = loadRecordWriteAccess(ctx, tx, principal, projectID)
		if err != nil {
			return planningkit.PersonalPlanContext{}, err
		}
	} else {
		var revision int64
		access, revision, err = authorizeRecordResourceRead(ctx, tx, principal, projectID, "record_node_personal_plan.read")
		if err != nil {
			return planningkit.PersonalPlanContext{}, err
		}
		if revision == 0 {
			return planningkit.PersonalPlanContext{}, conflict("project_unpublished", "项目尚未发布工作项配置")
		}
	}
	scope, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, false)
	if err != nil {
		return planningkit.PersonalPlanContext{}, err
	}
	record, flow, node := scope.record, scope.flow, scope.node
	isOwner := scope.eligible[access.memberID()]
	owners := slices.Sorted(maps.Keys(scope.eligible))
	workItemRevision, err := access.workItemRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return planningkit.PersonalPlanContext{}, err
	}
	return planningkit.PersonalPlanContext{
		ConfiguredMode:   effectiveNodeScheduleMode(node),
		RecordRevision:   record.Revision,
		WorkItemRevision: planningkit.WorkItemRevision(workItemRevision),
		Owners:           owners,
		IsOwner:          isOwner,
		CanChangeMode: func(ctx context.Context, phase string) (bool, error) {
			if access.actor.IsApplication() || (!access.admin && !access.projectEditor) || (!access.admin && !isOwner) ||
				!recordNodeAssigneePhaseEditable(node, record, *flow, phase, true) {
				return false, nil
			}
			action, err := access.loadRecordActionAccess(ctx, recordID)
			if err != nil {
				return false, err
			}
			return action.allows(ctx, access, record, action.policy.Update, access.writing)
		},
		LoadNodeBaseline: func(ctx context.Context) (*planningkit.Schedule, error) {
			settings, err := loadRecordPlanSettings(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
			if err != nil {
				return nil, err
			}
			return toPlanningKitSchedule(recordNodePlanBaseline(settings, nodeID)), nil
		},
		ProjectDynamic: func(ctx context.Context, baseline *planningkit.Schedule, owners []string) (*planningkit.Schedule, *planningkit.Schedule, planningkit.RecordNodeDynamicPlan, error) {
			summary, own, dynamic, err := projectRecordNodeDynamicPlan(ctx, access, recordID, nodeID, fromPlanningKitSchedule(baseline), owners)
			if err != nil {
				return nil, nil, planningkit.RecordNodeDynamicPlan{}, err
			}
			return toPlanningKitSchedule(summary), toPlanningKitSchedule(own), planningkit.RecordNodeDynamicPlan(dynamic), nil
		},
	}, nil
}

func toPlanningKitSchedule(schedule *Schedule) *planningkit.Schedule {
	if schedule == nil {
		return nil
	}
	converted := &planningkit.Schedule{
		StartDate: schedule.StartDate,
		DueDate:   schedule.DueDate,
	}
	if schedule.EstimateMinutes != nil {
		minutes := *schedule.EstimateMinutes
		converted.EstimateMinutes = &minutes
	}
	return converted
}

func fromPlanningKitSchedule(schedule *planningkit.Schedule) *Schedule {
	if schedule == nil {
		return nil
	}
	converted := &Schedule{
		StartDate: schedule.StartDate,
		DueDate:   schedule.DueDate,
	}
	if schedule.EstimateMinutes != nil {
		minutes := *schedule.EstimateMinutes
		converted.EstimateMinutes = &minutes
	}
	return converted
}

func authorizeWorkTimeEntryWrite(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string) (recordAccess, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "work_time.write_own")
	if err != nil {
		return recordAccess{}, err
	}
	access, err := loadRecordWriteAccess(ctx, scope.Transaction(), actor, scope.ProjectID())
	if err != nil {
		return recordAccess{}, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return recordAccess{}, err
	}
	record, err := findRecord(ctx, scope.Transaction(), scope.TenantID(), scope.ProjectID(), recordID)
	if err != nil {
		return recordAccess{}, err
	}
	action, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return recordAccess{}, err
	}
	if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
		return recordAccess{}, err
	}
	return access, nil
}

func (access recordAccess) requireWorkTimeTracking(ctx context.Context, recordID, nodeID string) error {
	var mode string
	err := access.tx.QueryRowContext(ctx, `SELECT kind.work_time_tracking FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID, access.projectID, recordID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return workTimeTrackingForbidden()
	}
	if err != nil {
		return err
	}
	mode = effectiveWorkTimeTracking(mode)
	if mode == WorkTimeTrackingAll || mode == WorkTimeTrackingWorkItem && nodeID == "" || mode == WorkTimeTrackingNode && nodeID != "" {
		return nil
	}
	return workTimeTrackingForbidden()
}

func workTimeTrackingForbidden() error {
	return &Error{Code: "work_time_tracking_disabled", Message: "当前工作项类型或流程节点不允许此类工时登记", Status: 403}
}

func workTimeEntryNodeError(err error) error {
	var problem *Error
	if errors.As(err, &problem) && (problem.Code == "node_personal_plan_not_found" || problem.Code == "record_node_flow_not_found") {
		return missing("work_time_entry_node_not_found", "流程节点不存在或无法访问")
	}
	return err
}

// The caller must have applied the current work-item visibility check. A type
// must opt into this read, including when the caller is a project administrator.
func (access recordAccess) requireTeamWorkTime(ctx context.Context, record Record) error {
	action, err := access.loadCurrentRecordActionAccess(ctx, record.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return workTimeSummaryForbidden()
	}
	if err != nil {
		return err
	}
	allowed, err := action.allowsExplicitMemberRead(ctx, access, record, action.policy.TeamWorkTime)
	if err != nil {
		return err
	}
	if !allowed {
		return workTimeSummaryForbidden()
	}
	return nil
}

func workTimeSummaryForbidden() error {
	return &Error{Code: "work_time_summary_forbidden", Message: "当前成员没有查看团队工时的权限", Status: 403}
}

// --- Read-only planning projection and configmodel validation helpers ---

type (
	CrossProjectPlanEndpoint = planningkit.CrossProjectPlanEndpoint
	RecordPlanMilestone      = planningkit.RecordPlanMilestone
	RecordPlanDateRule       = planningkit.RecordPlanDateRule
	PlanSettingsRevision     = planningkit.PlanSettingsRevision
)

type RecordPlanNodeSchedule struct {
	NodeID   string   `json:"nodeId"`
	Schedule Schedule `json:"schedule"`
}

type RecordPlanSettings struct {
	Revision      int64                    `json:"-"`
	RevisionToken PlanSettingsRevision     `json:"revision,omitempty"`
	NodeSchedules []RecordPlanNodeSchedule `json:"nodeSchedules"`
	Milestones    []RecordPlanMilestone    `json:"milestones"`
}

const (
	currentRecordTaskNodeScope   = planningkit.CurrentRecordTaskNodeScopeSQL
	taskDependencyFinishToStart  = planningkit.TaskDependencyFinishToStart
	taskDependencyFinishToFinish = planningkit.TaskDependencyFinishToFinish
	maxRecordPlanWorkdays        = planningkit.MaxRecordPlanWorkdays
)

func scheduleLinkEnabled(linked *bool) bool {
	return planningkit.ScheduleLinkEnabled(linked)
}

func validRecordPlanRuleDate(value string) bool {
	return planningkit.ValidRecordPlanRuleDate(value)
}

func planDeliverableIncomplete() error {
	return planningkit.PlanDeliverableIncomplete()
}

func planDeliverableConclusionUnmet() error {
	return planningkit.PlanDeliverableConclusionUnmet()
}

func normalizeProjectPlanDraftPermissions(flow *ProjectNodeFlow) error {
	return configmodel.NormalizeProjectPlanDraftPermissions(flow)
}

func validateProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, boundRoles map[string]bool) error {
	return configmodel.ValidateProjectPlanDraftRoles(policy, boundRoles)
}

func validateDefinedProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, roles map[string]ProjectRoleDefinition) error {
	return configmodel.ValidateDefinedProjectPlanDraftRoles(policy, roles)
}

func validateTaskTemplateInitialLinks(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) error {
	return configmodel.ValidateTaskTemplateInitialLinks(template, items, relations)
}

func firstInvalidTaskTemplateInitialLink(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) (TaskTemplateItem, error) {
	return configmodel.FirstInvalidTaskTemplateInitialLink(template, items, relations)
}

func validateTaskTemplateOwnerNodes(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	return configmodel.ValidateTaskTemplateOwnerNodes(template, parent, workflows)
}

func validateTaskTemplateNodeDependencies(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	return configmodel.ValidateTaskTemplateNodeDependencies(template, parent, workflows)
}

func validateTaskTemplateNodeDependencyShape(template TaskTemplate) error {
	return configmodel.ValidateTaskTemplateNodeDependencyShape(template)
}

func normalizeTaskTemplateScheduleRules(template *TaskTemplate) error {
	return configmodel.NormalizeTaskTemplateScheduleRules(template)
}

func invalidTaskTemplateOwnerNode() error {
	return configmodel.InvalidTaskTemplateOwnerNode()
}

func hasDisabledTaskTemplateTarget(template TaskTemplate, disabled map[string]bool) bool {
	return configmodel.HasDisabledTaskTemplateTarget(template, disabled)
}

func visibleRecordNodeTasksSQL() string {
	return parameterizedVisibleRecordNodeTasksSQL("$1", "$2", "$3", "$4", "$5", "$6")
}

func parameterizedVisibleRecordNodeTasksSQL(tenantParam, projectParam, recordParam, nodeParam, memberParam, adminParam string) string {
	return `FROM records r
		JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + `
		JOIN records task ON (task.tenant_id,task.project_id,task.id)=(binding.tenant_id,binding.project_id,binding.task_id)
		WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=(` + tenantParam + `,` + projectParam + `,` + recordParam + `,` + nodeParam + `)
			AND ` + authzsql.RowVisible(authzsql.Table("task"), authzsql.Ref(memberParam), authzsql.Ref(adminParam), authzsql.Active)
}

func loadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error) {
	items := []TaskTemplate{}
	if revision == 0 {
		return items, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(snapshot->'taskTemplates', 'null'::jsonb), '[]'::jsonb)
		FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`,
		tenantID, projectID, revision).Scan(&raw)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func loadRecordPlanSettings(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (RecordPlanSettings, error) {
	var settings RecordPlanSettings
	var nodes, milestones []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(plan.revision, 0),
		CASE WHEN plan.flow_config_revision = r.flow_config_revision AND plan.flow_key = r.flow_key
			THEN plan.node_schedules ELSE '[]'::jsonb END,
		COALESCE(plan.milestones, '[]'::jsonb)
		FROM records r LEFT JOIN LATERAL (
			SELECT revision, flow_config_revision, flow_key, node_schedules, milestones
			FROM record_plan_revisions
			WHERE tenant_id = r.tenant_id AND project_id = r.project_id AND record_id = r.id
			ORDER BY revision DESC LIMIT 1
		) plan ON true
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3`, tenantID, projectID, recordID).
		Scan(&settings.Revision, &nodes, &milestones)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordPlanSettings{}, invisibleRecord()
	}
	if err != nil {
		return RecordPlanSettings{}, err
	}
	if err := json.Unmarshal(nodes, &settings.NodeSchedules); err != nil {
		return RecordPlanSettings{}, err
	}
	if err := json.Unmarshal(milestones, &settings.Milestones); err != nil {
		return RecordPlanSettings{}, err
	}
	return settings, nil
}

func validateRecordTaskOwnerNode(ctx context.Context, access recordAccess, parent Record, nodeID string, requireUpdate bool) error {
	if !parent.HasNodeFlow {
		return planningkit.RecordNodeTaskNotFound()
	}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return planningkit.RecordNodeTaskNotFound()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if index < 0 {
		return planningkit.RecordNodeTaskNotFound()
	}
	node := flow.NodeFlow.Nodes[index]
	if node.Completion == automaticNodeCompletion {
		return planningkit.RecordNodeTaskNotFound()
	}
	if !node.Restricted || access.admin {
		return nil
	}
	if access.actor.IsApplication() {
		return planningkit.RecordNodeTaskNotFound()
	}
	if requireUpdate {
		delegation, err := resolveBusinessLineNodeGrant(ctx, access, parent)
		if err != nil {
			return err
		}
		if delegation == businessLineNodeSuperAdmin {
			return nil
		}
		return planningkit.RecordNodeTaskNotFound()
	}
	var explicit []string
	if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID)
		if err != nil {
			return err
		}
		explicit = sets[nodeID]
	}
	eligible, _, err := resolveRecordNodeAssignees(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID, parent.RoleAssignments, node, explicit)
	if err != nil {
		return err
	}
	if eligible[access.memberID()] {
		return nil
	}
	delegation, err := resolveBusinessLineNodeGrant(ctx, access, parent)
	if err != nil {
		return err
	}
	if delegation == businessLineNodeSuperAdmin {
		return nil
	}
	return planningkit.RecordNodeTaskNotFound()
}

func requireRecordPlanScheduleRoot(ctx context.Context, access recordAccess, recordID string) (Record, error) {
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return Record{}, err
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return Record{}, err
	}
	action, err := access.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return Record{}, err
	}
	if err := action.require(ctx, access, record, action.policy.Update, access.writing); err != nil {
		return Record{}, err
	}
	return record, nil
}

func requireCrossProjectPlanEndpoint(ctx context.Context, access recordAccess, rootID string, endpoint planningkit.PlanActivityEndpoint) error {
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return err
	}
	if endpoint.RecordID != rootID {
		var inPlan bool
		err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE tree AS (
			SELECT id, 0 AS depth FROM records
			WHERE (tenant_id,project_id,id)=($1,$2,$3) AND archived_at IS NULL AND deleted_at IS NULL
			UNION ALL
			SELECT r.id, t.depth+1 FROM tree t
			JOIN tasks task ON (task.tenant_id,task.project_id,task.owner_id)=($1,$2,t.id)
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(task.tenant_id,task.project_id,task.id)
			WHERE t.depth < 16 AND r.archived_at IS NULL AND r.deleted_at IS NULL
		) SELECT EXISTS (SELECT 1 FROM tree WHERE id=$4)`,
			access.actor.TenantID, access.projectID, rootID, endpoint.RecordID).Scan(&inPlan)
		if err != nil {
			return err
		}
		if !inPlan {
			return invisibleRecord()
		}
		if err := access.requireRecordVisibility(ctx, endpoint.RecordID, true); err != nil {
			return err
		}
	}
	if endpoint.NodeID != "" {
		record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, endpoint.RecordID)
		if err != nil {
			return err
		}
		return validateRecordTaskOwnerNode(ctx, access, record, endpoint.NodeID, false)
	}
	return nil
}
