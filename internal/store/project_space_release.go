package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type ProjectSpaceReleaseIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ProjectSpaceReleasePreview struct {
	ProjectRevision             int64                      `json:"projectRevision"`
	SpaceID                     string                     `json:"spaceId"`
	CurrentSpaceReleaseRevision int64                      `json:"currentSpaceReleaseRevision,omitempty"`
	TargetSpaceReleaseRevision  int64                      `json:"targetSpaceReleaseRevision"`
	AddedTypeIDs                []string                   `json:"addedTypeIds"`
	UpdatedTypeIDs              []string                   `json:"updatedTypeIds"`
	DisabledTypeIDs             []string                   `json:"disabledTypeIds,omitempty"`
	ReenabledTypeIDs            []string                   `json:"reenabledTypeIds,omitempty"`
	RemovedTypeIDs              []string                   `json:"removedTypeIds"`
	Issues                      []ProjectSpaceReleaseIssue `json:"issues"`
}

type projectReleaseScope struct {
	configScope
	spaceID       string
	revision      int64
	groupMappings map[string]string
}

type projectReleasePlan struct {
	previous             ProjectConfig
	next                 ProjectConfig
	preview              ProjectSpaceReleasePreview
	roleDefaultKeyLimits map[string]int
	crossSpaceFields     *crossSpaceFieldAdoption
}

// Resolve the definition pinned to the project revision. Both publication paths use the same definition model.
func loadAdoptedSpaceRelease(ctx context.Context, tx *sql.Tx, tenantID, projectID string, projectRevision int64) (*SpaceRelease, error) {
	if projectRevision == 0 {
		return nil, nil
	}
	var release SpaceRelease
	var templateID string
	var templateRevision, projectDefinitionRevision int64
	var snapshot, groupMappingsJSON []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(r.revision, 0),
		COALESCE(r.draft_revision, t.draft_revision, p.draft_revision), COALESCE(r.published_at, t.published_at, p.published_at),
		COALESCE(r.snapshot, t.snapshot->'definition', p.snapshot), COALESCE(c.definition_template_id, ''),
		COALESCE(c.definition_template_revision, 0), COALESCE(p.revision, 0),
		(`+projectGroupMappingsJSON+`)
		FROM project_config_revisions c LEFT JOIN space_config_releases r
		  ON (r.tenant_id, r.space_id, r.revision) = (c.tenant_id, c.space_id, c.space_release_revision)
		LEFT JOIN project_template_revisions t ON (t.tenant_id, t.space_id, t.template_id, t.revision) =
		  (c.tenant_id, c.space_id, c.definition_template_id, c.definition_template_revision)
		LEFT JOIN project_definition_releases p ON (p.tenant_id, p.project_id, p.revision) =
		  (c.tenant_id, c.project_id, c.definition_project_revision)
		WHERE c.tenant_id = $1 AND c.project_id = $2 AND c.revision = $3
		  AND COALESCE(r.revision, t.revision, p.revision) IS NOT NULL`, tenantID, projectID, projectRevision).
		Scan(&release.Revision, &release.DraftRevision, &release.PublishedAt, &snapshot, &templateID, &templateRevision,
			&projectDefinitionRevision, &groupMappingsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(snapshot, &release.Configuration); err != nil {
		return nil, err
	}
	release.Configuration.Revision = release.DraftRevision
	release.PublishedAt = release.PublishedAt.UTC()
	if projectDefinitionRevision > 0 {
		release.TemplateDefinitionSource = projectDefinitionSource(projectID, projectDefinitionRevision)
		return &release, nil
	}
	groupMappings, err := decodeProjectGroupMappings(groupMappingsJSON)
	if err != nil {
		return nil, err
	}
	release.hasProjectGroupMappings = len(groupMappings) > 0
	remapProjectDefinitionGroups(&release.Configuration, groupMappings)
	release.TemplateDefinitionSource = templateDefinitionSource(templateID, templateRevision)
	return &release, nil
}

func loadScopedSpaceRelease(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, releaseRevision int64) (SpaceRelease, error) {
	release, err := scanSpaceRelease(tx.QueryRowContext(ctx, `SELECT revision, draft_revision, published_at, snapshot
		FROM space_config_releases WHERE tenant_id = $1 AND space_id = $2 AND revision = $3`, tenantID, spaceID, releaseRevision))
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceRelease{}, missing("space_release_not_found", "空间发布版本不存在或无法访问")
	}
	return release, err
}

func materializeProjectRelease(release SpaceRelease) ProjectConfig {
	fields := indexBy(release.Configuration.Fields, func(field SpaceField) string { return field.ID })
	workflows := indexBy(release.Configuration.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
	config := ProjectConfig{SpaceReleaseRevision: release.Revision, DefinitionSource: release.TemplateDefinitionSource, Modules: []Module{},
		Types: make([]Type, 0, len(release.Configuration.Types)), Relations: slices.Clone(release.Configuration.Relations)}
	for _, definition := range release.Configuration.Types {
		kind := Type{ID: definition.ID, Key: definition.Key, Name: definition.Name, IsTask: definition.IsTask, Disabled: definition.Disabled, Visibility: definition.Visibility,
			ReadGroupIDs: slices.Clone(definition.ReadGroupIDs), ActionPolicy: definition.ActionPolicy,
			WorkTimeTracking: definition.WorkTimeTracking,
			OverallSchedule:  cloneWorkItemOverallSchedule(definition.OverallSchedule),
			VisibilityRules:  cloneWorkItemVisibilityRules(definition.VisibilityRules),
			Fields:           make([]Field, 0, len(definition.FieldBindings)), Workflow: defaultWorkflow()}
		for _, binding := range definition.FieldBindings {
			kind.Fields = append(kind.Fields, binding.asProjectField(fields[binding.FieldID]))
		}
		if definition.DefaultWorkflowID != "" {
			workflow := workflows[definition.DefaultWorkflowID]
			kind.Workflow = &Workflow{InitialStatusID: workflow.InitialStatusID, Statuses: slices.Clone(workflow.Statuses),
				Transitions: make([]WorkflowTransition, 0, len(workflow.Transitions))}
			for _, edge := range workflow.Transitions {
				kind.Workflow.Transitions = append(kind.Workflow.Transitions, WorkflowTransition{From: edge.From, To: edge.To})
			}
		}
		config.Types = append(config.Types, kind)
	}
	return config
}

func requireProjectReleaseScope(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, write bool) (projectReleaseScope, error) {
	revision, err := requireConfigAdmin(ctx, tx, actor, projectID, write)
	if err != nil {
		return projectReleaseScope{}, err
	}
	scope := projectReleaseScope{configScope: configScope{tx: tx, tenant: actor.TenantID, project: projectID}, revision: revision}
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`, scope.args()...).Scan(&scope.spaceID); err != nil {
		return projectReleaseScope{}, err
	}
	if _, err := spaceAccess(ctx, tx, actor, scope.spaceID, write); err != nil {
		return projectReleaseScope{}, err
	}
	scope.groupMappings, err = loadProjectGroupMappings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return projectReleaseScope{}, err
	}
	return scope, nil
}

func (s *Store) PreviewProjectSpaceRelease(ctx context.Context, actor Principal, projectID string, releaseRevision int64) (ProjectSpaceReleasePreview, error) {
	if releaseRevision < 1 {
		return ProjectSpaceReleasePreview{}, invalid("invalid_revision", "请提供有效的空间发布版本号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectSpaceReleasePreview{}, err
	}
	defer tx.Rollback()
	scope, err := requireProjectReleaseScope(ctx, tx, actor, projectID, false)
	if err != nil {
		return ProjectSpaceReleasePreview{}, err
	}
	plan, err := scope.planRelease(ctx, releaseRevision)
	if err != nil {
		return ProjectSpaceReleasePreview{}, err
	}
	return plan.preview, tx.Commit()
}

func (s *Store) AdoptProjectSpaceRelease(ctx context.Context, actor Principal, projectID string, expectedRevision, releaseRevision int64) (ProjectConfig, error) {
	if expectedRevision < 1 || releaseRevision < 1 {
		return ProjectConfig{}, invalid("invalid_revision", "请提供项目配置修订号及空间发布版本号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectConfig{}, err
	}
	defer tx.Rollback()
	scope, err := requireProjectReleaseScope(ctx, tx, actor, projectID, true)
	if err != nil {
		return ProjectConfig{}, err
	}
	if scope.revision != expectedRevision {
		return ProjectConfig{}, conflict("stale_config_revision", "项目配置已更新，请刷新版本预检")
	}
	plan, err := scope.planRelease(ctx, releaseRevision)
	if err != nil {
		return ProjectConfig{}, err
	}
	if len(plan.preview.Issues) > 0 {
		issue := plan.preview.Issues[0]
		return ProjectConfig{}, conflict(issue.Code, issue.Message)
	}
	if plan.previous.SpaceReleaseRevision == releaseRevision {
		return plan.previous, tx.Commit()
	}
	plan.next.Revision = scope.revision + 1
	if err := scope.persist(ctx, plan.previous, plan.next); err != nil {
		return ProjectConfig{}, err
	}
	if err := pruneProjectRoleDefaultBindings(ctx, tx, actor.TenantID, projectID, plan.roleDefaultKeyLimits); err != nil {
		return ProjectConfig{}, err
	}
	if err := scope.persistCrossSpaceFieldAdoption(ctx, actor, plan.crossSpaceFields); err != nil {
		return ProjectConfig{}, err
	}
	if err := appendProjectSpaceReleaseAdopted(ctx, tx, actor, projectID, scope.spaceID, plan.next, plan.previous.SpaceReleaseRevision); err != nil {
		return ProjectConfig{}, err
	}
	return plan.next, tx.Commit()
}

func (scope projectReleaseScope) planRelease(ctx context.Context, releaseRevision int64) (projectReleasePlan, error) {
	previous, err := readConfig(ctx, scope.tx, scope.tenant, scope.project, scope.revision)
	if err != nil {
		return projectReleasePlan{}, err
	}
	target, err := loadScopedSpaceRelease(ctx, scope.tx, scope.tenant, scope.spaceID, releaseRevision)
	if err != nil {
		return projectReleasePlan{}, err
	}
	remapProjectDefinitionGroups(&target.Configuration, scope.groupMappings)
	preview := ProjectSpaceReleasePreview{ProjectRevision: scope.revision, SpaceID: scope.spaceID,
		CurrentSpaceReleaseRevision: previous.SpaceReleaseRevision, TargetSpaceReleaseRevision: releaseRevision,
		AddedTypeIDs: []string{}, UpdatedTypeIDs: []string{}, RemovedTypeIDs: []string{}, Issues: []ProjectSpaceReleaseIssue{}}
	if previous.SpaceReleaseRevision == releaseRevision {
		return projectReleasePlan{previous: previous, next: previous, preview: preview}, nil
	}
	priorRelease, err := loadAdoptedSpaceRelease(ctx, scope.tx, scope.tenant, scope.project, scope.revision)
	if err != nil {
		return projectReleasePlan{}, err
	}
	next := materializeProjectRelease(target)
	next.Modules, next.TaskTemplates = previous.Modules, previous.TaskTemplates
	next.AutomationTemplates = previous.AutomationTemplates
	next.RecordNumberSeries = previous.RecordNumberSeries
	collectReleaseTypeDiff(&preview, previous, next, priorRelease, target)
	tasks, taskResourceErr := materializeTaskTemplateResources(next.TaskTemplates, &target.Configuration, true)
	if taskResourceErr != nil {
		var domain *Error
		if !errors.As(taskResourceErr, &domain) {
			return projectReleasePlan{}, taskResourceErr
		}
		preview.Issues = append(preview.Issues, ProjectSpaceReleaseIssue{Code: domain.Code, Message: domain.Message})
		return projectReleasePlan{previous: previous, next: next, preview: preview}, nil
	}
	next.TaskTemplates = tasks
	normalized, validationErr := normalizeConfigWithCatalog(next, next.managedDefinitions(), &target.Configuration)
	if validationErr == nil {
		next = normalized
	}
	defaultBindings, err := loadProjectRoleDefaultBindings(ctx, scope.tx, scope.tenant, scope.project)
	if err != nil {
		return projectReleasePlan{}, err
	}
	defaultKeyLimits := projectRoleDefaultKeyLimits(&target)
	crossSpaceFields, crossSpaceFieldErr := scope.planCrossSpaceFieldAdoption(ctx, &target)
	for _, issue := range []error{validationErr, scope.checkProjectOwnedRelationDetachment(ctx, previous, next), scope.checkCompatibility(ctx, previous, next),
		scope.checkAdoptionViews(ctx, previous, next, priorRelease, &target),
		validateSpacePermissionGroupReferences(ctx, scope.tx, scope.tenant, scope.spaceID, target.Configuration),
		validateTaskTemplateCreateForms(target.Configuration, next.TaskTemplates),
		validateAutomationTemplates(next.AutomationTemplates, next.Types, &target.Configuration),
		checkProjectRoleDefaultAdoption(defaultBindings, defaultKeyLimits), crossSpaceFieldErr} {
		if issue == nil {
			continue
		}
		var domain *Error
		if !errors.As(issue, &domain) {
			return projectReleasePlan{}, issue
		}
		preview.Issues = append(preview.Issues, ProjectSpaceReleaseIssue{Code: domain.Code, Message: domain.Message})
	}
	return projectReleasePlan{previous: previous, next: next, preview: preview, roleDefaultKeyLimits: defaultKeyLimits, crossSpaceFields: crossSpaceFields}, nil
}

func (scope projectReleaseScope) checkAdoptionViews(ctx context.Context, previous, next ProjectConfig, prior, target *SpaceRelease) error {
	views, err := queryRows(ctx, scope.tx, scanView, `SELECT id, revision, settings FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND visibility = 'shared' AND deleted_at IS NULL
		ORDER BY id`, scope.args()...)
	if err != nil || len(views) == 0 {
		return err
	}
	oldCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(previous.Types, func(kind Type) string { return kind.ID }), prior)
	if err != nil {
		return err
	}
	nextCatalog, err := readViewCatalogAtRelease(ctx, scope.tx, scope.tenant, scope.project, views,
		indexBy(next.Types, func(kind Type) string { return kind.ID }), target)
	if err != nil {
		return err
	}
	for _, view := range views {
		if oldCatalog.validate(view.ViewInput) == nil && nextCatalog.validate(view.ViewInput) != nil {
			return conflict("project_view_incompatible_with_space_release", "空间版本会使项目视图「"+view.Name+"」的配置失效，请先修复该视图")
		}
	}
	return nil
}

func collectReleaseTypeDiff(preview *ProjectSpaceReleasePreview, previous, next ProjectConfig, prior *SpaceRelease, target SpaceRelease) {
	oldTypes := indexBy(previous.Types, func(kind Type) string { return kind.ID })
	newTypes := indexBy(next.Types, func(kind Type) string { return kind.ID })
	oldDefinitions := releaseTypeDefinitions(prior)
	newDefinitions := releaseTypeDefinitions(&target)
	for _, kind := range next.Types {
		old, exists := oldTypes[kind.ID]
		if !exists {
			preview.AddedTypeIDs = append(preview.AddedTypeIDs, kind.ID)
			continue
		}
		if !sameDefinition(old, kind) || !sameDefinition(oldDefinitions[kind.ID], newDefinitions[kind.ID]) {
			preview.UpdatedTypeIDs = append(preview.UpdatedTypeIDs, kind.ID)
		}
		if old.Disabled != kind.Disabled {
			if kind.Disabled {
				preview.DisabledTypeIDs = append(preview.DisabledTypeIDs, kind.ID)
			} else {
				preview.ReenabledTypeIDs = append(preview.ReenabledTypeIDs, kind.ID)
			}
		}
	}
	for _, kind := range previous.Types {
		if _, exists := newTypes[kind.ID]; !exists {
			preview.RemovedTypeIDs = append(preview.RemovedTypeIDs, kind.ID)
		}
	}
}

type releaseTypeDefinition struct {
	Type      SpaceType
	Roles     []SpaceRole
	Workflows []SpaceWorkflow
	Forms     []SpaceForm
	Rollups   []SpaceRollup
}

func releaseTypeDefinitions(release *SpaceRelease) map[string]releaseTypeDefinition {
	if release == nil {
		return nil
	}
	catalog := release.Configuration
	roles := indexBy(catalog.Roles, func(role SpaceRole) string { return role.ID })
	workflows := indexBy(catalog.Workflows, func(workflow SpaceWorkflow) string { return workflow.ID })
	types := make(map[string]releaseTypeDefinition, len(catalog.Types))
	for _, kind := range catalog.Types {
		definition := releaseTypeDefinition{Type: kind}
		for _, id := range kind.RoleIDs {
			definition.Roles = append(definition.Roles, roles[id])
		}
		for _, id := range kind.WorkflowIDs {
			definition.Workflows = append(definition.Workflows, workflows[id])
		}
		for _, form := range catalog.Forms {
			if form.TypeID == kind.ID {
				definition.Forms = append(definition.Forms, form)
			}
		}
		for _, rollup := range catalog.Rollups {
			if rollup.SourceTypeID == kind.ID {
				definition.Rollups = append(definition.Rollups, rollup)
			}
		}
		types[kind.ID] = definition
	}
	return types
}

func sameDefinition[T any](a, b T) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

func checkManagedProjectConfig(previous, next ProjectConfig) error {
	if next.SpaceReleaseRevision != 0 && next.SpaceReleaseRevision != previous.SpaceReleaseRevision {
		return conflict("space_release_revision_managed", "请通过采用空间发布版本更改项目配置来源")
	}
	if next.DefinitionSource != nil && !sameTemplateDefinitionSource(next.DefinitionSource, previous.DefinitionSource) {
		if next.DefinitionSource.Kind == "project" {
			return conflict("project_definition_source_managed", "请通过发布项目配置草稿更改项目定义来源")
		}
		return conflict("template_definition_source_managed", "请通过项目模板升级更改项目定义来源")
	}
	if !previous.managedDefinitions() {
		return nil
	}
	managedMessage := "工作项类型、字段、工作流和关系由空间发布版本管理"
	if previous.DefinitionSource != nil {
		managedMessage = "工作项类型、字段、工作流和关系由项目模板发布版本管理"
		if previous.DefinitionSource.Kind == "project" {
			managedMessage = "请通过项目配置草稿修改工作项类型、字段、工作流和关系"
		}
	}
	oldTypes := indexBy(previous.Types, func(kind Type) string { return kind.ID })
	for index := range next.Types {
		kind := &next.Types[index]
		oldKind := oldTypes[kind.ID]
		if err := validateWorkTimeTracking(kind.WorkTimeTracking); err != nil {
			return err
		}
		if kind.WorkTimeTracking == "" || effectiveWorkTimeTracking(kind.WorkTimeTracking) == effectiveWorkTimeTracking(oldKind.WorkTimeTracking) {
			kind.WorkTimeTracking = oldKind.WorkTimeTracking
		}
		if kind.OverallSchedule == nil {
			kind.OverallSchedule = cloneWorkItemOverallSchedule(oldKind.OverallSchedule)
		} else {
			kind.OverallSchedule = cloneWorkItemOverallSchedule(kind.OverallSchedule)
			slices.Sort(kind.OverallSchedule.RoleIDs)
		}
		// Older project configuration clients may omit the space-managed rules.
		// A space-managed type can only be re-enabled through a definition release.
		if oldKind.Disabled {
			kind.Disabled = true
		}
		if kind.ActionPolicy == nil {
			kind.ActionPolicy = oldKind.ActionPolicy
		}
		if kind.ReadGroupIDs == nil {
			kind.ReadGroupIDs = oldKind.ReadGroupIDs
		}
		if kind.VisibilityRules == nil {
			kind.VisibilityRules = cloneWorkItemVisibilityRules(oldKind.VisibilityRules)
		}
		oldFields := indexBy(oldKind.Fields, func(field Field) string { return field.ID })
		for i := range kind.Fields {
			field := &kind.Fields[i]
			oldField := oldFields[field.ID]
			if field.ReadGroupIDs == nil {
				field.ReadGroupIDs = oldField.ReadGroupIDs
			}
			if field.WriteGroupIDs == nil {
				field.WriteGroupIDs = oldField.WriteGroupIDs
			}
		}
		if err := normalizeProjectTypeAccess(kind); err != nil {
			return err
		}
	}
	if !slices.EqualFunc(previous.Types, next.Types, sameDefinition[Type]) || len(previous.Relations) != len(next.Relations) {
		return conflict("project_config_managed_by_space", managedMessage)
	}
	oldRelations := indexBy(previous.Relations, func(relation Relation) string { return relation.ID })
	for _, relation := range next.Relations {
		if !sameDefinition(oldRelations[relation.ID], relation) {
			return conflict("project_config_managed_by_space", managedMessage)
		}
	}
	return nil
}

func sameTemplateDefinitionSource(left, right *ProjectTemplateDefinitionSource) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func appendProjectSpaceReleaseAdopted(ctx context.Context, tx *sql.Tx, actor Principal, projectID, spaceID string, config ProjectConfig, previous int64) error {
	data := map[string]any{"spaceId": spaceID, "spaceReleaseRevision": config.SpaceReleaseRevision, "projectRevision": config.Revision}
	if previous > 0 {
		data["previousSpaceReleaseRevision"] = previous
	}
	return appendEvent(ctx, tx, actor, projectID, "project.space_release_adopted",
		eventResource{Type: "project_config", ID: projectID, Revision: config.Revision}, data)
}
