package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const maxRecordWorkflowMigrationBatch = 50

type RecordWorkflowMigrationInput struct {
	ExpectedConfigRevision int64                                 `json:"expectedConfigRevision"`
	Records                []RecordWorkflowMigrationRecordInput  `json:"records"`
	GroupMappings          []RecordWorkflowMigrationGroupMapping `json:"groupMappings,omitempty"`
}

type RecordWorkflowMigrationRecordInput struct {
	RecordID         string                               `json:"recordId"`
	ExpectedRevision WorkItemRevision                     `json:"expectedRevision,omitempty"`
	TargetWorkflowID string                               `json:"targetWorkflowId,omitempty"`
	TargetStatusID   string                               `json:"targetStatusId,omitempty"`
	NodeMappings     []RecordWorkflowMigrationNodeMapping `json:"nodeMappings,omitempty"`
	CompleteNodeIDs  []string                             `json:"completeNodeIds,omitempty"`
	RoleMappings     []RecordWorkflowMigrationRoleMapping `json:"roleMappings,omitempty"`
}

type RecordWorkflowMigrationOption struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Automatic bool   `json:"automatic,omitempty"`
}

type RecordWorkflowMigrationRoleMapping struct {
	SourceRoleID string `json:"sourceRoleId"`
	TargetRoleID string `json:"targetRoleId"`
}

type RecordWorkflowMigrationRoleChange struct {
	SourceRoleID string `json:"sourceRoleId"`
	SourceName   string `json:"sourceName"`
	TargetRoleID string `json:"targetRoleId,omitempty"`
	TargetName   string `json:"targetName,omitempty"`
	MemberCount  int    `json:"memberCount"`
}

type RecordWorkflowMigrationItem struct {
	RecordID         string           `json:"recordId"`
	Title            string           `json:"title"`
	RecordRevision   WorkItemRevision `json:"recordRevision,omitempty"`
	SourceWorkflowID string           `json:"sourceWorkflowId,omitempty"`
	TargetWorkflowID string           `json:"targetWorkflowId,omitempty"`
	// SourceConfigRevision is the project configuration revision whose flow the item runs on.
	SourceConfigRevision int64                               `json:"sourceConfigRevision,omitempty"`
	SourceStatusID       string                              `json:"sourceStatusId"`
	TargetStatusID       string                              `json:"targetStatusId,omitempty"`
	AvailableWorkflows   []RecordWorkflowMigrationOption     `json:"availableWorkflows"`
	AvailableStatuses    []WorkflowStatus                    `json:"availableStatuses"`
	AvailableRoles       []RecordWorkflowMigrationOption     `json:"availableRoles"`
	SourceNodes          []RecordWorkflowMigrationOption     `json:"sourceNodes"`
	TargetNodes          []RecordWorkflowMigrationOption     `json:"targetNodes"`
	NodeChanges          []RecordWorkflowMigrationNodeChange `json:"nodeChanges"`
	RoleChanges          []RecordWorkflowMigrationRoleChange `json:"roleChanges"`
	Issues               []ConfigurationIssue                `json:"issues"`
	Action               string                              `json:"action"`
}

type RecordWorkflowMigrationPreview struct {
	ProjectConfigRevision int64                          `json:"projectConfigRevision"`
	Items                 []RecordWorkflowMigrationItem  `json:"items"`
	Groups                []RecordWorkflowMigrationGroup `json:"groups"`
	CanApply              bool                           `json:"canApply"`
	PreviewHash           string                         `json:"previewHash,omitempty"`
}

type RecordWorkflowMigrationResult struct {
	Items    []Record                         `json:"items"`
	Outcomes []RecordWorkflowMigrationOutcome `json:"outcomes"`
}

type recordWorkflowMigrationScope struct {
	access     recordAccess
	definition ProjectDefinition
	config     int64
	kinds      map[string]ProjectWorkItemType
	flows      map[string]ProjectWorkflow
	groups     *recordWorkflowMigrationGroups
}

type recordWorkflowMigrationEntry struct {
	item                 RecordWorkflowMigrationItem
	before, after        Record
	sourceRevision       int64
	flow                 recordFlowSnapshot
	state                recordNodeState
	reviewIssueGateMoves []recordReviewIssueGateMove
}

func (s *Store) PreviewRecordWorkflowMigration(ctx context.Context, actor Principal, projectID string, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, error) {
	ctx = s.withReviewWriter(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordWorkflowMigrationPreview{}, err
	}
	defer tx.Rollback()
	scope, err := prepareRecordWorkflowMigration(ctx, tx, actor, projectID, input, false)
	if err != nil {
		return RecordWorkflowMigrationPreview{}, err
	}
	preview, _, err := scope.plan(ctx, input)
	if err != nil {
		return RecordWorkflowMigrationPreview{}, err
	}
	return preview, tx.Commit()
}

func (s *Store) ApplyRecordWorkflowMigration(ctx context.Context, actor Principal, projectID string, input RecordWorkflowMigrationInput, previewHash string) (RecordWorkflowMigrationResult, error) {
	ctx = s.withNotificationWriter(ctx)
	if err := validateRecordWorkflowMigrationInput(input, true); err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	itemHashes, err := parseWorkflowMigrationPreviewHash(previewHash, len(input.Records))
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	defer tx.Rollback()
	scope, err := prepareRecordWorkflowMigration(ctx, tx, actor, projectID, input, true)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	if err := scope.verifyWorkflowMigrationPreviewHash(input, previewHash, itemHashes); err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	_, entries, err := scope.planWithGroups(ctx, input, true)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	if err := scope.skipChangedWorkflowMigrationEntries(ctx, input, entries, itemHashes); err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	result, err := scope.apply(ctx, entries)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	return result, tx.Commit()
}

func prepareRecordWorkflowMigration(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, input RecordWorkflowMigrationInput, write bool) (recordWorkflowMigrationScope, error) {
	if err := validateRecordWorkflowMigrationInput(input, write); err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	revision, role, err := manageProjectConfiguration(ctx, tx, actor, projectID, write)
	if err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return recordWorkflowMigrationScope{}, conflict("stale_config_revision", "项目配置已更新，请刷新后重新预览")
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	// A space administrator can perform this operation but does not acquire
	// the project administrator's bypass of work item policies.
	access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", write
	return recordWorkflowMigrationScope{access: access, definition: definition, config: revision,
		kinds: indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID }),
		flows: indexBy(definition.Workflows, func(flow ProjectWorkflow) string { return flow.ID })}, nil
}

func validateRecordWorkflowMigrationInput(input RecordWorkflowMigrationInput, requireRevisions bool) error {
	if input.ExpectedConfigRevision < 1 {
		return invalid("invalid_revision", "请提供当前项目配置修订号")
	}
	if len(input.Records) == 0 || len(input.Records) > maxRecordWorkflowMigrationBatch {
		return invalid("invalid_workflow_migration_records", "一次请选择 1 至 50 条工作项")
	}
	seen := make(map[string]bool, len(input.Records))
	for _, item := range input.Records {
		if !ValidWorkItemID(item.RecordID) || seen[item.RecordID] ||
			((requireRevisions || item.ExpectedRevision != "") && !item.ExpectedRevision.Valid()) ||
			(item.TargetWorkflowID != "" && !configIdentifier.MatchString(item.TargetWorkflowID)) ||
			(item.TargetStatusID != "" && !configIdentifier.MatchString(item.TargetStatusID)) ||
			len(item.NodeMappings) > 50 || len(item.CompleteNodeIDs) > 50 || len(item.RoleMappings) > 80 {
			return invalid("invalid_workflow_migration_record", "工作项标识、版本或升级选择无效")
		}
		seen[item.RecordID] = true
	}
	return validateWorkflowMigrationGroupMappings(input.GroupMappings)
}

func (scope recordWorkflowMigrationScope) plan(ctx context.Context, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, []recordWorkflowMigrationEntry, error) {
	return scope.planWithGroups(ctx, input, false)
}

func (scope recordWorkflowMigrationScope) planWithGroups(ctx context.Context, input RecordWorkflowMigrationInput, allowMissingGroups bool) (RecordWorkflowMigrationPreview, []recordWorkflowMigrationEntry, error) {
	preview := RecordWorkflowMigrationPreview{ProjectConfigRevision: scope.config,
		Items: make([]RecordWorkflowMigrationItem, 0, len(input.Records))}
	scope.groups = newRecordWorkflowMigrationGroups(input.GroupMappings)
	entries := make([]recordWorkflowMigrationEntry, 0, len(input.Records))
	for _, item := range input.Records {
		entry, err := scope.planEntry(ctx, item)
		if err != nil {
			return RecordWorkflowMigrationPreview{}, nil, err
		}
		entries = append(entries, entry)
	}
	preview.Groups = scope.groups.list()
	if !allowMissingGroups && !scope.groups.allMappingsUsed() {
		return RecordWorkflowMigrationPreview{}, nil, invalid("invalid_workflow_migration_group_mapping", "请选择当前预览中的升级分组")
	}
	scope.groups.requireSharedChoices(preview.Groups, entries)
	if err := scope.checkBatchPredecessors(ctx, input, entries); err != nil {
		return RecordWorkflowMigrationPreview{}, nil, err
	}
	for i := range entries {
		entry := &entries[i]
		if len(entry.item.Issues) != 0 {
			entry.item.Action = "blocked"
		} else {
			preview.CanApply = true
		}
		preview.Items = append(preview.Items, entry.item)
	}
	if !preview.CanApply {
		return preview, entries, nil
	}
	itemHashes, err := workflowMigrationItemHashes(entries)
	if err != nil {
		return RecordWorkflowMigrationPreview{}, nil, err
	}
	preview.PreviewHash, err = scope.workflowMigrationPreviewHash(input, itemHashes)
	return preview, entries, err
}

func (scope recordWorkflowMigrationScope) checkBatchPredecessors(ctx context.Context, input RecordWorkflowMigrationInput, entries []recordWorkflowMigrationEntry) error {
	for {
		changed, err := scope.checkBatchPredecessorPass(ctx, input, entries)
		if err != nil || !changed {
			return err
		}
	}
}

func (scope recordWorkflowMigrationScope) checkBatchPredecessorPass(ctx context.Context, input RecordWorkflowMigrationInput, entries []recordWorkflowMigrationEntry) (bool, error) {
	plannedCategories := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.canMigrate() {
			plannedCategories[entry.after.ID] = statusCategory(entry.after.Workflow, entry.after.Status)
		}
	}
	changed := false
	for i := range entries {
		entry := &entries[i]
		if !entry.canMigrate() {
			continue
		}
		prior := statusCategory(entry.before.Workflow, entry.before.Status)
		next := statusCategory(entry.after.Workflow, entry.after.Status)
		checkFinish := prior != "done" && next == "done"
		if checkFinish {
			if err := requireTaskPlanDeliverablesCompletedWithStatuses(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before, plannedCategories); err != nil {
				if err := entry.validationIssue(err); err != nil {
					return false, err
				}
				changed = true
				continue
			}
		}
		checkStart := len(input.Records[i].CompleteNodeIDs) != 0 || (prior == "todo" && next != "todo") || checkFinish
		if err := validatePlanActivityPredecessors(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID,
			entry.before.ID, "", prior == "todo" && checkStart, checkFinish); err != nil {
			if err := entry.validationIssue(err); err != nil {
				return false, err
			}
			changed = true
			continue
		}
		if len(entry.before.PredecessorIDs) == 0 || (!checkStart && !checkFinish) {
			continue
		}
		dependencies, err := loadTaskDependencies(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before.ID)
		if err != nil {
			return false, err
		}
		for _, dependency := range dependencies {
			if !checkTaskDependencyKind(dependency.Kind, checkStart, checkFinish) {
				continue
			}
			category, planned := plannedCategories[dependency.PredecessorID]
			if !planned {
				predecessor, err := findRecordIncludingArchived(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, dependency.PredecessorID)
				if err != nil {
					if err := entry.validationIssue(err); err != nil {
						return false, err
					}
					changed = true
					break
				}
				category = statusCategory(predecessor.Workflow, predecessor.Status)
			}
			if category != "done" {
				issue := incompleteTaskDependency(dependency.Kind)
				if dependency.Kind == taskDependencyFinishToStart {
					entry.issue(issue.Code, "前置任务完成后才能按此方案升级任务流程")
				} else {
					entry.issue(issue.Code, issue.Message)
				}
				changed = true
				break
			}
		}
	}
	return changed, nil
}

func (scope recordWorkflowMigrationScope) planEntry(ctx context.Context, input RecordWorkflowMigrationRecordInput) (recordWorkflowMigrationEntry, error) {
	entry := recordWorkflowMigrationEntry{item: RecordWorkflowMigrationItem{
		RecordID: input.RecordID, Action: "blocked",
		AvailableWorkflows: []RecordWorkflowMigrationOption{}, AvailableStatuses: []WorkflowStatus{},
		AvailableRoles: []RecordWorkflowMigrationOption{}, SourceNodes: []RecordWorkflowMigrationOption{}, TargetNodes: []RecordWorkflowMigrationOption{},
		NodeChanges: []RecordWorkflowMigrationNodeChange{}, RoleChanges: []RecordWorkflowMigrationRoleChange{}, Issues: []ConfigurationIssue{},
	}}
	actor, tx, projectID := scope.access.actor, scope.access.tx, scope.access.projectID
	if err := scope.access.requireRecordVisibility(ctx, input.RecordID, true); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Code == "record_not_found" {
			entry.issue("record_not_found", "工作项不存在、已归档或无法访问")
			return entry, nil
		}
		return entry, err
	}
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, input.RecordID)
	if err != nil {
		return entry, err
	}
	revision, err := scope.access.workItemRevision(ctx, before.ID, authzsql.Active)
	if err != nil {
		return entry, err
	}
	entry.before, entry.after = before, before
	entry.item.Title, entry.item.RecordRevision = before.Title, revision
	entry.item.SourceWorkflowID = before.WorkflowID
	entry.item.SourceStatusID = before.Status
	if input.ExpectedRevision != revision {
		entry.issue("stale_revision", "工作项已更新，请刷新列表后重新预览")
		return entry, nil
	}
	kind, exists := scope.kinds[before.TypeID]
	if !exists {
		entry.issue("workflow_migration_type_missing", "当前项目定义缺少此工作项的类型")
		return entry, nil
	}
	for _, id := range kind.WorkflowIDs {
		entry.item.AvailableWorkflows = append(entry.item.AvailableWorkflows, RecordWorkflowMigrationOption{ID: id, Name: scope.flows[id].Name})
	}
	workflowID := input.TargetWorkflowID
	if workflowID == "" {
		workflowID = kind.DefaultWorkflowID
		if slices.Contains(kind.WorkflowIDs, before.WorkflowID) {
			workflowID = before.WorkflowID
		}
	}
	target, err := buildRecordFlow(scope.definition, kind, workflowID, defaultWorkflow())
	if err != nil {
		err = entry.validationIssue(err)
		return entry, err
	}
	entry.flow = target
	entry.item.TargetWorkflowID = workflowID
	entry.item.AvailableStatuses = target.Statuses
	if !workTimeTrackingAllowsNode(kind.WorkTimeTracking) && target.NodeFlow != nil &&
		slices.ContainsFunc(target.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.RequireActualWorkTime }) {
		entry.issue("work_time_tracking_required_by_pinned_flow", "当前工作项类型未开放节点工时登记，不能迁入要求实际工时的流程")
		return entry, nil
	}
	sourceRevision, source, err := recordWorkflowMigrationOrigin(ctx, tx, actor.TenantID, projectID, before.ID)
	if err != nil {
		return entry, err
	}
	entry.after.inactiveRoleIDs, err = workflowMigrationInactiveRoles(ctx, scope.access, before, source, kind)
	if err != nil {
		return entry, err
	}
	availableRoles := activeRecordRoles(target.Roles, entry.after.inactiveRoleIDs)
	for _, role := range availableRoles {
		entry.item.AvailableRoles = append(entry.item.AvailableRoles, RecordWorkflowMigrationOption{ID: role.ID, Name: role.Name})
	}
	entry.sourceRevision, entry.item.SourceConfigRevision = sourceRevision, sourceRevision
	entry.item.SourceNodes = workflowMigrationNodeOptions(source)
	entry.item.TargetNodes = workflowMigrationNodeOptions(&target)
	// A work item already runs on the current flow when its pinned flow equals the one it would get.
	if before.WorkflowID == workflowID && sameDefinition(*source, target) {
		if len(input.NodeMappings)+len(input.RoleMappings)+len(input.CompleteNodeIDs) > 0 ||
			(input.TargetStatusID != "" && input.TargetStatusID != before.Status) {
			entry.issue("workflow_migration_already_current", "工作项已采用此流程版本，请选择其他流程或清除迁移映射")
			return entry, nil
		}
		entry.item.TargetStatusID, entry.item.Action = before.Status, "unchanged"
		return entry, nil
	}
	pinnedReview, err := hasCurrentReviewElementConclusionBinding(ctx, tx, actor.TenantID, projectID, before.ID)
	if err != nil {
		return entry, err
	}
	if pinnedReview {
		entry.issue("workflow_migration_pinned_review_element", "此评审要素的结论仍被来源工作项的当前配置引用，无法升级流程")
		return entry, nil
	}
	linked, err := recordHasPlanNodeDependencies(ctx, tx, actor.TenantID, projectID, before.ID)
	if err != nil {
		return entry, err
	}
	if linked {
		entry.issue("workflow_migration_has_plan_activity_dependencies", "升级前请先解除引用此流程节点的计划活动依赖")
		return entry, nil
	}
	input, finish, err := scope.applyWorkflowMigrationGroupChoices(ctx, &entry, source, input)
	if err != nil || len(entry.item.Issues) > 0 {
		return entry, err
	}
	entry.after.RoleAssignments, entry.item.RoleChanges, err = planRecordWorkflowMigrationRoles(before, availableRoles, input.RoleMappings)
	if err != nil {
		err = entry.validationIssue(err)
		return entry, err
	}
	if changed := changedRecordRoles(before.RoleAssignments, entry.after.RoleAssignments); len(changed) > 0 {
		if _, err := checkRecordRoleAssignments(ctx, tx, actor.TenantID, projectID, availableRoles, entry.after.RoleAssignments, nil, false); err != nil {
			err = entry.validationIssue(err)
			return entry, err
		}
	}
	if err := scope.planEntryState(ctx, &entry, source, input); err != nil {
		return entry, err
	}
	if len(entry.item.Issues) == 0 {
		if finish && workflowStatusCategory(target.Statuses, entry.after.Status) != "done" {
			entry.issue("workflow_migration_group_completion_blocked", "升级后仍有节点须处理，无法直接完成此工作项")
			return entry, nil
		}
		target.apply(&entry.after, workflowID)
		entry.after.Revision++
		if source, required := scope.migrationDeliverableSource(entry); required {
			remaining := maxGeneratedPlanDeliverables
			if err := validatePlanDeliverableGeneration(ctx, scope.access, source, &remaining, false); err != nil {
				return entry, entry.validationIssue(err)
			}
		}
		entry.item.Action = "migrate"
	}
	return entry, nil
}

func (scope recordWorkflowMigrationScope) planEntryState(ctx context.Context, entry *recordWorkflowMigrationEntry, source *recordFlowSnapshot, input RecordWorkflowMigrationRecordInput) error {
	target := entry.flow
	if target.NodeFlow == nil {
		status, valid := workflowMigrationStatus(entry.before, target, input.TargetStatusID)
		if !valid {
			entry.issue("workflow_migration_status_required", "请选择目标流程中与此工作项对应的状态")
			return nil
		}
		entry.after.Status, entry.item.TargetStatusID = status, status
	} else if input.TargetStatusID != "" {
		entry.issue("workflow_migration_status_from_nodes", "节点流程的状态由升级后的节点决定")
		return nil
	}
	var nodes []ProjectWorkflowNode
	if source != nil && source.NodeFlow != nil {
		nodes = append(nodes, source.NodeFlow.Nodes...)
	}
	if target.NodeFlow != nil {
		nodes = append(nodes, target.NodeFlow.Nodes...)
	}
	if len(nodes) == 0 {
		if len(input.NodeMappings)+len(input.CompleteNodeIDs) != 0 {
			entry.issue("workflow_migration_nodes_unavailable", "状态流程无需配置节点映射")
		}
		return nil
	}
	state, err := loadRecordNodeState(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before.ID, nodes)
	if err != nil {
		return err
	}
	entry.state, entry.item.NodeChanges, err = planRecordWorkflowMigrationNodes(source, state, target, entry.before.Values,
		input.NodeMappings, input.CompleteNodeIDs, nodeActionTime())
	if err != nil {
		return entry.validationIssue(err)
	}
	if err := scope.planReviewIssueGateMoves(ctx, entry, state, input.NodeMappings); err != nil {
		return entry.validationIssue(err)
	}
	if target.NodeFlow != nil {
		entry.after.Status = entry.state.status(target, entry.state.currentAttempts())
		entry.item.TargetStatusID = entry.after.Status
	}
	return nil
}

func workflowMigrationNodeOptions(flow *recordFlowSnapshot) []RecordWorkflowMigrationOption {
	options := []RecordWorkflowMigrationOption{}
	if flow != nil && flow.NodeFlow != nil {
		for _, node := range flow.NodeFlow.Nodes {
			options = append(options, RecordWorkflowMigrationOption{ID: node.ID, Name: node.Name, Automatic: node.Completion == automaticNodeCompletion})
		}
	}
	return options
}

func workflowMigrationStatus(before Record, target recordFlowSnapshot, requested string) (string, bool) {
	oldCategory := ""
	if before.Workflow != nil {
		for _, status := range before.Workflow.Statuses {
			if status.ID == before.Status {
				oldCategory = status.Category
			}
		}
	}
	for _, status := range target.Statuses {
		if requested != "" && status.ID == requested {
			return status.ID, true
		}
		if requested == "" && status.ID == before.Status && status.Category == oldCategory {
			return status.ID, true
		}
	}
	return "", false
}

func (entry *recordWorkflowMigrationEntry) issue(code, message string) {
	entry.item.Issues = append(entry.item.Issues, ConfigurationIssue{Code: code, Message: message})
}

func (entry *recordWorkflowMigrationEntry) validationIssue(err error) error {
	var domain *Error
	if errors.As(err, &domain) {
		entry.issue(domain.Code, domain.Message)
		return nil
	}
	return err
}

func (entry recordWorkflowMigrationEntry) canMigrate() bool {
	return entry.item.Action == "migrate" && len(entry.item.Issues) == 0
}

func (scope recordWorkflowMigrationScope) apply(ctx context.Context, entries []recordWorkflowMigrationEntry) (RecordWorkflowMigrationResult, error) {
	batchID, err := newSystemID()
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	var completedTasks []string
	var migratedIDs []string
	for _, entry := range entries {
		if entry.canMigrate() {
			if err := scope.persistEntry(ctx, entry, batchID); err != nil {
				return RecordWorkflowMigrationResult{}, err
			}
			migratedIDs = append(migratedIDs, entry.after.ID)
			if enteredRecordDone(entry.before, entry.after) {
				completedTasks = append(completedTasks, entry.after.ID)
			}
		}
	}
	for _, entry := range entries {
		if entry.canMigrate() && enteredRecordDone(entry.before, entry.after) {
			if err := requireTaskPlanDeliverablesCompleted(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before); err != nil {
				return RecordWorkflowMigrationResult{}, err
			}
		}
	}
	owners, err := wakePlanNodeStarts(ctx, scope.access.tx, scope.access.actor, scope.access.projectID, completedTasks)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	changed, err := reconcileDeliverableAutomaticNodes(ctx, scope.access.tx, scope.access.actor, scope.access.projectID, migratedIDs...)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	result := RecordWorkflowMigrationResult{
		Items: make([]Record, 0, len(entries)), Outcomes: make([]RecordWorkflowMigrationOutcome, 0, len(entries)),
	}
	for _, entry := range entries {
		outcome := RecordWorkflowMigrationOutcome{RecordID: entry.item.RecordID, Issues: sliceOrEmpty(entry.item.Issues)}
		switch {
		case entry.canMigrate():
			outcome.Status = "migrated"
		case entry.item.Action == "unchanged" && len(entry.item.Issues) == 0:
			outcome.Status = "unchanged"
		default:
			outcome.Status = "skipped"
		}
		result.Outcomes = append(result.Outcomes, outcome)
		if outcome.Status == "skipped" {
			continue
		}
		if !scope.access.admin {
			if err := scope.access.checkRecordVisibility(ctx, entry.after.ID, authzsql.Active); err != nil {
				var domain *Error
				if errors.As(err, &domain) && domain.Code == "record_not_found" {
					continue
				}
				return RecordWorkflowMigrationResult{}, err
			}
		}
		if len(changed) != 0 || slices.Contains(owners, entry.after.ID) {
			entry.after, err = findRecord(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.after.ID)
			if err != nil {
				return RecordWorkflowMigrationResult{}, err
			}
		}
		result.Items = append(result.Items, entry.after)
	}
	if err := scope.access.projectRecords(ctx, result.Items); err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	revisions, err := scope.access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	for i := range result.Items {
		result.Items[i].WorkItemRevision = revisions[result.Items[i].ID]
		if result.Items[i].WorkItemRevision == "" {
			return RecordWorkflowMigrationResult{}, invisibleRecord()
		}
	}
	return result, nil
}

func (scope recordWorkflowMigrationScope) persistEntry(ctx context.Context, entry recordWorkflowMigrationEntry, batchID string) error {
	actor, tx, projectID := scope.access.actor, scope.access.tx, scope.access.projectID
	migrationID, err := newSystemID()
	if err != nil {
		return err
	}
	data := map[string]any{
		"batchId": batchID, "migrationId": migrationID, "previousStatus": entry.before.Status, "status": entry.after.Status,
		"previousWorkflowId": entry.before.WorkflowID, "workflowId": entry.after.WorkflowID,
		"previousProjectRevision": entry.sourceRevision, "projectRevision": scope.config,
		"nodeChanges": entry.item.NodeChanges, "roleChanges": entry.item.RoleChanges,
	}
	details, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if changed := changedRecordRoles(entry.before.RoleAssignments, entry.after.RoleAssignments); len(changed) > 0 {
		if err := replaceRecordRoles(ctx, tx, actor.TenantID, projectID, entry.before.ID, entry.after.RoleAssignments); err != nil {
			return err
		}
	}
	if err := persistRecordWorkflowMigration(ctx, tx, actor, projectID, migrationID, entry.before, entry.after,
		entry.sourceRevision, scope.config, entry.flow, entry.state, details); err != nil {
		return err
	}
	if err := scope.moveReviewIssueGates(ctx, entry); err != nil {
		return err
	}
	if err := appendEvent(ctx, tx, actor, projectID, "work_item.workflow_migrated", recordResource(entry.after), data); err != nil {
		return err
	}
	source, required := scope.migrationDeliverableSource(entry)
	if !required {
		return nil
	}
	return generateRecordPlanDeliverablesAtEpoch(ctx, scope.access, source, entry.after.Revision)
}

func (scope recordWorkflowMigrationScope) migrationDeliverableSource(entry recordWorkflowMigrationEntry) (recordCreation, bool) {
	if entry.flow.NodeFlow == nil || !slices.ContainsFunc(entry.flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
		return hasRequiredMigrationNodeDeliverables(node) || node.Conclusion.hasElementRules()
	}) {
		return recordCreation{}, false
	}
	return recordCreation{Record: entry.after, configRevision: scope.config, flow: &entry.flow}, true
}
