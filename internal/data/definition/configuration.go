package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

// manageProjectConfiguration grants project and space administrators authority
// over this project's configuration. memberRole remains the actor's actual
// project role for callers that also need to enforce work item access.
func manageProjectConfiguration(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string, write bool) (revision int64, memberRole string, err error) {
	scope, err := projectAuthorizationContext(tx, actor, projectID, "project_definition.manage")
	if err != nil {
		return 0, "", err
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return 0, "", err
		}
	}
	const query = `SELECT COALESCE(p.current_config_revision, 0), p.space_id, COALESCE(m.role, ''), COALESCE(s.role, '')
		FROM projects p
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(p.tenant_id,$2)
		LEFT JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(p.tenant_id,p.id,tm.id)
		LEFT JOIN space_effective_members s ON (s.tenant_id,s.space_id,s.member_id)=(p.tenant_id,p.space_id,tm.id)
		WHERE (p.tenant_id,p.id)=($1,$3) AND project_scope_is_active(p.tenant_id,p.id)
		AND (m.role IS NOT NULL OR s.role = 'admin') AND ` + tenantMemberActiveSQL
	const queryLock = query + ` FOR UPDATE OF p`
	var spaceID, projectRole string
	read := func(lock bool) error {
		var row *sql.Row
		if lock {
			row = scope.Transaction().QueryRowContext(ctx, queryLock, scope.Subject().TenantID(), scope.Subject().MemberID(), scope.ProjectID())
		} else {
			row = scope.Transaction().QueryRowContext(ctx, query, scope.Subject().TenantID(), scope.Subject().MemberID(), scope.ProjectID())
		}
		err := row.Scan(&revision, &spaceID, &memberRole, &projectRole)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("project_not_found", "项目不存在或无法访问")
		}
		return err
	}
	if err := read(write); err != nil {
		return 0, "", err
	}
	if write {
		if err := read(false); err != nil {
			return 0, "", err
		}
		if memberRole != "admin" && projectRole == "admin" {
			// Hold the home space after the project to serialize changes to
			// effective space membership with this mutation.
			if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
				actor.TenantID(), spaceID).Scan(&spaceID); err != nil {
				return 0, "", err
			}
			if err := read(false); err != nil {
				return 0, "", err
			}
		}
	}
	if memberRole != "admin" && projectRole != "admin" {
		return 0, "", forbidden("project_admin_required", "需要项目或空间管理员权限")
	}
	return revision, memberRole, nil
}

func readConfig(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (definitionbiz.ProjectConfig, error) {
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	modules, err := loadProjectModules(ctx, tx, tenantID, projectID)
	if err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, tenantID, projectID)
	relations, err := querySpaceRows(rows, err, scanRelation)
	if err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	taskTemplates, err := loadTaskTemplatesTx(ctx, tx, tenantID, projectID, revision)
	if err != nil {
		return definitionbiz.ProjectConfig{}, err
	}
	var automationTemplates []AutomationTemplate
	var numberSeries []RecordNumberSeries
	if revision > 0 {
		var automationJSON, numberSeriesJSON []byte
		if err := tx.QueryRowContext(ctx, `SELECT snapshot->'automationTemplates', snapshot->'recordNumberSeries' FROM project_config_revisions
			WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`, tenantID, projectID, revision).
			Scan(&automationJSON, &numberSeriesJSON); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		if len(automationJSON) > 0 {
			if err := json.Unmarshal(automationJSON, &automationTemplates); err != nil {
				return definitionbiz.ProjectConfig{}, err
			}
			for i := range automationTemplates {
				automationTemplates[i].SyncActions()
			}
		}
		if len(numberSeriesJSON) > 0 {
			if err := json.Unmarshal(numberSeriesJSON, &numberSeries); err != nil {
				return definitionbiz.ProjectConfig{}, err
			}
		}
	}
	return definitionbiz.ProjectConfig{
		Revision:            revision,
		Types:               types,
		Modules:             modules,
		Relations:           relations,
		TaskTemplates:       taskTemplates,
		AutomationTemplates: automationTemplates,
		RecordNumberSeries:  numberSeries,
	}, nil
}

func (s *Service) Config(ctx context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectConfig, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectConfig, error) {
		revision, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		return readConfig(ctx, tx, actor.TenantID(), projectID, revision)
	})
}

func (s *Service) PublishConfig(ctx context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.ProjectContentInput) (definitionbiz.ProjectConfig, error) {
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectConfig, error) {
		revision, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		if input.Revision != revision {
			return definitionbiz.ProjectConfig{}, conflict("stale_config_revision", "项目配置已更新，请刷新后再发布")
		}
		previous, err := readConfig(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		next := previous
		if input.Modules != nil {
			next.Modules = input.Modules
		}
		if input.TaskTemplates != nil {
			next.TaskTemplates = input.TaskTemplates
		}
		if input.AutomationTemplates != nil {
			next.AutomationTemplates = input.AutomationTemplates
		}
		if input.RecordNumberSeries != nil {
			next.RecordNumberSeries = input.RecordNumberSeries
		}
		next.TaskTemplates, err = configengine.MaterializeTaskTemplateResources(next.TaskTemplates, &definition, true)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		next, err = configengine.NormalizeConfigWithCatalog(next, &definition)
		if err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		if err := configengine.ValidateTaskTemplateCreateForms(definition, next.TaskTemplates); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		if err := configengine.ValidateAutomationTemplates(next.AutomationTemplates, next.Types, &definition); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		if err := scope.checkModuleDefaultViews(ctx, previous, next, &definition, &definition); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		next.Revision++
		if err := scope.persist(ctx, previous, next, definition, definitionPublication{}); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		if err := s.appendProjectEvent(ctx, tx, actor, projectID, "project.config_published",
			eventResource{Type: "project_config", ID: projectID, Revision: next.Revision},
			map[string]int64{"revision": next.Revision}); err != nil {
			return definitionbiz.ProjectConfig{}, err
		}
		return next, nil
	})
}

func (s *Service) CreateProject(ctx context.Context, actor definitionbiz.Actor, input definitionbiz.CreateProjectInput) (definitionbiz.Project, error) {
	if err := normalizeProjectCreation(&input); err != nil {
		return definitionbiz.Project{}, err
	}
	// Replays must see a successful prior creation after waiting for its key lock.
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.Project, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.Project{}, err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return definitionbiz.Project{}, err
		}
		var requestHash [32]byte
		if input.IdempotencyKey != "" {
			replay, hash, err := projectCreationReplay(ctx, tx, actor, input)
			if err != nil {
				return definitionbiz.Project{}, err
			}
			requestHash = hash
			if replay.ID != "" {
				return replay, nil
			}
		}
		if len(input.CrossProjectDateRuleBindings) > 0 {
			if input.PreviewHash == "" {
				return definitionbiz.Project{}, invalid("project_creation_cross_project_date_rule_bindings_preview_required", "使用日期规则绑定建项时须重新预检并提交摘要")
			}
			// Keep the space authorization ahead of peer checks without taking a
			// space lock before the peer project locks.
			if _, err := spaceAccess(ctx, tx, actor, input.SpaceID, false); err != nil {
				return definitionbiz.Project{}, err
			}
			writer, err := s.requirePlanningWriter()
			if err != nil {
				return definitionbiz.Project{}, err
			}
			if err := writer.LockPeerProjects(ctx, tx, planningActor(actor), "", input.CrossProjectDateRuleBindings); err != nil {
				if planningmodel.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
					return definitionbiz.Project{}, conflict("stale_project_creation_preview", "项目版本或依赖已变化，请重新预检")
				}
				return definitionbiz.Project{}, err
			}
		}
		plan, err := s.prepareProjectCreation(ctx, tx, actor, input, true)
		if err != nil {
			return definitionbiz.Project{}, err
		}
		if len(input.GroupMappings) != 0 && input.PreviewHash == "" {
			return definitionbiz.Project{}, invalid("project_creation_group_mapping_preview_required", "使用权限组映射建项时须重新预检并提交摘要")
		}
		if input.PreviewHash != "" {
			preview, err := plan.preview(ctx, s, tx, actor, input, true)
			if err != nil {
				return definitionbiz.Project{}, err
			}
			if !preview.CanCreate || preview.PreviewHash != input.PreviewHash {
				return definitionbiz.Project{}, conflict("stale_project_creation_preview", "项目版本或依赖已变化，请重新预检")
			}
		} else if len(plan.sourceGroupIDs) > 0 {
			groups, err := plan.previewGroups(ctx, tx, actor.TenantID(), input.SpaceID, nil, true)
			if err != nil {
				return definitionbiz.Project{}, err
			}
			if groups.blocked {
				return definitionbiz.Project{}, invalid("project_creation_permission_group_missing", "部分配置引用的权限组在目标空间中不可用")
			}
		}
		config := plan.config
		id, err := platformid.NewString()
		if err != nil {
			return definitionbiz.Project{}, err
		}
		result := definitionbiz.Project{ID: id, Name: input.Name, SpaceID: input.SpaceID, LifecycleRevision: 1}
		if plan.templateRevision > 0 {
			result.TemplateID, result.TemplateRevision = input.TemplateID, plan.templateRevision
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (tenant_id, id, name, space_id, template_id, template_revision)
			VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6::bigint, 0))`,
			actor.TenantID(), result.ID, result.Name, result.SpaceID, result.TemplateID, result.TemplateRevision); err != nil {
			return definitionbiz.Project{}, err
		}
		searchWriter, err := s.requireSearchWriter()
		if err != nil {
			return definitionbiz.Project{}, err
		}
		if err := searchWriter.WriteCatalogTitle(ctx, tx, actor.TenantID(), result.ID, "project", result.ID, result.Name); err != nil {
			return definitionbiz.Project{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
			VALUES ($1, $2, $3, 'admin')`, actor.TenantID(), result.ID, actor.MemberID()); err != nil {
			return definitionbiz.Project{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: result.ID}
		viewIDs, err := s.restoreSharedViews(ctx, tx, actor, result.ID, plan.sharedViews, plan.definition)
		if err != nil {
			return definitionbiz.Project{}, err
		}
		if result.TemplateRevision > 0 {
			if err := scope.saveProjectTemplateBindings(ctx, viewIDs, input.GroupMappings); err != nil {
				return definitionbiz.Project{}, err
			}
		}
		for i := range config.Modules {
			config.Modules[i].DefaultViewID = viewIDs[config.Modules[i].DefaultViewID]
		}
		if err := scope.persist(ctx, definitionbiz.ProjectConfig{}, config, *plan.definition, definitionPublication{}); err != nil {
			return definitionbiz.Project{}, err
		}
		if err := scope.checkModuleDefaultViews(ctx, definitionbiz.ProjectConfig{}, config, nil, plan.definition); err != nil {
			return definitionbiz.Project{}, err
		}
		createdData := map[string]any{"spaceId": result.SpaceID}
		var mappedGroups int
		for source, target := range input.GroupMappings {
			if source != target {
				mappedGroups++
			}
		}
		if mappedGroups > 0 {
			createdData["permissionGroupMappingCount"] = mappedGroups
		}
		if input.IncludeSampleData {
			createdData["includeSampleData"] = true
		}
		if input.TemplateID != "" {
			createdData["templateId"] = input.TemplateID
		}
		if input.TemplateParts != nil {
			createdData["templateParts"] = *input.TemplateParts
		}
		if result.TemplateRevision > 0 {
			createdData["templateRevision"] = result.TemplateRevision
		}
		if err := s.appendProjectEvent(ctx, tx, actor, result.ID, "project.created",
			eventResource{Type: "project", ID: result.ID, Revision: 1}, createdData); err != nil {
			return definitionbiz.Project{}, err
		}
		if len(input.CrossProjectDateRuleBindings) > 0 {
			writer, err := s.requirePlanningWriter()
			if err != nil {
				return definitionbiz.Project{}, err
			}
			if err := writer.PersistBindings(ctx, tx, planningActor(actor), result.ID, 1, input.CrossProjectDateRuleBindings); err != nil {
				return definitionbiz.Project{}, err
			}
		}
		if input.IncludeSampleData {
			seeder, err := s.requireTemplateSampleSeeder()
			if err != nil {
				return definitionbiz.Project{}, err
			}
			if err := seeder(ctx, tx, actor, result.ID, config.Revision, input.TemplateID); err != nil {
				return definitionbiz.Project{}, err
			}
		}
		if input.IdempotencyKey != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO project_creation_idempotency
				(tenant_id, member_id, key, request_hash, project_id) VALUES ($1, $2, $3, $4, $5)`,
				actor.TenantID(), actor.MemberID(), input.IdempotencyKey, requestHash[:], result.ID); err != nil {
				return definitionbiz.Project{}, err
			}
		}
		return result, nil
	})
}

const templateVisibleToMember = `EXISTS (SELECT 1 FROM space_effective_members m
	WHERE (m.tenant_id, m.space_id, m.member_id) = (t.tenant_id, t.space_id, $2))`

const templateHomeActiveSQL = `EXISTS (SELECT 1 FROM active_spaces home
	WHERE (home.tenant_id, home.id) = (t.tenant_id, t.space_id))`

// projectTemplateSource is the template version a new project copies; revision is zero for a
// built-in template.
type projectTemplateSource struct {
	contents projectTemplateContents
	revision int64
}

func loadProjectTemplate(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, input definitionbiz.CreateProjectInput) (projectTemplateSource, error) {
	if builtin, ok := findBuiltinProjectTemplate(input.TemplateID); ok {
		contents, err := builtin.contents()
		return projectTemplateSource{contents: contents}, err
	}
	var raw []byte
	var spaceID string
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT published.snapshot, published.space_id, published.revision
		FROM project_templates t JOIN project_template_revisions published
			ON (published.tenant_id, published.template_id, published.revision) =
				(t.tenant_id, t.id, COALESCE(NULLIF($4::bigint, 0), t.current_revision))
		WHERE t.tenant_id = $1 AND t.deleted_at IS NULL AND `+templateHomeActiveSQL+` AND (`+templateVisibleToMember+`)
		AND t.id = $3 AND t.current_revision IS NOT NULL`,
		actor.TenantID(), actor.MemberID(), input.TemplateID, input.TemplateRevision).
		Scan(&raw, &spaceID, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return projectTemplateSource{}, missing("template_not_found", "模板版本不存在或无法访问")
	}
	if err != nil {
		return projectTemplateSource{}, err
	}
	if input.SpaceID != spaceID {
		return projectTemplateSource{}, invalid("space_template_scope_mismatch", "空间项目模板只能在其所属空间内使用")
	}
	contents, err := decodeProjectTemplateSnapshot(raw)
	return projectTemplateSource{contents: contents, revision: revision}, err
}

func (s *Service) restoreSharedViews(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string,
	views []ProjectTemplateSharedView, definition *definitionbiz.ProjectDefinition,
) (map[string]string, error) {
	ids := make(map[string]string, len(views))
	viewsWriter, err := s.requireViewsWriter()
	if err != nil {
		return nil, err
	}
	searchWriter, err := s.requireSearchWriter()
	if err != nil {
		return nil, err
	}
	for _, view := range views {
		input := view.ViewInput
		if input.Visibility != "shared" {
			continue
		}
		if err := configengine.NormalizeTemplateViewScope(&input); err != nil {
			return nil, err
		}
		settings, err := prepareSharedViewSettings(definition, nil, input)
		if err != nil {
			return nil, err
		}
		id := uuid.NewString()
		if err := viewsWriter.InsertSharedProjectView(ctx, tx, actor.TenantID(), projectID, id, actor.MemberID(), settings); err != nil {
			return nil, err
		}
		if err := searchWriter.WriteCatalogTitle(ctx, tx, actor.TenantID(), projectID, "view", id, input.Name); err != nil {
			return nil, err
		}
		if view.SourceID != "" {
			ids[view.SourceID] = id
		}
	}
	return ids, nil
}
