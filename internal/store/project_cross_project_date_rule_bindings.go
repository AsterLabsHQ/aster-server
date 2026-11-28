package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
)

const (
	maxProjectCrossProjectDateRuleBindings         = 128
	invalidProjectCrossProjectDateRuleBindingsCode = "invalid_project_cross_project_date_rule_bindings"
)

type ProjectCrossProjectDateRuleSlot struct {
	WorkflowID string `json:"workflowId"`
	Key        string `json:"key"`
}

type ProjectCrossProjectDateRuleBinding struct {
	WorkflowID string `json:"workflowId"`
	Key        string `json:"key"`
	CrossProjectPlanEndpoint
}

type ProjectCrossProjectDateRuleBindings struct {
	Revision       int64                                `json:"revision"`
	ConfigRevision int64                                `json:"configRevision"`
	Bindings       []ProjectCrossProjectDateRuleBinding `json:"bindings"`
	Slots          []ProjectCrossProjectDateRuleSlot    `json:"slots"`
	Unavailable    []ProjectCrossProjectDateRuleSlot    `json:"unavailable,omitempty"`
}

type ReplaceProjectCrossProjectDateRuleBindingsInput struct {
	ExpectedRevision       int64                                `json:"expectedRevision"`
	ExpectedConfigRevision *int64                               `json:"expectedConfigRevision,omitempty"`
	Bindings               []ProjectCrossProjectDateRuleBinding `json:"bindings"`
}

func (s *Store) ProjectCrossProjectDateRuleBindings(ctx context.Context, actor Principal, projectID string) (ProjectCrossProjectDateRuleBindings, error) {
	if actor.IsApplication() {
		return ProjectCrossProjectDateRuleBindings{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	defer tx.Rollback()
	result, err := readProjectCrossProjectDateRuleBindings(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	active := make(map[ProjectCrossProjectDateRuleSlot]bool, len(result.Slots))
	for _, slot := range result.Slots {
		active[slot] = true
	}
	visible := make([]ProjectCrossProjectDateRuleBinding, 0, len(result.Bindings))
	availability := make(map[CrossProjectPlanEndpoint]bool)
	for _, binding := range result.Bindings {
		slot := binding.slot()
		if !active[slot] {
			result.Unavailable = append(result.Unavailable, slot)
			continue
		}
		allowed, cached := availability[binding.CrossProjectPlanEndpoint]
		if !cached {
			_, err := projectCrossProjectDateRuleBindingVersion(ctx, tx, actor, binding.CrossProjectPlanEndpoint, false)
			if err != nil && !isProjectCrossProjectDateRuleBindingUnavailable(err) {
				return ProjectCrossProjectDateRuleBindings{}, err
			}
			allowed = err == nil
			availability[binding.CrossProjectPlanEndpoint] = allowed
		}
		if allowed {
			visible = append(visible, binding)
		} else {
			result.Unavailable = append(result.Unavailable, slot)
		}
	}
	result.Bindings = visible
	return result, tx.Commit()
}

func (s *Store) ReplaceProjectCrossProjectDateRuleBindings(ctx context.Context, actor Principal, projectID string, input ReplaceProjectCrossProjectDateRuleBindingsInput) (ProjectCrossProjectDateRuleBindings, error) {
	if actor.IsApplication() {
		return ProjectCrossProjectDateRuleBindings{}, applicationOperationForbidden()
	}
	if input.ExpectedRevision < 0 || input.Bindings == nil || (input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1) {
		return ProjectCrossProjectDateRuleBindings{}, invalid(invalidProjectCrossProjectDateRuleBindingsCode, "请提供有效的修订号及流程绑定列表")
	}
	bindings, err := normalizeProjectCrossProjectDateRuleBindings(projectID, input.Bindings)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	defer tx.Rollback()
	// Check the local role before evaluating any peer provided in the request, then
	// recheck it under the canonical project locks used by record and rule writes.
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, false); err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if err := lockProjectCrossProjectDateRuleBindingProjects(ctx, tx, actor, projectID, bindings); err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	result, err := readProjectCrossProjectDateRuleBindings(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision != result.ConfigRevision {
		return ProjectCrossProjectDateRuleBindings{}, conflict("stale_config_revision", "项目配置已更新，请刷新后再保存日期规则绑定")
	}
	if input.ExpectedRevision != result.Revision {
		return ProjectCrossProjectDateRuleBindings{}, conflict("stale_project_cross_project_date_rule_bindings_revision", "项目日期规则绑定已更新，请刷新后重试")
	}
	if err := validateProjectCrossProjectDateRuleBindingSlots(bindings, result.Slots); err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if _, err := projectCrossProjectDateRuleBindingVersions(ctx, tx, actor, bindings, true); err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if !slices.Equal(bindings, result.Bindings) {
		result.Revision++
		result.Bindings = bindings
		if err := persistProjectCrossProjectDateRuleBindings(ctx, tx, actor, projectID, result.Revision, bindings); err != nil {
			return ProjectCrossProjectDateRuleBindings{}, err
		}
	}
	return result, tx.Commit()
}

func readProjectCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, write bool) (ProjectCrossProjectDateRuleBindings, error) {
	configRevision, err := requireConfigAdmin(ctx, tx, actor, projectID, write)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	result, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	result.ConfigRevision = configRevision
	definition, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, configRevision)
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if definition != nil {
		result.Slots = projectCrossProjectDateRuleSlots(&definition.Configuration)
	}
	return result, nil
}

func loadProjectCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectCrossProjectDateRuleBindings, error) {
	result := ProjectCrossProjectDateRuleBindings{Bindings: []ProjectCrossProjectDateRuleBinding{}, Slots: []ProjectCrossProjectDateRuleSlot{}}
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT revision, bindings FROM project_cross_project_date_rule_bindings WHERE (tenant_id, project_id)=($1,$2)`, tenantID, projectID).Scan(&result.Revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if err := json.Unmarshal(data, &result.Bindings); err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	return result, nil
}

func (binding ProjectCrossProjectDateRuleBinding) slot() ProjectCrossProjectDateRuleSlot {
	return ProjectCrossProjectDateRuleSlot{WorkflowID: binding.WorkflowID, Key: binding.Key}
}

func compareProjectCrossProjectDateRuleSlots(a, b ProjectCrossProjectDateRuleSlot) int {
	return cmp.Or(cmp.Compare(a.WorkflowID, b.WorkflowID), cmp.Compare(a.Key, b.Key))
}

func normalizeProjectCrossProjectDateRuleBindings(projectID string, bindings []ProjectCrossProjectDateRuleBinding) ([]ProjectCrossProjectDateRuleBinding, error) {
	if len(bindings) > maxProjectCrossProjectDateRuleBindings {
		return nil, invalid(invalidProjectCrossProjectDateRuleBindingsCode, "项目最多支持 128 条日期规则绑定")
	}
	result := slices.Clone(bindings)
	slices.SortFunc(result, func(a, b ProjectCrossProjectDateRuleBinding) int {
		return compareProjectCrossProjectDateRuleSlots(a.slot(), b.slot())
	})
	var workflowID string
	peers := make(map[CrossProjectPlanReference]bool)
	for index, binding := range result {
		_, valid := parsePlanActivityEndpoint(binding.ActivityID)
		if !valid || !configIdentifier.MatchString(binding.WorkflowID) || !configIdentifier.MatchString(binding.Key) ||
			!configIdentifier.MatchString(binding.ProjectID) || !ValidWorkItemID(binding.RootRecordID) || binding.ProjectID == projectID ||
			(index > 0 && binding.slot() == result[index-1].slot()) {
			return nil, invalid(invalidProjectCrossProjectDateRuleBindingsCode, "绑定须包含唯一流程关联键及其他项目的有效活动")
		}
		if binding.WorkflowID != workflowID {
			workflowID = binding.WorkflowID
			clear(peers)
		}
		peers[crossProjectPlanReference(binding.CrossProjectPlanEndpoint)] = true
		if len(peers) >= maxCrossProjectSchedulePlans {
			return nil, invalid(invalidProjectCrossProjectDateRuleBindingsCode, "每个流程最多绑定 7 个对端计划根，须为新工作项保留一个计划位置")
		}
	}
	return result, nil
}

func projectCrossProjectDateRuleSlots(definition *SpaceConfiguration) []ProjectCrossProjectDateRuleSlot {
	keys := make(map[ProjectCrossProjectDateRuleSlot]bool)
	if definition != nil {
		for _, workflow := range definition.Workflows {
			if workflow.NodeFlow == nil {
				continue
			}
			for _, preset := range workflow.NodeFlow.CrossProjectDateRulePresets {
				keys[ProjectCrossProjectDateRuleSlot{WorkflowID: workflow.ID, Key: preset.PeerKey}] = true
			}
		}
	}
	return spaceList(slices.SortedFunc(maps.Keys(keys), compareProjectCrossProjectDateRuleSlots))
}

func validateProjectCrossProjectDateRuleBindingSlots(bindings []ProjectCrossProjectDateRuleBinding, slots []ProjectCrossProjectDateRuleSlot) error {
	selected := make(map[ProjectCrossProjectDateRuleSlot]bool, len(bindings))
	workflows := make(map[string]bool)
	for _, binding := range bindings {
		selected[binding.slot()] = true
		workflows[binding.WorkflowID] = true
	}
	for _, slot := range slots {
		if workflows[slot.WorkflowID] && !selected[slot] {
			return invalid(invalidProjectCrossProjectDateRuleBindingsCode, "设置默认值的流程须绑定全部日期规则关联键")
		}
		delete(selected, slot)
	}
	if len(selected) > 0 {
		return invalid(invalidProjectCrossProjectDateRuleBindingsCode, "日期规则绑定必须使用当前定义中的流程和关联键")
	}
	return nil
}

func lockProjectCrossProjectDateRuleBindingProjects(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, bindings []ProjectCrossProjectDateRuleBinding) error {
	projects := make(map[string]bool)
	if projectID != "" {
		projects[projectID] = true
	}
	for _, binding := range bindings {
		projects[binding.ProjectID] = true
	}
	if len(projects) == 0 {
		return nil
	}
	_, err := lockCrossProjectWriteProjects(ctx, tx, actor, slices.Collect(maps.Keys(projects)))
	if isProjectCrossProjectDateRuleBindingUnavailable(err) {
		return projectCrossProjectDateRuleBindingUnavailable()
	}
	return err
}

type projectDateRuleBindingVersion struct {
	ConfigRevision   int64
	RootRevision     int64
	PlanRevision     int64
	ActivityRevision int64
}

func projectCrossProjectDateRuleBindingVersions(ctx context.Context, tx *sql.Tx, actor Principal, bindings []ProjectCrossProjectDateRuleBinding, write bool) ([]projectDateRuleBindingVersion, error) {
	versions := make([]projectDateRuleBindingVersion, 0, len(bindings))
	seen := make(map[CrossProjectPlanEndpoint]projectDateRuleBindingVersion, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		version, cached := seen[ref]
		if !cached {
			var err error
			version, err = projectCrossProjectDateRuleBindingVersion(ctx, tx, actor, ref, write)
			if isProjectCrossProjectDateRuleBindingUnavailable(err) {
				return nil, projectCrossProjectDateRuleBindingUnavailable()
			}
			if err != nil {
				return nil, err
			}
			seen[ref] = version
		}
		versions = append(versions, version)
	}
	return versions, nil
}

func projectCrossProjectDateRuleBindingVersion(ctx context.Context, tx *sql.Tx, actor Principal, ref CrossProjectPlanEndpoint, write bool) (projectDateRuleBindingVersion, error) {
	var result projectDateRuleBindingVersion
	endpoint, valid := parsePlanActivityEndpoint(ref.ActivityID)
	if !valid {
		return result, projectCrossProjectDateRuleBindingUnavailable()
	}
	configRevision, _, err := authorizeRecordForm(ctx, tx, actor, ref.ProjectID, true)
	if err != nil {
		return result, err
	}
	if configRevision == 0 {
		return result, projectCrossProjectDateRuleBindingUnavailable()
	}
	access, err := loadRecordAccess(ctx, tx, actor, ref.ProjectID)
	if err != nil {
		return result, err
	}
	access.writing = write
	if err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint); err != nil {
		return result, err
	}
	root, err := requireRecordPlanScheduleRoot(ctx, access, ref.RootRecordID)
	if err != nil {
		return result, err
	}
	activity := root
	if endpoint.recordID != root.ID {
		activity, err = findRecord(ctx, tx, actor.TenantID, ref.ProjectID, endpoint.recordID)
		if err != nil {
			return result, err
		}
		action, err := access.loadRecordActionAccess(ctx, activity.ID)
		if err != nil {
			return result, err
		}
		if err := action.require(ctx, access, activity, action.policy.Update, write); err != nil {
			return result, err
		}
	}
	plan, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, ref.ProjectID, ref.RootRecordID)
	if err != nil {
		return result, err
	}
	return projectDateRuleBindingVersion{ConfigRevision: configRevision, RootRevision: root.Revision, PlanRevision: plan.Revision, ActivityRevision: activity.Revision}, nil
}

func projectCrossProjectDateRuleBindingUnavailable() *Error {
	return &Error{Code: "project_cross_project_date_rule_binding_unavailable", Message: "至少一个绑定活动不可用或缺少编辑权限", Status: http.StatusConflict}
}

func isProjectCrossProjectDateRuleBindingUnavailable(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && (domain.Status == http.StatusForbidden || domain.Status == http.StatusNotFound || domain.Code == "project_cross_project_date_rule_binding_unavailable" || domain.Code == "project_unpublished")
}

func persistProjectCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, revision int64, bindings []ProjectCrossProjectDateRuleBinding) error {
	encoded, err := json.Marshal(bindings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_cross_project_date_rule_bindings(tenant_id,project_id,revision,bindings)
		VALUES ($1,$2,$3,$4) ON CONFLICT (tenant_id,project_id) DO UPDATE SET revision=EXCLUDED.revision, bindings=EXCLUDED.bindings`, actor.TenantID, projectID, revision, string(encoded)); err != nil {
		return err
	}
	return appendEvent(ctx, tx, actor, projectID, "project.cross_project_date_rule_bindings_updated",
		eventResource{Type: "project", ID: projectID}, map[string]any{"revision": revision, "bindingCount": len(bindings)})
}
