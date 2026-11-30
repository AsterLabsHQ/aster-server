package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
)

const maxRecordWorkflowMigrationBatch = 50

type RecordWorkflowMigrationInput struct {
	ExpectedConfigRevision int64                                `json:"expectedConfigRevision"`
	Records                []RecordWorkflowMigrationRecordInput `json:"records"`
}

type RecordWorkflowMigrationRecordInput struct {
	RecordID         string                               `json:"recordId"`
	ExpectedRevision int64                                `json:"expectedRevision"`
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
	RecordID                   string                              `json:"recordId"`
	Title                      string                              `json:"title"`
	RecordRevision             int64                               `json:"recordRevision"`
	SourceWorkflowID           string                              `json:"sourceWorkflowId,omitempty"`
	TargetWorkflowID           string                              `json:"targetWorkflowId,omitempty"`
	SourceSpaceReleaseRevision int64                               `json:"sourceSpaceReleaseRevision,omitempty"`
	TargetSpaceReleaseRevision int64                               `json:"targetSpaceReleaseRevision,omitempty"`
	SourceDefinitionSource     *ProjectTemplateDefinitionSource    `json:"sourceDefinitionSource,omitempty"`
	TargetDefinitionSource     *ProjectTemplateDefinitionSource    `json:"targetDefinitionSource,omitempty"`
	SourceStatusID             string                              `json:"sourceStatusId"`
	TargetStatusID             string                              `json:"targetStatusId,omitempty"`
	AvailableWorkflows         []RecordWorkflowMigrationOption     `json:"availableWorkflows"`
	AvailableStatuses          []WorkflowStatus                    `json:"availableStatuses"`
	AvailableRoles             []RecordWorkflowMigrationOption     `json:"availableRoles"`
	SourceNodes                []RecordWorkflowMigrationOption     `json:"sourceNodes"`
	TargetNodes                []RecordWorkflowMigrationOption     `json:"targetNodes"`
	NodeChanges                []RecordWorkflowMigrationNodeChange `json:"nodeChanges"`
	RoleChanges                []RecordWorkflowMigrationRoleChange `json:"roleChanges"`
	Issues                     []ProjectSpaceReleaseIssue          `json:"issues"`
	Action                     string                              `json:"action"`
}

type RecordWorkflowMigrationPreview struct {
	ProjectConfigRevision      int64                            `json:"projectConfigRevision"`
	TargetSpaceReleaseRevision int64                            `json:"targetSpaceReleaseRevision,omitempty"`
	TargetDefinitionSource     *ProjectTemplateDefinitionSource `json:"targetDefinitionSource,omitempty"`
	Items                      []RecordWorkflowMigrationItem    `json:"items"`
	CanApply                   bool                             `json:"canApply"`
	PreviewHash                string                           `json:"previewHash,omitempty"`
}

type RecordWorkflowMigrationResult struct {
	Items []Record `json:"items"`
}

type recordWorkflowMigrationScope struct {
	access  recordAccess
	release SpaceRelease
	config  int64
	kinds   map[string]SpaceType
	flows   map[string]SpaceWorkflow
}

type recordWorkflowMigrationEntry struct {
	item           RecordWorkflowMigrationItem
	before, after  Record
	sourceRevision int64
	flow           recordFlowSnapshot
	state          recordNodeState
}

func (s *Store) PreviewRecordWorkflowMigration(ctx context.Context, actor Principal, projectID string, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, error) {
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
	hash, err := hex.DecodeString(previewHash)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != previewHash {
		return RecordWorkflowMigrationResult{}, invalid("invalid_workflow_migration_preview", "请提供有效的流程升级预览摘要")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	scope, err := prepareRecordWorkflowMigration(ctx, tx, actor, projectID, input, true)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	preview, entries, err := scope.plan(ctx, input)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	if !preview.CanApply || preview.PreviewHash != previewHash {
		return RecordWorkflowMigrationResult{}, conflict("stale_workflow_migration_preview", "有工作项或升级设置已变化，请重新预览")
	}
	result, err := scope.apply(ctx, entries)
	if err != nil {
		return RecordWorkflowMigrationResult{}, err
	}
	return result, tx.Commit()
}

func prepareRecordWorkflowMigration(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, input RecordWorkflowMigrationInput, write bool) (recordWorkflowMigrationScope, error) {
	if err := validateRecordWorkflowMigrationInput(input); err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	project, revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, write)
	if err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	if role != "admin" {
		return recordWorkflowMigrationScope{}, &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, project.SpaceID, write); err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	if revision != input.ExpectedConfigRevision {
		return recordWorkflowMigrationScope{}, conflict("stale_config_revision", "项目配置已更新，请刷新后重新预览")
	}
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	if release == nil {
		return recordWorkflowMigrationScope{}, invalid("workflow_migration_requires_space_release", "请先为项目采用已发布的空间配置")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return recordWorkflowMigrationScope{}, err
	}
	return recordWorkflowMigrationScope{access: access, release: *release, config: revision,
		kinds: indexBy(release.Configuration.Types, func(kind SpaceType) string { return kind.ID }),
		flows: indexBy(release.Configuration.Workflows, func(flow SpaceWorkflow) string { return flow.ID })}, nil
}

func validateRecordWorkflowMigrationInput(input RecordWorkflowMigrationInput) error {
	if input.ExpectedConfigRevision < 1 {
		return invalid("invalid_revision", "请提供当前项目配置修订号")
	}
	if len(input.Records) == 0 || len(input.Records) > maxRecordWorkflowMigrationBatch {
		return invalid("invalid_workflow_migration_records", "一次请选择 1 至 50 条工作项")
	}
	seen := make(map[string]bool, len(input.Records))
	for _, item := range input.Records {
		if !ValidWorkItemID(item.RecordID) || seen[item.RecordID] || item.ExpectedRevision < 1 ||
			(item.TargetWorkflowID != "" && !configIdentifier.MatchString(item.TargetWorkflowID)) ||
			(item.TargetStatusID != "" && !configIdentifier.MatchString(item.TargetStatusID)) ||
			len(item.NodeMappings) > 50 || len(item.CompleteNodeIDs) > 50 || len(item.RoleMappings) > 80 {
			return invalid("invalid_workflow_migration_record", "工作项标识、版本或升级选择无效")
		}
		seen[item.RecordID] = true
	}
	return nil
}

func (scope recordWorkflowMigrationScope) plan(ctx context.Context, input RecordWorkflowMigrationInput) (RecordWorkflowMigrationPreview, []recordWorkflowMigrationEntry, error) {
	preview := RecordWorkflowMigrationPreview{ProjectConfigRevision: scope.config, TargetSpaceReleaseRevision: scope.release.Revision,
		TargetDefinitionSource: scope.release.TemplateDefinitionSource,
		Items:                  make([]RecordWorkflowMigrationItem, 0, len(input.Records)), CanApply: true}
	entries := make([]recordWorkflowMigrationEntry, 0, len(input.Records))
	for _, item := range input.Records {
		entry, err := scope.planEntry(ctx, item)
		if err != nil {
			return RecordWorkflowMigrationPreview{}, nil, err
		}
		entries = append(entries, entry)
	}
	if err := scope.checkBatchPredecessors(ctx, input, entries); err != nil {
		return RecordWorkflowMigrationPreview{}, nil, err
	}
	for i := range entries {
		entry := &entries[i]
		if len(entry.item.Issues) != 0 {
			entry.item.Action, preview.CanApply = "blocked", false
		}
		preview.Items = append(preview.Items, entry.item)
	}
	if !preview.CanApply {
		return preview, entries, nil
	}
	body, err := json.Marshal(struct {
		Tenant, Member, Project string
		Input                   RecordWorkflowMigrationInput
		Preview                 RecordWorkflowMigrationPreview
	}{scope.access.actor.TenantID, scope.access.actor.MemberID, scope.access.projectID, input, preview})
	if err != nil {
		return RecordWorkflowMigrationPreview{}, nil, err
	}
	digest := sha256.Sum256(body)
	preview.PreviewHash = hex.EncodeToString(digest[:])
	return preview, entries, nil
}

func (scope recordWorkflowMigrationScope) checkBatchPredecessors(ctx context.Context, input RecordWorkflowMigrationInput, entries []recordWorkflowMigrationEntry) error {
	after := make(map[string]Record, len(entries))
	plannedCategories := make(map[string]string, len(entries))
	for _, entry := range entries {
		after[entry.after.ID] = entry.after
		if entry.item.Action == "migrate" && len(entry.item.Issues) == 0 {
			plannedCategories[entry.after.ID] = statusCategory(entry.after.Workflow, entry.after.Status)
		}
	}
	for i := range entries {
		entry := &entries[i]
		if entry.item.Action != "migrate" {
			continue
		}
		prior := statusCategory(entry.before.Workflow, entry.before.Status)
		next := statusCategory(entry.after.Workflow, entry.after.Status)
		checkFinish := prior != "done" && next == "done"
		if checkFinish {
			if err := requireTaskPlanDeliverablesCompletedWithStatuses(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before, plannedCategories); err != nil {
				if err := entry.validationIssue(err); err != nil {
					return err
				}
				continue
			}
		}
		checkStart := len(input.Records[i].CompleteNodeIDs) != 0 || (prior == "todo" && next != "todo") || checkFinish
		if err := validatePlanActivityPredecessors(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID,
			entry.before.ID, "", prior == "todo" && checkStart, checkFinish); err != nil {
			if err := entry.validationIssue(err); err != nil {
				return err
			}
			continue
		}
		if len(entry.before.PredecessorIDs) == 0 || (!checkStart && !checkFinish) {
			continue
		}
		dependencies, err := loadTaskDependencies(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, entry.before.ID)
		if err != nil {
			return err
		}
		for _, dependency := range dependencies {
			if !checkTaskDependencyKind(dependency.Kind, checkStart, checkFinish) {
				continue
			}
			predecessor, planned := after[dependency.PredecessorID]
			if !planned {
				predecessor, err = findRecordIncludingArchived(ctx, scope.access.tx, scope.access.actor.TenantID, scope.access.projectID, dependency.PredecessorID)
				if err != nil {
					return err
				}
			}
			if statusCategory(predecessor.Workflow, predecessor.Status) != "done" {
				issue := incompleteTaskDependency(dependency.Kind)
				if dependency.Kind == taskDependencyFinishToStart {
					entry.issue(issue.Code, "前置任务完成后才能按此方案升级任务流程")
				} else {
					entry.issue(issue.Code, issue.Message)
				}
				break
			}
		}
	}
	return nil
}

func (scope recordWorkflowMigrationScope) planEntry(ctx context.Context, input RecordWorkflowMigrationRecordInput) (recordWorkflowMigrationEntry, error) {
	entry := recordWorkflowMigrationEntry{item: RecordWorkflowMigrationItem{
		RecordID: input.RecordID, TargetSpaceReleaseRevision: scope.release.Revision, TargetDefinitionSource: scope.release.TemplateDefinitionSource, Action: "blocked",
		AvailableWorkflows: []RecordWorkflowMigrationOption{}, AvailableStatuses: []WorkflowStatus{},
		AvailableRoles: []RecordWorkflowMigrationOption{}, SourceNodes: []RecordWorkflowMigrationOption{}, TargetNodes: []RecordWorkflowMigrationOption{},
		NodeChanges: []RecordWorkflowMigrationNodeChange{}, RoleChanges: []RecordWorkflowMigrationRoleChange{}, Issues: []ProjectSpaceReleaseIssue{},
	}}
	actor, tx, projectID := scope.access.actor, scope.access.tx, scope.access.projectID
	before, err := findRecord(ctx, tx, actor.TenantID, projectID, input.RecordID)
	var domain *Error
	if errors.As(err, &domain) && domain.Code == "record_not_found" {
		entry.issue("record_not_found", "工作项不存在、已归档或无法访问")
		return entry, nil
	}
	if err != nil {
		return entry, err
	}
	entry.before, entry.after = before, before
	entry.item.Title, entry.item.RecordRevision = before.Title, before.Revision
	entry.item.SourceWorkflowID, entry.item.SourceSpaceReleaseRevision = before.WorkflowID, before.SpaceReleaseRevision
	entry.item.SourceDefinitionSource = before.DefinitionSource
	entry.item.SourceStatusID = before.Status
	if input.ExpectedRevision != before.Revision {
		entry.issue("stale_revision", "工作项已更新，请刷新列表后重新预览")
		return entry, nil
	}
	kind, exists := scope.kinds[before.TypeID]
	if !exists {
		entry.issue("workflow_migration_type_missing", "当前空间版本缺少此工作项的类型")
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
	target, err := buildRecordFlow(scope.release.Configuration, kind, workflowID, defaultWorkflow())
	if err != nil {
		err = entry.validationIssue(err)
		return entry, err
	}
	entry.flow = target
	entry.item.TargetWorkflowID = workflowID
	entry.item.AvailableStatuses = target.Statuses
	if !workTimeTrackingAllowsNode(kind.WorkTimeTracking) && target.NodeFlow != nil &&
		slices.ContainsFunc(target.NodeFlow.Nodes, func(node SpaceWorkflowNode) bool { return node.RequireActualWorkTime }) {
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
	entry.sourceRevision = sourceRevision
	entry.item.SourceNodes = workflowMigrationNodeOptions(source)
	entry.item.TargetNodes = workflowMigrationNodeOptions(&target)
	if before.SpaceReleaseRevision == scope.release.Revision && before.WorkflowID == workflowID &&
		sameTemplateDefinitionSource(before.DefinitionSource, scope.release.TemplateDefinitionSource) {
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
	entry.after.RoleAssignments, entry.item.RoleChanges, err = planRecordWorkflowMigrationRoles(before, availableRoles, input.RoleMappings)
	if err != nil {
		err = entry.validationIssue(err)
		return entry, err
	}
	if err := scope.planEntryState(ctx, &entry, source, input); err != nil {
		return entry, err
	}
	if len(entry.item.Issues) == 0 {
		target.apply(&entry.after, workflowID, scope.release.Revision)
		entry.after.DefinitionSource = scope.release.TemplateDefinitionSource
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
	var nodes []SpaceWorkflowNode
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
	entry.item.Issues = append(entry.item.Issues, ProjectSpaceReleaseIssue{Code: code, Message: message})
}

func (entry *recordWorkflowMigrationEntry) validationIssue(err error) error {
	var domain *Error
	if errors.As(err, &domain) {
		entry.issue(domain.Code, domain.Message)
		return nil
	}
	return err
}

func (scope recordWorkflowMigrationScope) apply(ctx context.Context, entries []recordWorkflowMigrationEntry) (RecordWorkflowMigrationResult, error) {
	batchID := uuid.NewString()
	var completedTasks []string
	var migratedIDs []string
	for _, entry := range entries {
		if entry.item.Action == "migrate" {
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
		if entry.item.Action == "migrate" && enteredRecordDone(entry.before, entry.after) {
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
	result := RecordWorkflowMigrationResult{Items: make([]Record, 0, len(entries))}
	for _, entry := range entries {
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
	return result, nil
}

func (scope recordWorkflowMigrationScope) persistEntry(ctx context.Context, entry recordWorkflowMigrationEntry, batchID string) error {
	actor, tx, projectID := scope.access.actor, scope.access.tx, scope.access.projectID
	migrationID := uuid.NewString()
	data := map[string]any{
		"batchId": batchID, "migrationId": migrationID, "previousStatus": entry.before.Status, "status": entry.after.Status,
		"previousWorkflowId": entry.before.WorkflowID, "workflowId": entry.after.WorkflowID,
		"previousSpaceReleaseRevision": entry.before.SpaceReleaseRevision,
		"previousProjectRevision":      entry.sourceRevision, "projectRevision": scope.config,
		"nodeChanges": entry.item.NodeChanges, "roleChanges": entry.item.RoleChanges,
	}
	if entry.before.DefinitionSource != nil {
		data["previousDefinitionSource"] = entry.before.DefinitionSource
	}
	addRecordDefinitionEventSource(data, entry.after)
	details, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if changed := changedRecordRoles(entry.before.RoleAssignments, entry.after.RoleAssignments); len(changed) > 0 {
		if _, err := validateRecordRoles(ctx, tx, actor, projectID, entry.after.RoleDefinitions, entry.after.RoleAssignments); err != nil {
			return err
		}
		if err := replaceRecordRoles(ctx, tx, actor.TenantID, projectID, entry.before.ID, entry.after.RoleAssignments); err != nil {
			return err
		}
	}
	if err := persistRecordWorkflowMigration(ctx, tx, actor, projectID, migrationID, entry.before, entry.after,
		entry.sourceRevision, scope.config, entry.flow, entry.state, details); err != nil {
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
	if entry.flow.NodeFlow == nil || !slices.ContainsFunc(entry.flow.NodeFlow.Nodes, hasRequiredMigrationNodeDeliverables) {
		return recordCreation{}, false
	}
	return recordCreation{Record: entry.after, configRevision: scope.config, flow: &entry.flow}, true
}
