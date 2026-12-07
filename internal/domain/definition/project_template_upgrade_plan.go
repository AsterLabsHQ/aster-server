package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strings"

	platformid "ones.local/backend/internal/platform/id"
)

const templateUpgradeViewPrefix = "upgrade-view-"

func (s *Service) planProjectTemplateUpgrade(ctx context.Context, runtime ConfigRuntime, tx *sql.Tx, actor Actor, template Template, target int64,
	incoming projectTemplateContents, selection ProjectTemplateUpgradeSelection, write bool,
) (plannedProjectTemplateUpgrade, error) {
	projectID := selection.ProjectID
	plan := plannedProjectTemplateUpgrade{entry: ProjectTemplateUpgradeEntry{
		ProjectID: projectID, Changes: []ProjectTemplateUpgradeChange{}, Issues: []ConfigurationIssue{},
	}}
	revision, projectRole, err := manageProjectConfiguration(ctx, tx, actor, projectID, write)
	if err != nil {
		return plan, err
	}
	scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
	var source int64
	err = tx.QueryRowContext(ctx, `SELECT template_revision FROM projects
		WHERE (tenant_id,id,template_id,space_id)=($1,$2,$3,$4)`, scope.args(template.ID, template.SpaceID)...).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return plan, invalid("project_template_upgrade_origin", "项目不是从此模板创建的")
	}
	if err != nil {
		return plan, err
	}
	plan.entry.SourceRevision, plan.entry.ProjectRevision = source, revision
	if target < source {
		return plan, invalid("project_template_upgrade_older_version", "目标模板版本须新于项目的模板基线")
	}
	if target == source {
		plan.entry.Status = "unchanged"
		return plan, nil
	}
	space, err := spaceAccess(ctx, tx, actor, template.SpaceID, false)
	if err != nil {
		return plan, err
	}
	if space.Role != "admin" {
		if err := authorizeProjectTemplateUse(ctx, runtime, tx, actor, CreateProjectInput{SpaceID: template.SpaceID}, incoming, write); err != nil {
			return plan, err
		}
	}
	currentDraft, active, err := scope.templateUpgradeCurrentDraft(ctx)
	if err != nil {
		return plan, err
	}
	if active {
		pending, err := loadProjectTemplateUpgradeDraft(ctx, scope, currentDraft.Revision)
		if err != nil {
			return plan, err
		}
		current := currentDraft.Configuration
		current.Revision = 0
		if pending == nil || pending.TemplateID != template.ID || pending.TemplateRevision != target ||
			currentDraft.BaseProjectRevision != revision || !sameDefinition(current, pending.Contents.definition) {
			return plan, conflict("project_template_upgrade_draft_in_use", "项目已有待处理的配置草稿，请先处理该草稿")
		}
	}
	plan.entry.DraftRevision = currentDraft.Revision
	base, err := readTemplateUpgradeRelease(ctx, runtime, tx, actor.TenantID(), template.ID, source)
	if err != nil {
		return plan, err
	}
	viewIDs, groupMappings, err := scope.loadProjectTemplateBindings(ctx)
	if err != nil {
		return plan, err
	}
	local, viewRevisions, err := readLocalProjectTemplateUpgradeContents(ctx, runtime, scope, revision)
	if err != nil {
		return plan, err
	}
	for _, views := range [][]ProjectTemplateSharedView{base.views, incoming.views} {
		for _, view := range views {
			if viewIDs[view.SourceID] != "" {
				continue
			}
			id, err := projectTemplateUpgradeDigest([]string{projectID, view.SourceID})
			if err != nil {
				return plan, err
			}
			viewIDs[view.SourceID] = templateUpgradeViewPrefix + id
		}
	}
	base, err = mapProjectTemplateUpgradeContents(runtime, base, viewIDs, groupMappings)
	if err != nil {
		return plan, err
	}
	incoming, err = mapProjectTemplateUpgradeContents(runtime, incoming, viewIDs, groupMappings)
	if err != nil {
		return plan, err
	}
	protected, err := scope.projectTemplateUpgradeProtected(ctx, base)
	if err != nil {
		return plan, err
	}
	mergedBundle, changes, err := runtime.MergeTemplateUpgradeContents(base.bundle(), local.bundle(), incoming.bundle(), selection.Resolutions, protected)
	if err != nil {
		return plan, err
	}
	merged := contentsFromBundle(mergedBundle)
	if changes != nil {
		plan.entry.Changes = changes
	}
	if err := remapRetiredTemplateUpgradeViews(projectID, &merged, viewIDs, viewRevisions); err != nil {
		return plan, err
	}
	unresolved := selectedTemplateUpgradeConflicts(changes)
	plan.entry.Status = "ready"
	if len(unresolved) > 0 {
		plan.entry.Status = "conflicts"
	}
	plan.draft = &projectTemplateUpgradeDraft{
		TemplateID:          template.ID,
		TemplateRevision:    target,
		BaseProjectRevision: revision,
		Contents:            merged,
		Conflicts:           unresolved,
		ViewIDs:             viewIDs,
		ViewBaseRevisions:   viewRevisions,
	}
	if plan.entry.Status == "ready" {
		candidate := ProjectDefinitionDraft{
			ProjectID:           projectID,
			Revision:            currentDraft.Revision + 1,
			BaseProjectRevision: revision,
			Configuration:       merged.definition,
		}
		if err := runtime.NormalizeProjectDefinition(&candidate.Configuration); err != nil {
			return plan, err
		}
		preview := newProjectDefinitionPublishPreview(candidate)
		if _, err := planProjectDefinitionPublicationForUpgrade(ctx, scope, candidate, preview, plan.draft, projectRole); err != nil {
			return plan, err
		}
		if len(preview.Issues) != 0 {
			plan.entry.Status = "blocked"
			for _, issue := range preview.Issues {
				plan.entry.Issues = append(plan.entry.Issues, ConfigurationIssue{Code: issue.Code, Message: issue.Message})
			}
		}
	}
	snapshot, err := merged.snapshot()
	if err != nil {
		return plan, err
	}
	plan.digest, err = projectTemplateUpgradeDigest(struct {
		Entry    ProjectTemplateUpgradeEntry
		Snapshot json.RawMessage
		IDs      map[string]string
		Versions map[string]int64
	}{plan.entry, snapshot, viewIDs, viewRevisions})
	return plan, err
}

func (scope configScope) templateUpgradeCurrentDraft(ctx context.Context) (ProjectDefinitionDraft, bool, error) {
	draft, err := loadProjectDefinitionDraft(ctx, scope.tx, scope.tenant, scope.project)
	if errors.Is(err, sql.ErrNoRows) {
		return draft, false, nil
	}
	if err != nil {
		return draft, false, err
	}
	var published bool
	err = scope.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_config_revisions
		WHERE (tenant_id,project_id,definition_draft_revision)=($1,$2,$3))`, scope.args(draft.Revision)...).Scan(&published)
	return draft, !published, err
}

func readLocalProjectTemplateUpgradeContents(ctx context.Context, runtime ConfigRuntime, scope configScope, revision int64) (projectTemplateContents, map[string]int64, error) {
	definition, err := loadProjectDefinition(ctx, scope.tx, scope.tenant, scope.project, revision)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	definition.Revision = 0
	config, err := readConfig(ctx, runtime, scope.tx, scope.tenant, scope.project, revision)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	views, err := runtime.ReadTemplateUpgradeProjectViews(ctx, scope.tx, scope.tenant, scope.project)
	if err != nil {
		return projectTemplateContents{}, nil, err
	}
	versions := make(map[string]int64, len(views))
	items := make([]ProjectTemplateSharedView, 0, len(views))
	for _, view := range views {
		versions[view.ID] = view.Revision
		input := view.ViewInput
		input.Revision = 0
		items = append(items, ProjectTemplateSharedView{SourceID: view.ID, ViewInput: input})
	}
	return projectTemplateContents{config: config, definition: definition, views: items}, versions, nil
}

func mapProjectTemplateUpgradeContents(runtime ConfigRuntime, contents projectTemplateContents, views, groups map[string]string) (projectTemplateContents, error) {
	snapshot, err := contents.snapshot()
	if err != nil {
		return projectTemplateContents{}, err
	}
	mapped, err := decodeProjectTemplateSnapshot(runtime, snapshot)
	if err != nil {
		return projectTemplateContents{}, err
	}
	remapProjectDefinitionGroups(runtime, &mapped.definition, groups)
	remapTemplateModuleGroups(mapped.config.Modules, groups)
	for i, view := range mapped.views {
		mapped.views[i].SourceID = views[view.SourceID]
	}
	for i, module := range mapped.config.Modules {
		mapped.config.Modules[i].DefaultViewID = views[module.DefaultViewID]
	}
	return mapped, nil
}

func (scope configScope) projectTemplateUpgradeProtected(ctx context.Context, base projectTemplateContents) (map[string]bool, error) {
	typeRows, err := scope.tx.QueryContext(ctx, `SELECT DISTINCT type_id FROM records WHERE (tenant_id,project_id)=($1,$2)`, scope.args()...)
	types, err := querySpaceRows(typeRows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	protected := make(map[string]bool)
	for _, id := range types {
		protected["definition.types/"+id] = true
	}
	type fieldUse struct{ typeID, fieldID string }
	fieldIDs := make([]string, 0, len(base.definition.Fields))
	for _, field := range base.definition.Fields {
		fieldIDs = append(fieldIDs, field.ID)
	}
	fieldRows, err := scope.tx.QueryContext(ctx, `SELECT DISTINCT record.type_id,present.field_id FROM records record
		CROSS JOIN LATERAL jsonb_object_keys(record.attributes) AS present(field_id)
		WHERE (record.tenant_id,record.project_id)=($1,$2) AND present.field_id=ANY($3::text[])`, scope.args(fieldIDs)...)
	fields, err := querySpaceRows(fieldRows, err, func(row scanner) (fieldUse, error) {
		var field fieldUse
		err := row.Scan(&field.typeID, &field.fieldID)
		return field, err
	})
	if err != nil {
		return nil, err
	}
	for _, field := range fields {
		protected["definition.fields/"+field.fieldID] = true
		protected["definition.types/"+field.typeID+"/fieldBindings/"+field.fieldID] = true
	}
	viewRows, err := scope.tx.QueryContext(ctx, `SELECT view_id FROM project_view_member_grants WHERE (tenant_id,project_id)=($1,$2)
		UNION SELECT view_id FROM project_view_group_grants WHERE (tenant_id,project_id)=($1,$2)`, scope.args()...)
	views, err := querySpaceRows(viewRows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	for _, id := range views {
		protected["sharedViews/"+id] = true
	}
	return protected, nil
}

func remapRetiredTemplateUpgradeViews(projectID string, contents *projectTemplateContents,
	viewIDs map[string]string, active map[string]int64,
) error {
	merged := indexBy(contents.views, func(view ProjectTemplateSharedView) string { return view.SourceID })
	replacements := make(map[string]string)
	for source, existing := range viewIDs {
		if active[existing] > 0 || merged[existing].SourceID == "" || strings.HasPrefix(existing, templateUpgradeViewPrefix) {
			continue
		}
		digest, err := projectTemplateUpgradeDigest([]string{projectID, source, existing})
		if err != nil {
			return err
		}
		id := templateUpgradeViewPrefix + digest
		replacements[existing], viewIDs[source] = id, id
	}
	replaceTemplateUpgradeViewIDs(contents, replacements)
	return nil
}

func (upgrade *projectTemplateUpgradeDraft) openNewTemplateUpgradeViews() error {
	ids := make(map[string]string)
	for source, id := range upgrade.ViewIDs {
		if !strings.HasPrefix(id, templateUpgradeViewPrefix) {
			continue
		}
		actual, err := platformid.NewString()
		if err != nil {
			return err
		}
		ids[id], upgrade.ViewIDs[source] = actual, actual
	}
	replaceTemplateUpgradeViewIDs(&upgrade.Contents, ids)
	return nil
}

func replaceTemplateUpgradeViewIDs(contents *projectTemplateContents, ids map[string]string) {
	for i, view := range contents.views {
		if actual := ids[view.SourceID]; actual != "" {
			contents.views[i].SourceID = actual
		}
	}
	for i, module := range contents.config.Modules {
		if actual := ids[module.DefaultViewID]; actual != "" {
			contents.config.Modules[i].DefaultViewID = actual
		}
	}
}

func (s *Service) stageTemplateUpgrade(ctx context.Context, actor Actor, templateID string, target int64,
	selection ProjectTemplateUpgradeSelection, digest string, publish bool,
) (ProjectTemplateUpgradeEntry, error) {
	runtime, err := s.requireConfigRuntime()
	if err != nil {
		return ProjectTemplateUpgradeEntry{}, err
	}
	var entry ProjectTemplateUpgradeEntry
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		template, revision, incoming, err := loadTemplateUpgradeTarget(ctx, runtime, tx, actor, templateID, target)
		if err != nil {
			return err
		}
		plan, err := s.planProjectTemplateUpgrade(ctx, runtime, tx, actor, template, revision, incoming, selection, true)
		entry = plan.entry
		if err != nil {
			return err
		}
		if plan.draft == nil || plan.digest != digest {
			return conflict("stale_template_upgrade_preview", "此项目或其草稿已变化，请为该项目重新预览")
		}
		upgrade := plan.draft
		upgrade.ViewIDs = maps.Clone(upgrade.ViewIDs)
		if err := upgrade.openNewTemplateUpgradeViews(); err != nil {
			return err
		}
		draft := ProjectDefinitionDraft{
			ProjectID:           selection.ProjectID,
			Revision:            plan.entry.DraftRevision + 1,
			BaseProjectRevision: plan.entry.ProjectRevision,
			Configuration:       upgrade.Contents.definition,
		}
		if err := runtime.NormalizeProjectDefinition(&draft.Configuration); err != nil {
			return err
		}
		upgrade.Contents.definition = draft.Configuration
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: selection.ProjectID}
		if err := scope.persistProjectDefinitionDraft(ctx, &draft); err != nil {
			return err
		}
		if err := scope.saveProjectTemplateUpgradeDraft(ctx, draft.Revision, upgrade); err != nil {
			return err
		}
		plan.entry.DraftRevision, plan.entry.Status = draft.Revision, "drafted"
		entry = plan.entry
		if publish && len(upgrade.Conflicts) == 0 {
			config, err := publishStagedProjectTemplateUpgrade(ctx, scope, actor, draft)
			if err != nil {
				return err
			}
			plan.entry.Status, plan.entry.ProjectRevision = "published", config.Revision
			entry = plan.entry
		}
		return nil
	})
	return entry, err
}
