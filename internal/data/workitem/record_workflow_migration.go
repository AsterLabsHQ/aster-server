package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	configmodeltx "github.com/AsterLabsHQ/aster-server/internal/data/tx/configmodel"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	maxRecordWorkflowMigrationBatch = 50
	workflowMigrationDigestLength   = sha256.Size * 2
	maxGeneratedPlanDeliverables    = 200
	taskDependencyFinishToStart     = "finish_to_start"
	taskDependencyFinishToFinish    = "finish_to_finish"
)

type (
	RecordWorkflowMigrationNodeMapping  = workitemmodel.RecordWorkflowMigrationNodeMapping
	RecordWorkflowMigrationRoleMapping  = workitemmodel.RecordWorkflowMigrationRoleMapping
	RecordWorkflowMigrationRecordInput  = workitemmodel.RecordWorkflowMigrationRecordInput
	RecordWorkflowMigrationGroupMapping = workitemmodel.RecordWorkflowMigrationGroupMapping
	RecordWorkflowMigrationOption       = workitemmodel.RecordWorkflowMigrationOption
	RecordWorkflowMigrationNodeChange   = workitemmodel.RecordWorkflowMigrationNodeChange
	RecordWorkflowMigrationRoleChange   = workitemmodel.RecordWorkflowMigrationRoleChange
	RecordWorkflowMigrationItem         = workitemmodel.RecordWorkflowMigrationItem
	RecordWorkflowMigrationGroup        = workitemmodel.RecordWorkflowMigrationGroup
)

type recordWorkflowMigrationScope struct {
	service    *Service
	access     recordAccess
	definition configmodel.ProjectDefinition
	config     int64
	kinds      map[string]configmodel.ProjectWorkItemType
	flows      map[string]configmodel.ProjectWorkflow
	groups     *recordWorkflowMigrationGroups
}

type recordWorkflowMigrationEntry struct {
	item                 RecordWorkflowMigrationItem
	before, after        workitembiz.Record
	sourceRevision       int64
	flow                 recordFlowSnapshot
	state                recordNodeState
	reviewIssueGateMoves []reviewmodel.ReviewIssueGateMove
}

// PreviewRecordWorkflowMigration dry-runs moving records onto another workflow.
func (s *Service) PreviewRecordWorkflowMigration(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordWorkflowMigrationInput) (workitembiz.RecordWorkflowMigrationPreview, error) {
	if actor.IsApplication() {
		return workitembiz.RecordWorkflowMigrationPreview{}, applicationOperationForbidden()
	}
	var preview workitembiz.RecordWorkflowMigrationPreview
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := s.prepareRecordWorkflowMigration(ctx, tx, actor, projectID, input, false)
		if err != nil {
			return err
		}
		preview, _, err = scope.plan(ctx, input)
		return err
	})
	if err != nil {
		return workitembiz.RecordWorkflowMigrationPreview{}, err
	}
	return preview, nil
}

// ApplyRecordWorkflowMigration applies a previewed workflow migration.
func (s *Service) ApplyRecordWorkflowMigration(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordWorkflowMigrationInput, previewHash string) (workitembiz.RecordWorkflowMigrationResult, error) {
	if actor.IsApplication() {
		return workitembiz.RecordWorkflowMigrationResult{}, applicationOperationForbidden()
	}
	if err := validateRecordWorkflowMigrationInput(input, true); err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	itemHashes, err := parseWorkflowMigrationPreviewHash(previewHash, len(input.Records))
	if err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	var result workitembiz.RecordWorkflowMigrationResult
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := s.prepareRecordWorkflowMigration(ctx, tx, actor, projectID, input, true)
		if err != nil {
			return err
		}
		if err := scope.verifyWorkflowMigrationPreviewHash(input, previewHash, itemHashes); err != nil {
			return err
		}
		_, entries, err := scope.planWithGroups(ctx, input, true)
		if err != nil {
			return err
		}
		if err := scope.skipChangedWorkflowMigrationEntries(ctx, input, entries, itemHashes); err != nil {
			return err
		}
		result, err = scope.apply(ctx, entries)
		return err
	})
	if err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	return result, nil
}

func (s *Service) prepareRecordWorkflowMigration(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, input workitembiz.RecordWorkflowMigrationInput, write bool) (recordWorkflowMigrationScope, error) {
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
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	// A space administrator can perform this operation but does not acquire
	// the project administrator's bypass of work item policies.
	access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", write
	return recordWorkflowMigrationScope{
		service: s, access: access, definition: definition, config: revision,
		kinds: indexBy(definition.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID }),
		flows: indexBy(definition.Workflows, func(flow configmodel.ProjectWorkflow) string { return flow.ID }),
	}, nil
}

func validateRecordWorkflowMigrationInput(input workitembiz.RecordWorkflowMigrationInput, requireRevisions bool) error {
	if input.ExpectedConfigRevision < 1 {
		return invalid("invalid_revision", "请提供当前项目配置修订号")
	}
	if len(input.Records) == 0 || len(input.Records) > maxRecordWorkflowMigrationBatch {
		return invalid("invalid_workflow_migration_records", "一次请选择 1 至 50 条工作项")
	}
	seen := make(map[string]bool, len(input.Records))
	for _, item := range input.Records {
		if !workitembiz.ValidWorkItemID(item.RecordID) || seen[item.RecordID] ||
			((requireRevisions || item.ExpectedRevision != "") && !item.ExpectedRevision.Valid()) ||
			(item.TargetWorkflowID != "" && !workitembiz.ConfigIdentifier.MatchString(item.TargetWorkflowID)) ||
			(item.TargetStatusID != "" && !workitembiz.ConfigIdentifier.MatchString(item.TargetStatusID)) ||
			len(item.NodeMappings) > 50 || len(item.CompleteNodeIDs) > 50 || len(item.RoleMappings) > 80 {
			return invalid("invalid_workflow_migration_record", "工作项标识、版本或升级选择无效")
		}
		seen[item.RecordID] = true
	}
	return validateWorkflowMigrationGroupMappings(input.GroupMappings)
}

func (scope recordWorkflowMigrationScope) plan(ctx context.Context, input workitembiz.RecordWorkflowMigrationInput) (workitembiz.RecordWorkflowMigrationPreview, []recordWorkflowMigrationEntry, error) {
	return scope.planWithGroups(ctx, input, false)
}

func (scope recordWorkflowMigrationScope) planWithGroups(ctx context.Context, input workitembiz.RecordWorkflowMigrationInput, allowMissingGroups bool) (workitembiz.RecordWorkflowMigrationPreview, []recordWorkflowMigrationEntry, error) {
	preview := workitembiz.RecordWorkflowMigrationPreview{
		ProjectConfigRevision: scope.config,
		Items:                 make([]RecordWorkflowMigrationItem, 0, len(input.Records)),
	}
	scope.groups = newRecordWorkflowMigrationGroups(input.GroupMappings)
	entries := make([]recordWorkflowMigrationEntry, 0, len(input.Records))
	for _, item := range input.Records {
		entry, err := scope.planEntry(ctx, item)
		if err != nil {
			return workitembiz.RecordWorkflowMigrationPreview{}, nil, err
		}
		entries = append(entries, entry)
	}
	preview.Groups = scope.groups.list()
	if !allowMissingGroups && !scope.groups.allMappingsUsed() {
		return workitembiz.RecordWorkflowMigrationPreview{}, nil, invalid("invalid_workflow_migration_group_mapping", "请选择当前预览中的升级分组")
	}
	scope.groups.requireSharedChoices(preview.Groups, entries)
	if err := scope.checkBatchPredecessors(ctx, input, entries); err != nil {
		return workitembiz.RecordWorkflowMigrationPreview{}, nil, err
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
		return workitembiz.RecordWorkflowMigrationPreview{}, nil, err
	}
	preview.PreviewHash, err = scope.workflowMigrationPreviewHash(input, itemHashes)
	return preview, entries, err
}

func checkTaskDependencyKind(kind string, checkStart, checkFinish bool) bool {
	return (kind == taskDependencyFinishToStart && checkStart) || (kind == taskDependencyFinishToFinish && checkFinish)
}

func incompleteTaskDependency(kind string) *errs.Error {
	if kind == taskDependencyFinishToFinish {
		return &errs.Error{Status: 409, Code: "task_predecessors_incomplete_for_finish", Message: "前置任务完成后才能完成此任务"}
	}
	return &errs.Error{Status: 409, Code: "task_predecessors_incomplete", Message: "前置任务完成后才能开始此任务"}
}

func (scope recordWorkflowMigrationScope) checkBatchPredecessors(ctx context.Context, input workitembiz.RecordWorkflowMigrationInput, entries []recordWorkflowMigrationEntry) error {
	for {
		changed, err := scope.checkBatchPredecessorPass(ctx, input, entries)
		if err != nil || !changed {
			return err
		}
	}
}

func (scope recordWorkflowMigrationScope) checkBatchPredecessorPass(ctx context.Context, input workitembiz.RecordWorkflowMigrationInput, entries []recordWorkflowMigrationEntry) (bool, error) {
	plannedCategories := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.canMigrate() {
			plannedCategories[entry.after.ID] = statusCategory(entry.after.Workflow, entry.after.Status)
		}
	}
	hooks := scope.service.planningHooks.PlanDeliverableAndSchedule
	changed := false
	for i := range entries {
		entry := &entries[i]
		if !entry.canMigrate() {
			continue
		}
		prior := statusCategory(entry.before.Workflow, entry.before.Status)
		next := statusCategory(entry.after.Workflow, entry.after.Status)
		checkFinish := prior != "done" && next == "done"
		if checkFinish && hooks.RequireTaskPlanDeliverablesCompletedStatuses != nil {
			if err := hooks.RequireTaskPlanDeliverablesCompletedStatuses(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID, entry.before, plannedCategories); err != nil {
				if err := entry.validationIssue(err); err != nil {
					return false, err
				}
				changed = true
				continue
			}
		}
		checkStart := len(input.Records[i].CompleteNodeIDs) != 0 || (prior == "todo" && next != "todo") || checkFinish
		if hooks.CheckPlanActivityPredecessors != nil {
			if _, err := hooks.CheckPlanActivityPredecessors(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID,
				entry.before.ID, "", prior == "todo" && checkStart, checkFinish, false); err != nil {
				if err := entry.validationIssue(err); err != nil {
					return false, err
				}
				changed = true
				continue
			}
		}
		if len(entry.before.PredecessorIDs) == 0 || (!checkStart && !checkFinish) || hooks.LoadTaskDependencies == nil {
			continue
		}
		dependencies, err := hooks.LoadTaskDependencies(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID, entry.before.ID)
		if err != nil {
			return false, err
		}
		for _, dependency := range dependencies {
			if !checkTaskDependencyKind(dependency.Kind, checkStart, checkFinish) {
				continue
			}
			category, planned := plannedCategories[dependency.PredecessorID]
			if !planned {
				predecessor, err := findFullRecordIncludingArchived(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID, dependency.PredecessorID)
				if err != nil {
					if err := entry.validationIssue(err); err != nil {
						return false, err
					}
					changed = true
					break
				}
				if predecessor.Termination != nil {
					category = "done"
				} else {
					category = statusCategory(predecessor.Workflow, predecessor.Status)
				}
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

func workTimeTrackingAllowsNode(mode string) bool {
	if mode == "" {
		mode = "all"
	}
	return mode == "node" || mode == "all"
}

func (scope recordWorkflowMigrationScope) planEntry(ctx context.Context, input RecordWorkflowMigrationRecordInput) (recordWorkflowMigrationEntry, error) {
	entry := recordWorkflowMigrationEntry{item: RecordWorkflowMigrationItem{
		RecordID: input.RecordID, Action: "blocked",
		AvailableWorkflows: []RecordWorkflowMigrationOption{}, AvailableStatuses: []configmodel.WorkflowStatus{},
		AvailableRoles: []RecordWorkflowMigrationOption{}, SourceNodes: []RecordWorkflowMigrationOption{}, TargetNodes: []RecordWorkflowMigrationOption{},
		NodeChanges: []RecordWorkflowMigrationNodeChange{}, RoleChanges: []RecordWorkflowMigrationRoleChange{}, Issues: []configmodel.ConfigurationIssue{},
	}}
	actor, tx, projectID := scope.access.actor, scope.access.tx, scope.access.projectID
	if err := scope.access.requireRecordVisibility(ctx, input.RecordID, true); err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) && domain.Code == "record_not_found" {
			entry.issue("record_not_found", "工作项不存在、已归档或无法访问")
			return entry, nil
		}
		return entry, err
	}
	before, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, input.RecordID)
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
	if before.Termination != nil {
		entry.issue("record_terminated", "该工作项已终止，请先恢复后再操作")
		return entry, nil
	}
	if before.Freeze != nil {
		entry.issue("record_frozen", "该工作项已冻结，请先解冻后再操作")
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
	target, err := workitemmodel.BuildRecordFlow(scope.definition, kind, workflowID, defaultWorkflow())
	if err != nil {
		err = entry.validationIssue(err)
		return entry, err
	}
	entry.flow = target
	entry.item.TargetWorkflowID = workflowID
	entry.item.AvailableStatuses = target.Statuses
	if !workTimeTrackingAllowsNode(kind.WorkTimeTracking) && target.NodeFlow != nil &&
		slices.ContainsFunc(target.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.RequireActualWorkTime }) {
		entry.issue("work_time_tracking_required_by_pinned_flow", "当前工作项类型未开放节点工时登记，不能迁入要求实际工时的流程")
		return entry, nil
	}
	sourceRevision, source, err := recordWorkflowMigrationOrigin(ctx, tx, actor.TenantID(), projectID, before.ID)
	if err != nil {
		return entry, err
	}
	inactiveRoles, err := workflowMigrationInactiveRoles(ctx, scope.access, before, source, kind)
	if err != nil {
		return entry, err
	}
	entry.after.SetInactiveRoleIDs(inactiveRoles)
	availableRoles := workitemmodel.ActiveRecordRoles(target.Roles, entry.after.InactiveRoleIDs())
	for _, role := range availableRoles {
		entry.item.AvailableRoles = append(entry.item.AvailableRoles, RecordWorkflowMigrationOption{ID: role.ID, Name: role.Name})
	}
	entry.sourceRevision, entry.item.SourceConfigRevision = sourceRevision, sourceRevision
	entry.item.SourceNodes = workflowMigrationNodeOptions(source)
	entry.item.TargetNodes = workflowMigrationNodeOptions(&target)
	// A work item already runs on the current flow when its pinned flow equals the one it would get.
	if before.WorkflowID == workflowID && workitemmodel.SameDefinition(*source, target) {
		if len(input.NodeMappings)+len(input.RoleMappings)+len(input.CompleteNodeIDs) > 0 ||
			(input.TargetStatusID != "" && input.TargetStatusID != before.Status) {
			entry.issue("workflow_migration_already_current", "工作项已采用此流程版本，请选择其他流程或清除迁移映射")
			return entry, nil
		}
		entry.item.TargetStatusID, entry.item.Action = before.Status, "unchanged"
		return entry, nil
	}
	pinnedReview, err := hasCurrentReviewElementConclusionBinding(ctx, tx, actor.TenantID(), projectID, before.ID)
	if err != nil {
		return entry, err
	}
	if pinnedReview {
		entry.issue("workflow_migration_pinned_review_element", "此评审要素的结论仍被来源工作项的当前配置引用，无法升级流程")
		return entry, nil
	}
	if check := scope.service.planningHooks.PlanDeliverableAndSchedule.RecordHasPlanNodeDependencies; check != nil {
		linked, err := check(ctx, tx, actor.TenantID(), projectID, before.ID)
		if err != nil {
			return entry, err
		}
		if linked {
			entry.issue("workflow_migration_has_plan_activity_dependencies", "升级前请先解除引用此流程节点的计划活动依赖")
			return entry, nil
		}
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
		if _, err := checkRecordRoleAssignments(ctx, tx, actor.TenantID(), projectID, availableRoles, entry.after.RoleAssignments, nil, false); err != nil {
			err = entry.validationIssue(err)
			return entry, err
		}
	}
	if err := scope.planEntryState(ctx, &entry, source, input); err != nil {
		return entry, err
	}
	if len(entry.item.Issues) == 0 {
		if finish && workitemmodel.WorkflowStatusCategory(target.Statuses, entry.after.Status) != "done" {
			entry.issue("workflow_migration_group_completion_blocked", "升级后仍有节点须处理，无法直接完成此工作项")
			return entry, nil
		}
		target.Apply(&entry.after, workflowID)
		entry.after.Revision++
		if source, required := scope.migrationDeliverableSource(entry); required {
			if validate := scope.service.planningHooks.PlanDeliverableAndSchedule.ValidatePlanDeliverableGeneration; validate != nil {
				remaining := maxGeneratedPlanDeliverables
				if err := validate(ctx, tx, actor, projectID, scope.access.admin, scope.access.writing, source, &remaining, false); err != nil {
					return entry, entry.validationIssue(err)
				}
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
	var nodes []configmodel.ProjectWorkflowNode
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
	state, err := loadRecordNodeState(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID, entry.before.ID, nodes)
	if err != nil {
		return err
	}
	entry.state, entry.item.NodeChanges, err = planRecordWorkflowMigrationNodes(source, state, target, entry.before.Values,
		input.NodeMappings, input.CompleteNodeIDs, nodeActionTime())
	if err != nil {
		return entry.validationIssue(err)
	}
	for _, nodeID := range input.CompleteNodeIDs {
		if _, err := checkCrossSpaceFlowPrerequisitesForFlow(ctx, scope.access, entry.before.ID, entry.after.WorkflowID, crossspacemodel.CrossSpaceFlowTarget{NodeID: nodeID}, false); err != nil {
			return entry.validationIssue(err)
		}
	}
	if err := scope.planReviewIssueGateMoves(ctx, entry, state, input.NodeMappings); err != nil {
		return entry.validationIssue(err)
	}
	if target.NodeFlow != nil {
		entry.after.Status = entry.state.Status(target, entry.state.CurrentAttempts())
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

func workflowMigrationStatus(before workitembiz.Record, target recordFlowSnapshot, requested string) (string, bool) {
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
	entry.item.Issues = append(entry.item.Issues, configmodel.ConfigurationIssue{Code: code, Message: message})
}

func (entry *recordWorkflowMigrationEntry) validationIssue(err error) error {
	var domain *errs.Error
	if errors.As(err, &domain) {
		entry.issue(domain.Code, domain.Message)
		return nil
	}
	return err
}

func (entry recordWorkflowMigrationEntry) canMigrate() bool {
	return entry.item.Action == "migrate" && len(entry.item.Issues) == 0
}

func (scope recordWorkflowMigrationScope) apply(ctx context.Context, entries []recordWorkflowMigrationEntry) (workitembiz.RecordWorkflowMigrationResult, error) {
	batchID, err := newSystemID()
	if err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	var completedTasks []string
	var migratedIDs []string
	for _, entry := range entries {
		if entry.canMigrate() {
			if err := scope.persistEntry(ctx, entry, batchID); err != nil {
				return workitembiz.RecordWorkflowMigrationResult{}, err
			}
			migratedIDs = append(migratedIDs, entry.after.ID)
			if enteredRecordDone(entry.before, entry.after) {
				completedTasks = append(completedTasks, entry.after.ID)
			}
		}
	}
	hooks := scope.service.planningHooks.PlanDeliverableAndSchedule
	for _, entry := range entries {
		if entry.canMigrate() && enteredRecordDone(entry.before, entry.after) && hooks.RequirePlanDeliverablesCompleted != nil {
			if err := hooks.RequirePlanDeliverablesCompleted(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID, entry.before, "", nil); err != nil {
				return workitembiz.RecordWorkflowMigrationResult{}, err
			}
		}
	}
	var owners []string
	if hooks.WakePlanNodeStarts != nil {
		owners, err = hooks.WakePlanNodeStarts(ctx, scope.access.tx, scope.access.actor, scope.access.projectID, completedTasks)
		if err != nil {
			return workitembiz.RecordWorkflowMigrationResult{}, err
		}
	}
	changed, err := scope.service.reconcileDeliverableAutomaticNodes(ctx, scope.access.tx, scope.access.actor, scope.access.projectID, migratedIDs...)
	if err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	result := workitembiz.RecordWorkflowMigrationResult{
		Items:    make([]workitembiz.Record, 0, len(entries)),
		Outcomes: make([]workitembiz.RecordWorkflowMigrationOutcome, 0, len(entries)),
	}
	for _, entry := range entries {
		outcome := workitembiz.RecordWorkflowMigrationOutcome{RecordID: entry.item.RecordID, Issues: sliceOrEmpty(entry.item.Issues)}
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
				var domain *errs.Error
				if errors.As(err, &domain) && domain.Code == "record_not_found" {
					continue
				}
				return workitembiz.RecordWorkflowMigrationResult{}, err
			}
		}
		if len(changed) != 0 || slices.Contains(owners, entry.after.ID) {
			entry.after, err = findFullRecord(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID, entry.after.ID)
			if err != nil {
				return workitembiz.RecordWorkflowMigrationResult{}, err
			}
		}
		result.Items = append(result.Items, entry.after)
	}
	if err := scope.access.projectRecords(ctx, result.Items); err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	revisions, err := scope.access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return workitembiz.RecordWorkflowMigrationResult{}, err
	}
	for i := range result.Items {
		result.Items[i].WorkItemRevision = revisions[result.Items[i].ID]
		if result.Items[i].WorkItemRevision == "" {
			return workitembiz.RecordWorkflowMigrationResult{}, invisibleRecord()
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
	if category := statusCategory(entry.after.Workflow, entry.after.Status); category != "" {
		data["statusCategory"] = category
	} else if category := workitemmodel.WorkflowStatusCategory(entry.flow.Statuses, entry.after.Status); category != "" {
		data["statusCategory"] = category
	}
	details, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if changed := changedRecordRoles(entry.before.RoleAssignments, entry.after.RoleAssignments); len(changed) > 0 {
		if err := (recordAssignmentWriter{}).ReplaceRecordRoleAssignmentsTx(ctx, tx, actor.TenantID(), projectID, entry.before.ID, "", entry.after.RoleAssignments); err != nil {
			return err
		}
	}
	if err := scope.service.persistRecordWorkflowMigration(ctx, tx, actor, projectID, migrationID, entry.before, entry.after,
		entry.sourceRevision, scope.config, entry.flow, entry.state, details); err != nil {
		return err
	}
	if err := scope.moveReviewIssueGates(ctx, entry); err != nil {
		return err
	}
	if err := scope.service.appendProjectEvent(ctx, tx, actor, projectID, "work_item.workflow_migrated", recordResource(entry.after), data); err != nil {
		return err
	}
	revoked, err := revokePendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, entry.after.ID, "", 0, "workflow_migrated")
	if err != nil {
		return err
	}
	if err := writeRevokedConsentNotices(ctx, tx, scope.service.notifications, actor.TenantID(), revoked); err != nil {
		return err
	}
	source, required := scope.migrationDeliverableSource(entry)
	if !required {
		return nil
	}
	if generate := scope.service.planningHooks.PlanDeliverableAndSchedule.GenerateDeliverablesAtEpoch; generate != nil {
		return generate(ctx, tx, actor, projectID, scope.access.admin, scope.access.writing, source, entry.after.Revision)
	}
	return nil
}

func flowHasMigrationDeliverables(flow *configmodel.ProjectNodeFlow) bool {
	return flow != nil && slices.ContainsFunc(flow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return hasRequiredMigrationNodeDeliverables(node) || node.Conclusion.HasElementRules()
	})
}

func (scope recordWorkflowMigrationScope) migrationDeliverableSource(entry recordWorkflowMigrationEntry) (workitemmodel.DeliverableSource, bool) {
	if !flowHasMigrationDeliverables(entry.flow.NodeFlow) {
		return workitemmodel.DeliverableSource{}, false
	}
	return workitemmodel.DeliverableSource{Record: entry.after, ConfigRevision: scope.config, NodeFlow: entry.flow.NodeFlow}, true
}

// A retired source epoch cannot read the child conclusion again. The current
// source binding remains authoritative even while its source is archived.
func hasCurrentReviewElementConclusionBinding(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
	var pinned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_plan_generated_deliverables g
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.source_id)
		WHERE (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,$3)
		AND g.binding_state='attached' AND g.conclusion_node_id<>''
		AND ((g.source_node_id='' AND g.source_config_revision=r.config_revision)
			OR (g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
				=(r.flow_config_revision,r.flow_key,`+workitemtx.RecordWorkflowEpochForRecordSQL+`)))
	)`, tenantID, projectID, recordID).Scan(&pinned)
	return pinned, err
}

// The caller holds the project lock and commits the receipt, outbox, and role changes together.
func (s *Service) persistRecordWorkflowMigration(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, migrationID string, before, after workitembiz.Record,
	sourceRevision, targetRevision int64, targetFlow recordFlowSnapshot, state recordNodeState, details json.RawMessage,
) error {
	if err := s.pinRecordFlow(ctx, tx, actor.TenantID(), projectID, targetRevision, after, targetFlow); err != nil {
		return err
	}
	inactive, err := recordInactiveRoleIDsColumn(after.InactiveRoleIDs())
	if err != nil {
		return err
	}
	row := workitemmodel.RecordWorkflowMigrationRow{
		TenantID:             actor.TenantID(),
		ProjectID:            projectID,
		RecordID:             before.ID,
		MigrationID:          migrationID,
		TypeID:               before.TypeID,
		ExpectedRevision:     before.Revision,
		RecordRevision:       after.Revision,
		SourceConfigRevision: sourceRevision,
		TargetConfigRevision: targetRevision,
		TargetWorkflowID:     after.WorkflowID,
		SourceStatusID:       before.Status,
		TargetStatusID:       after.Status,
		InactiveRoleIDs:      inactive,
		ActorMemberID:        actor.MemberID(),
		Details:              string(details),
	}
	sourceWorkflowID, err := (recordWorkflowMigrationWriter{effects: s.recordWrites}).RepinRecordWorkflowTx(ctx, tx, row)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	} else if err != nil {
		return err
	}
	// Independent assignees must be selected again for a migrated node. Remove
	// the old sets so migrating back to the same pin cannot revive them.
	if err := (recordNodeWriter{}).ClearRecordNodeAssigneesTx(ctx, tx, actor.TenantID(), projectID, before.ID); err != nil {
		return err
	}
	if err := saveRecordNodeState(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, before.ID, state); err != nil {
		return err
	}
	if targetFlow.NodeFlow != nil && s.planningHooks.InsertNodePresetDependencies != nil {
		if err := s.planningHooks.InsertNodePresetDependencies(ctx, tx, actor.TenantID(), projectID, before.ID, *targetFlow.NodeFlow); err != nil {
			return err
		}
	}
	return (recordWorkflowMigrationWriter{}).InsertRecordWorkflowMigrationTx(ctx, tx, row, sourceWorkflowID)
}

func workflowMigrationInactiveRoles(ctx context.Context, access recordAccess, before workitembiz.Record, source *recordFlowSnapshot, target configmodel.ProjectWorkItemType) ([]string, error) {
	var sourceRoles []configmodel.ProjectRoleDefinition
	if source != nil {
		sourceRoles = source.Roles
	}
	previousRoles := indexBy(sourceRoles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	needsRoutingKey := before.BusinessLineID != "" && slices.ContainsFunc(target.RoleIDs, func(id string) bool {
		return previousRoles[id].ID == "" &&
			slices.ContainsFunc(target.RoleAppearancePolicies[id].Groups, func(group configmodel.RoleAppearanceGroup) bool {
				return group.BusinessLineKey != ""
			})
	})
	var key string
	if needsRoutingKey {
		var err error
		key, err = readHistoricalRecordBusinessLineRoutingKey(ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID)
		if err != nil {
			return nil, err
		}
	}
	return inactiveRolesForTargetType(target, source, before, key, before.Values), nil
}

func inactiveRolesForTargetType(target configmodel.ProjectWorkItemType, source *recordFlowSnapshot, before workitembiz.Record,
	routingKey string, values map[string]json.RawMessage,
) []string {
	var sourceRoles []configmodel.ProjectRoleDefinition
	if source != nil {
		sourceRoles = source.Roles
	}
	previousRoles := indexBy(sourceRoles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	beforeInactive := before.InactiveRoleIDs()
	var inactive []string
	for _, id := range target.RoleIDs {
		if previousRoles[id].ID != "" {
			if slices.Contains(beforeInactive, id) {
				inactive = append(inactive, id)
			}
		} else if !workitemmodel.RoleAppearsByDefault(target.RoleAppearancePolicies[id], routingKey, values) {
			inactive = append(inactive, id)
		}
	}
	return inactive
}

// --- Review issue gate moves ---
func (scope recordWorkflowMigrationScope) planReviewIssueGateMoves(ctx context.Context, entry *recordWorkflowMigrationEntry,
	previous recordNodeState, explicit []RecordWorkflowMigrationNodeMapping,
) error {
	if entry.flow.NodeFlow == nil {
		return nil
	}
	explicitBySource := indexBy(explicit, func(mapping RecordWorkflowMigrationNodeMapping) string { return mapping.SourceNodeID })
	targetNodes := indexBy(entry.flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	previousAttempts, nextAttempts := previous.CurrentAttempts(), entry.state.CurrentAttempts()
	sameWorkflow := entry.item.SourceWorkflowID == entry.item.TargetWorkflowID
	for _, change := range entry.item.NodeChanges {
		from, to := change.SourceNodeID, change.TargetNodeID
		if from == "" || to == "" || (!sameWorkflow && explicitBySource[from].TargetNodeID != to) {
			continue
		}
		// A mapped node can still be waiting to open after migration.
		fromAttempt := entry.state.NextAttempt(to)
		if index, active := nextAttempts[to]; active {
			fromAttempt = entry.state.Attempts[index].Attempt
		}
		if node := targetNodes[to]; change.Disposition == migratedNodeCarried &&
			node.Issues != nil && node.Issues.BlockCompletion == reviewIssuesBlockOpen {
			origin := previous.Attempts[previousAttempts[from]]
			if err := scope.service.requireNoOpenReviewIssues(ctx, scope.access, entry.before.ID, from, origin.Attempt); err != nil {
				return err
			}
		}
		entry.reviewIssueGateMoves = append(entry.reviewIssueGateMoves, reviewmodel.ReviewIssueGateMove{
			SourceNodeID: from, TargetNodeID: to, FromAttempt: fromAttempt,
		})
	}
	return nil
}

// The migration receipt has already been inserted. Attach the old obligations
// to the new workflow visit and retain their immutable creation origins.
func (scope recordWorkflowMigrationScope) moveReviewIssueGates(ctx context.Context, entry recordWorkflowMigrationEntry) error {
	if len(entry.reviewIssueGateMoves) == 0 {
		return nil
	}
	move := scope.service.reviewWriterFor(ctx).MoveReviewIssueGates
	if move == nil {
		var hasRows bool
		if err := scope.access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)
		)`, scope.access.actor.TenantID(), scope.access.projectID, entry.before.ID).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			return errMissingReviewWriter
		}
		return nil
	}
	return move(ctx, scope.access.tx, reviewmodel.MoveReviewIssueGatesInput{
		TenantID:         scope.access.actor.TenantID(),
		ProjectID:        scope.access.projectID,
		SourceRecordID:   entry.before.ID,
		NewWorkflowEpoch: entry.after.Revision,
		Moves:            entry.reviewIssueGateMoves,
	})
}

// --- Preview hash ---

// The first digest binds the selection and the ordered item digests to its
// project and actor. Item digests let apply skip a stale item independently.
func parseWorkflowMigrationPreviewHash(previewHash string, items int) (string, error) {
	if len(previewHash) < 2*workflowMigrationDigestLength || len(previewHash) > (maxRecordWorkflowMigrationBatch+1)*workflowMigrationDigestLength ||
		len(previewHash)%workflowMigrationDigestLength != 0 {
		return "", invalid("invalid_workflow_migration_preview", "请提供有效的流程升级预览摘要")
	}
	raw, err := hex.DecodeString(previewHash)
	if err != nil || hex.EncodeToString(raw) != previewHash {
		return "", invalid("invalid_workflow_migration_preview", "请提供有效的流程升级预览摘要")
	}
	if len(previewHash) != (items+1)*workflowMigrationDigestLength {
		return "", conflict("stale_workflow_migration_preview", "升级选择已变化，请重新预览")
	}
	return previewHash[workflowMigrationDigestLength:], nil
}

func workflowMigrationHash(value any) (string, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

func workflowMigrationItemHashes(entries []recordWorkflowMigrationEntry) (string, error) {
	var result strings.Builder
	result.Grow(len(entries) * workflowMigrationDigestLength)
	for _, entry := range entries {
		digest, err := workflowMigrationHash(entry.item)
		if err != nil {
			return "", err
		}
		result.WriteString(digest)
	}
	return result.String(), nil
}

func (scope recordWorkflowMigrationScope) workflowMigrationPreviewHash(input workitembiz.RecordWorkflowMigrationInput, itemHashes string) (string, error) {
	digest, err := workflowMigrationHash(struct {
		Tenant, Member, Project string
		Input                   workitembiz.RecordWorkflowMigrationInput
		Items                   string
	}{scope.access.actor.TenantID(), scope.access.actor.MemberID(), scope.access.projectID, input, itemHashes})
	if err != nil {
		return "", err
	}
	return digest + itemHashes, nil
}

func (scope recordWorkflowMigrationScope) verifyWorkflowMigrationPreviewHash(input workitembiz.RecordWorkflowMigrationInput, previewHash, itemHashes string) error {
	expected, err := scope.workflowMigrationPreviewHash(input, itemHashes)
	if err != nil {
		return err
	}
	if expected != previewHash {
		return conflict("stale_workflow_migration_preview", "升级选择已变化，请重新预览")
	}
	return nil
}

func (scope recordWorkflowMigrationScope) skipChangedWorkflowMigrationEntries(ctx context.Context, input workitembiz.RecordWorkflowMigrationInput,
	entries []recordWorkflowMigrationEntry, expected string,
) error {
	current, err := workflowMigrationItemHashes(entries)
	if err != nil {
		return err
	}
	for i := range entries {
		entry := &entries[i]
		offset := i * workflowMigrationDigestLength
		if current[offset:offset+workflowMigrationDigestLength] == expected[offset:offset+workflowMigrationDigestLength] {
			continue
		}
		if len(entry.item.Issues) == 0 {
			entry.issue("stale_workflow_migration_preview", "此工作项的升级方案已变化，请重新预览")
		}
		entry.item.Action = "blocked"
	}
	// Removing a stale planned completion can make other selected work items
	// ineligible. Recheck the remaining set before doing any writes.
	if err := scope.checkBatchPredecessors(ctx, input, entries); err != nil {
		return err
	}
	for i := range entries {
		if len(entries[i].item.Issues) > 0 {
			entries[i].item.Action = "blocked"
		}
	}
	return nil
}

// --- Role mappings ---
func planRecordWorkflowMigrationRoles(before workitembiz.Record, target []configmodel.ProjectRoleDefinition, mappings []RecordWorkflowMigrationRoleMapping) (map[string][]string, []RecordWorkflowMigrationRoleChange, error) {
	oldRoles := indexBy(before.RoleDefinitions, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	newRoles := indexBy(target, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	bySource := make(map[string]string, len(mappings))
	for _, mapping := range mappings {
		if len(before.RoleAssignments[mapping.SourceRoleID]) == 0 || newRoles[mapping.TargetRoleID].ID == "" || bySource[mapping.SourceRoleID] != "" {
			return nil, []RecordWorkflowMigrationRoleChange{}, invalid("invalid_workflow_migration_role_mapping", "角色映射须连接现有指派与不同来源的有效目标角色")
		}
		bySource[mapping.SourceRoleID] = mapping.TargetRoleID
	}
	result := make(map[string][]string, len(before.RoleAssignments))
	changes := make([]RecordWorkflowMigrationRoleChange, 0, len(before.RoleAssignments))
	for _, sourceID := range slices.Sorted(maps.Keys(before.RoleAssignments)) {
		members := before.RoleAssignments[sourceID]
		if len(members) == 0 {
			continue
		}
		targetID := bySource[sourceID]
		if targetID == "" && newRoles[sourceID].ID != "" {
			targetID = sourceID
		}
		change := RecordWorkflowMigrationRoleChange{
			SourceRoleID: sourceID, SourceName: oldRoles[sourceID].Name, TargetRoleID: targetID,
			TargetName: newRoles[targetID].Name, MemberCount: len(members),
		}
		changes = append(changes, change)
		if targetID != "" {
			result[targetID] = append(result[targetID], members...)
		}
	}
	for id, members := range result {
		slices.Sort(members)
		result[id] = slices.Compact(members)
		if len(result[id]) > 50 || (!newRoles[id].Multiple && len(result[id]) > 1) {
			return nil, changes, invalid("workflow_migration_role_cardinality", "映射后的人员数量超出目标角色限制，请调整角色映射")
		}
	}
	return result, changes, nil
}

// --- Definition WorkflowUpgradeBatchExecutor ---
type workflowUpgradeCandidate struct {
	id, typeID, workflowID, statusID string
	flow                             recordFlowSnapshot
}

type workflowUpgradeFlowKey struct{ typeID, workflowID string }

type workflowUpgradeBatchExecutor struct {
	service *Service
}

// WorkflowUpgradeBatchExecutor returns a configmodel.WorkflowUpgradeBatchExecutor
// backed directly by this workitem Service.
func (s *Service) WorkflowUpgradeBatchExecutor() configmodeltx.WorkflowUpgradeBatchExecutor {
	return workflowUpgradeBatchExecutor{service: s}
}

func (s *Service) workflowUpgradeScope(tx *sql.Tx, actor workitembiz.Actor, projectID string, definition configmodel.ProjectDefinition, revision int64, role string, write bool) recordWorkflowMigrationScope {
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", write
	return recordWorkflowMigrationScope{
		service: s, access: access, definition: definition, config: revision,
		kinds: indexBy(definition.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID }),
		flows: indexBy(definition.Workflows, func(flow configmodel.ProjectWorkflow) string { return flow.ID }),
	}
}

func listWorkflowUpgradeCandidates(ctx context.Context, scope recordWorkflowMigrationScope, targetRevision int64,
	after, typeID string,
) ([]workflowUpgradeCandidate, error) {
	access := scope.access
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id,r.type_id,r.flow_key,r.status,flow.snapshot FROM records r
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.config_revision<$5 AND r.archived_at IS NULL
			AND r.id>COALESCE(NULLIF($6,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)
			AND ($8='' OR r.type_id=$8)
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		ORDER BY r.id LIMIT $7`, access.actor.TenantID(), access.projectID, access.memberID(), access.admin,
		targetRevision, after, maxRecordWorkflowMigrationBatch, typeID)
	return scanRows(rows, err, func(row scanner) (workflowUpgradeCandidate, error) {
		var item workflowUpgradeCandidate
		var snapshot []byte
		if err := row.Scan(&item.id, &item.typeID, &item.workflowID, &item.statusID, &snapshot); err != nil {
			return item, err
		}
		return item, json.Unmarshal(snapshot, &item.flow)
	})
}

func assessWorkflowUpgradeCandidates(ctx context.Context, scope recordWorkflowMigrationScope, candidates []workflowUpgradeCandidate) (
	[]RecordWorkflowMigrationRecordInput, []workitembiz.RecordWorkflowMigrationOutcome, error,
) {
	targets := make(map[workflowUpgradeFlowKey]recordFlowSnapshot)
	selected := make([]RecordWorkflowMigrationRecordInput, 0, len(candidates))
	outcomes := make([]workitembiz.RecordWorkflowMigrationOutcome, 0)
	for _, candidate := range candidates {
		key := workflowUpgradeFlowKey{candidate.typeID, candidate.workflowID}
		kind, exists := scope.kinds[key.typeID]
		sameWorkflow := exists && (slices.Contains(kind.WorkflowIDs, key.workflowID) || key.workflowID == "" && kind.DefaultWorkflowID == "")
		var target recordFlowSnapshot
		if sameWorkflow {
			var cached bool
			if target, cached = targets[key]; !cached {
				var err error
				target, err = workitemmodel.BuildRecordFlow(scope.definition, kind, key.workflowID, defaultWorkflow())
				if err != nil {
					return nil, nil, err
				}
				targets[key] = target
			}
			if workitemmodel.SameDefinition(candidate.flow, target) {
				continue
			}
		}
		if workitemmodel.WorkflowStatusCategory(candidate.flow.Statuses, candidate.statusID) == "done" {
			outcomes = append(outcomes, workitembiz.RecordWorkflowMigrationOutcome{RecordID: candidate.id, Status: "completed", Issues: []configmodel.ConfigurationIssue{}})
			continue
		}
		if !sameWorkflow {
			outcomes = append(outcomes, workflowUpgradeConfirmation(candidate.id, "workflow_migration_workflow_missing", "请选择目标流程"))
			continue
		}
		if !slices.ContainsFunc(target.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == candidate.statusID }) {
			outcomes = append(outcomes, workflowUpgradeConfirmation(candidate.id, "workflow_migration_status_missing", "请选择被移除状态的去向"))
			continue
		}
		if candidate.flow.NodeFlow != nil {
			current, err := loadRecordNodeState(ctx, scope.access.tx, scope.access.actor.TenantID(), scope.access.projectID,
				candidate.id, candidate.flow.NodeFlow.Nodes)
			if err != nil {
				return nil, nil, err
			}
			if target.NodeFlow == nil || workflowUpgradeRemovedActiveNode(current, target.NodeFlow.Nodes) {
				outcomes = append(outcomes, workflowUpgradeConfirmation(candidate.id, "workflow_migration_active_node_removed", "请选择被移除节点的去向"))
				continue
			}
		}
		selected = append(selected, RecordWorkflowMigrationRecordInput{RecordID: candidate.id, TargetWorkflowID: candidate.workflowID})
	}
	ids := make([]string, 0, len(selected))
	for _, item := range selected {
		ids = append(ids, item.RecordID)
	}
	revisions, err := scope.access.loadWorkItemRevisions(ctx, ids, authzsql.Active)
	if err != nil {
		return nil, nil, err
	}
	eligible := selected[:0]
	for _, item := range selected {
		if revision := revisions[item.RecordID]; revision != "" {
			item.ExpectedRevision = revision
			eligible = append(eligible, item)
		}
	}
	return eligible, outcomes, nil
}

func workflowUpgradeRemovedActiveNode(current recordNodeState, target []configmodel.ProjectWorkflowNode) bool {
	ids := indexBy(target, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	for id, index := range current.CurrentAttempts() {
		if current.Attempts[index].State == nodeActive && ids[id].ID == "" {
			return true
		}
	}
	return false
}

func workflowUpgradeConfirmation(id, code, message string) workitembiz.RecordWorkflowMigrationOutcome {
	return workitembiz.RecordWorkflowMigrationOutcome{
		RecordID: id, Status: "needs_confirmation",
		Issues: []configmodel.ConfigurationIssue{{Code: code, Message: message}},
	}
}

func planAutomaticWorkflowUpgrade(ctx context.Context, runtime recordWorkflowMigrationScope,
	selected []RecordWorkflowMigrationRecordInput,
) ([]recordWorkflowMigrationEntry, error) {
	input := workitembiz.RecordWorkflowMigrationInput{ExpectedConfigRevision: runtime.config, Records: selected}
	_, entries, err := runtime.plan(ctx, input)
	if err != nil {
		return nil, err
	}
	recheckPredecessors := false
	for i := range entries {
		entry := &entries[i]
		if entry.canMigrate() && enteredRecordDone(entry.before, entry.after) {
			entry.issue("workflow_migration_auto_would_finish", "升级将使工作项完成，请先确认")
			recheckPredecessors = true
		}
	}
	if recheckPredecessors {
		if err := runtime.checkBatchPredecessors(ctx, input, entries); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (e workflowUpgradeBatchExecutor) CountWorkflowUpgrades(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	projectID, role string, definition configmodel.ProjectDefinition, revision int64,
) (configmodel.ProjectWorkflowUpgradeCounts, error) {
	workItemActor := workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
	runtime := e.service.workflowUpgradeScope(tx, workItemActor, projectID, definition, revision, role, false)
	var counts configmodel.ProjectWorkflowUpgradeCounts
	for after := ""; ; {
		candidates, err := listWorkflowUpgradeCandidates(ctx, runtime, revision, after, "")
		if err != nil || len(candidates) == 0 {
			return counts, err
		}
		selected, immediate, err := assessWorkflowUpgradeCandidates(ctx, runtime, candidates)
		if err != nil {
			return counts, err
		}
		for _, item := range immediate {
			switch item.Status {
			case "completed":
				counts.Completed++
			case "needs_confirmation":
				counts.NeedsConfirmation++
			}
		}
		if len(selected) > 0 {
			entries, err := planAutomaticWorkflowUpgrade(ctx, runtime, selected)
			if err != nil {
				return counts, err
			}
			for _, entry := range entries {
				if entry.canMigrate() {
					counts.Eligible++
				} else if len(entry.item.Issues) > 0 {
					counts.NeedsConfirmation++
				}
			}
		}
		after = candidates[len(candidates)-1].id
	}
}

func (e workflowUpgradeBatchExecutor) RunWorkflowUpgradeBatch(ctx context.Context, tx *sql.Tx, actor configmodel.Actor,
	projectID, role string, revision, targetRevision int64, after, typeID string, definition configmodel.ProjectDefinition,
) (configmodel.WorkflowUpgradeBatchResult, error) {
	workItemActor := workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
	runtime := e.service.workflowUpgradeScope(tx, workItemActor, projectID, definition, revision, role, true)
	candidates, err := listWorkflowUpgradeCandidates(ctx, runtime, targetRevision, after, typeID)
	if err != nil {
		return configmodel.WorkflowUpgradeBatchResult{}, err
	}
	result := configmodel.WorkflowUpgradeBatchResult{
		CandidateCount: len(candidates),
		BatchLimit:     maxRecordWorkflowMigrationBatch,
	}
	if len(candidates) == 0 {
		return result, nil
	}
	result.LastRecordID = candidates[len(candidates)-1].id
	selected, outcomes, err := assessWorkflowUpgradeCandidates(ctx, runtime, candidates)
	if err != nil {
		return configmodel.WorkflowUpgradeBatchResult{}, err
	}
	if len(selected) > 0 {
		entries, err := planAutomaticWorkflowUpgrade(ctx, runtime, selected)
		if err != nil {
			return configmodel.WorkflowUpgradeBatchResult{}, err
		}
		eligible := make([]recordWorkflowMigrationEntry, 0, len(entries))
		for _, entry := range entries {
			if entry.item.Action == "unchanged" && len(entry.item.Issues) == 0 {
				continue
			}
			item := workitembiz.RecordWorkflowMigrationOutcome{
				RecordID: entry.item.RecordID,
				Status:   "needs_confirmation",
				Issues:   sliceOrEmpty(entry.item.Issues),
			}
			if entry.canMigrate() {
				eligible = append(eligible, entry)
				item.Status = "upgraded"
			}
			outcomes = append(outcomes, item)
		}
		if len(eligible) != 0 {
			if _, err := runtime.apply(ctx, eligible); err != nil {
				return configmodel.WorkflowUpgradeBatchResult{}, err
			}
		}
	}
	result.Outcomes = outcomes
	return result, nil
}
