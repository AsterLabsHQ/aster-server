package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
)

type projectTemplateUpgradeState struct {
	Revisions                   map[string]int64
	Excluded                    map[string]bool
	ViewIDs                     map[string]string
	ModuleBase                  []Module
	LegacyViewMappingIncomplete bool
}

func initialProjectTemplateUpgradeState(revision int64, parts *[]string) projectTemplateUpgradeState {
	state := projectTemplateUpgradeState{
		Revisions: map[string]int64{templateUpgradeSpace: revision},
		Excluded:  map[string]bool{},
		ViewIDs:   map[string]string{},
	}
	for _, section := range []string{templatePartModules, templatePartTaskTemplates, templatePartSharedViews, templatePartAutomationTemplates} {
		state.Revisions[section] = revision
		if !includesProjectTemplatePart(parts, section) {
			state.Excluded[section] = true
		}
	}
	return state
}

func recordProjectTemplateUpgradeCreation(ctx context.Context, tx *sql.Tx, actor Principal, project Project, parts *[]string, viewIDs map[string]string, modules []Module) error {
	state := initialProjectTemplateUpgradeState(project.TemplateRevision, parts)
	state.ViewIDs = viewIDs
	state.ModuleBase = modules
	return persistProjectTemplateUpgradeState(ctx, tx, actor.TenantID, project.ID, project.TemplateID, state)
}

func loadProjectTemplateUpgradeState(ctx context.Context, scope projectReleaseScope, templateID string, initialRevision int64, initial projectTemplateContents) (projectTemplateUpgradeState, error) {
	state := projectTemplateUpgradeState{Revisions: make(map[string]int64, len(projectTemplateUpgradeSections))}
	var space, modules, tasks, views, automations int64
	var excluded, viewIDs, moduleBase []byte
	err := scope.tx.QueryRowContext(ctx, `SELECT space_configuration_revision, modules_revision, task_templates_revision,
        shared_views_revision, automation_templates_revision, excluded_sections, view_ids, module_base, legacy_view_mapping_incomplete
        FROM project_template_upgrade_state WHERE tenant_id = $1 AND project_id = $2 AND template_id = $3`,
		scope.tenant, scope.project, templateID).
		Scan(&space, &modules, &tasks, &views, &automations, &excluded, &viewIDs, &moduleBase, &state.LegacyViewMappingIncomplete)
	if errors.Is(err, sql.ErrNoRows) {
		return loadLegacyProjectTemplateUpgradeState(ctx, scope, initialRevision, initial)
	}
	if err != nil {
		return projectTemplateUpgradeState{}, err
	}
	state.Revisions[templateUpgradeSpace] = space
	state.Revisions[templatePartModules] = modules
	state.Revisions[templatePartTaskTemplates] = tasks
	state.Revisions[templatePartSharedViews] = views
	state.Revisions[templatePartAutomationTemplates] = automations
	for _, pair := range []struct {
		body []byte
		into any
	}{{excluded, &state.Excluded}, {viewIDs, &state.ViewIDs}, {moduleBase, &state.ModuleBase}} {
		if err := json.Unmarshal(pair.body, pair.into); err != nil {
			return projectTemplateUpgradeState{}, err
		}
	}
	return state, nil
}

func persistProjectTemplateUpgradeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, templateID string, state projectTemplateUpgradeState) error {
	if state.Excluded == nil {
		state.Excluded = map[string]bool{}
	}
	if state.ViewIDs == nil {
		state.ViewIDs = map[string]string{}
	}
	excluded, err := json.Marshal(state.Excluded)
	if err != nil {
		return err
	}
	viewIDs, err := json.Marshal(state.ViewIDs)
	if err != nil {
		return err
	}
	moduleBase, err := json.Marshal(spaceList(state.ModuleBase))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_template_upgrade_state
        (tenant_id, project_id, template_id, space_configuration_revision, modules_revision, task_templates_revision,
         shared_views_revision, automation_templates_revision, excluded_sections, view_ids, module_base, legacy_view_mapping_incomplete)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
        ON CONFLICT (tenant_id, project_id) DO UPDATE
        SET space_configuration_revision = excluded.space_configuration_revision, modules_revision = excluded.modules_revision,
            task_templates_revision = excluded.task_templates_revision, shared_views_revision = excluded.shared_views_revision,
            automation_templates_revision = excluded.automation_templates_revision,
            excluded_sections = excluded.excluded_sections, view_ids = excluded.view_ids, module_base = excluded.module_base,
            legacy_view_mapping_incomplete = excluded.legacy_view_mapping_incomplete`,
		tenantID, projectID, templateID, state.Revisions[templateUpgradeSpace], state.Revisions[templatePartModules],
		state.Revisions[templatePartTaskTemplates], state.Revisions[templatePartSharedViews], state.Revisions[templatePartAutomationTemplates], string(excluded), string(viewIDs),
		string(moduleBase), state.LegacyViewMappingIncomplete)
	return err
}

func loadLegacyProjectTemplateUpgradeState(ctx context.Context, scope projectReleaseScope, initialRevision int64, initial projectTemplateContents) (projectTemplateUpgradeState, error) {
	var config ProjectConfig
	var snapshot []byte
	if err := scope.tx.QueryRowContext(ctx, `SELECT snapshot FROM project_config_revisions
        WHERE tenant_id = $1 AND project_id = $2 AND revision = 1`, scope.args()...).Scan(&snapshot); err != nil {
		return projectTemplateUpgradeState{}, err
	}
	if err := json.Unmarshal(snapshot, &config); err != nil {
		return projectTemplateUpgradeState{}, err
	}
	var details []byte
	err := scope.tx.QueryRowContext(ctx, `SELECT details FROM audit_events WHERE tenant_id = $1 AND project_id = $2
        AND resource_type = 'project' AND resource_id = $2 AND event_type = 'project.created' AND resource_revision = 1`,
		scope.args()...).Scan(&details)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return projectTemplateUpgradeState{}, err
	}
	var creation struct {
		Parts *[]string `json:"templateParts"`
	}
	if err == nil {
		if err := json.Unmarshal(details, &creation); err != nil {
			return projectTemplateUpgradeState{}, err
		}
	}
	state := initialProjectTemplateUpgradeState(initialRevision, creation.Parts)
	state.ModuleBase = config.Modules
	if state.Excluded[templatePartSharedViews] || len(initial.views) == 0 {
		return state, nil
	}

	initialModules := indexBy(config.Modules, func(module Module) string { return module.ID })
	claimed := make(map[string]bool)
	for _, templateModule := range initial.config.Modules {
		projectViewID := initialModules[templateModule.ID].DefaultViewID
		if templateModule.DefaultViewID == "" || projectViewID == "" {
			continue
		}
		sourceID := templateModule.DefaultViewID
		prior := state.ViewIDs[sourceID]
		if (prior != "" && prior != projectViewID) || (prior == "" && claimed[projectViewID]) {
			state.LegacyViewMappingIncomplete = true
			return state, nil
		}
		state.ViewIDs[sourceID] = projectViewID
		claimed[projectViewID] = true
	}
	missing := slices.DeleteFunc(slices.Clone(initial.views), func(view templateViewSnapshot) bool {
		return state.ViewIDs[view.SourceID] != ""
	})
	if len(missing) == 0 {
		return state, nil
	}
	candidates, err := readLegacyTemplateViewCandidates(ctx, scope)
	if err != nil {
		return projectTemplateUpgradeState{}, err
	}
	for id := range claimed {
		delete(candidates, id)
	}
	state.LegacyViewMappingIncomplete = !reconcileLegacyTemplateViews(state.ViewIDs, missing, candidates)
	return state, nil
}

// Locally created shared views always have a creation audit event. Initial template views
// were inserted without individual events, but a later deletion left an audit tombstone.
func readLegacyTemplateViewCandidates(ctx context.Context, scope projectReleaseScope) (map[string]SavedView, error) {
	views, err := queryRows(ctx, scope.tx, scanView, `SELECT v.id, v.revision, v.settings FROM project_views v
        WHERE v.tenant_id = $1 AND v.project_id = $2 AND v.visibility = 'shared' AND v.deleted_at IS NULL
        AND NOT EXISTS (
            SELECT 1 FROM audit_events created WHERE created.tenant_id = $1 AND created.project_id = $2
            AND created.resource_type = 'project_view' AND created.resource_id = v.id AND created.event_type = 'project.view_created'
        )
        UNION ALL
        SELECT DISTINCT deleted.resource_id, 0, '{"visibility":"shared"}'::jsonb FROM audit_events deleted
        WHERE deleted.tenant_id = $1 AND deleted.project_id = $2 AND deleted.resource_type = 'project_view'
        AND deleted.event_type = 'project.view_deleted'
        AND NOT EXISTS (
            SELECT 1 FROM project_views live WHERE (live.tenant_id,live.project_id,live.id)=($1,$2,deleted.resource_id)
            AND live.deleted_at IS NULL
        )
        AND NOT EXISTS (
            SELECT 1 FROM audit_events created WHERE created.tenant_id = $1 AND created.project_id = $2
            AND created.resource_type = 'project_view' AND created.resource_id = deleted.resource_id AND created.event_type = 'project.view_created'
        )`, scope.args()...)
	if err != nil {
		return nil, err
	}
	return indexBy(views, func(view SavedView) string { return view.ID }), nil
}

func reconcileLegacyTemplateViews(ids map[string]string, missing []templateViewSnapshot, candidates map[string]SavedView) bool {
	// An unchanged view can be matched by its copied initial settings. A revision
	// greater than one, or a deleted view tombstone, has no known initial settings.
	// A count mismatch may indicate incomplete legacy history.
	if len(missing) != len(candidates) {
		return false
	}
	var unresolved []templateViewSnapshot
	for _, source := range missing {
		if source.SourceID == "" {
			return false
		}
		if slices.ContainsFunc(missing, func(other templateViewSnapshot) bool {
			return source.SourceID != other.SourceID && reflect.DeepEqual(source.ViewInput, other.ViewInput)
		}) {
			unresolved = append(unresolved, source)
			continue
		}
		var matching []string
		for id, candidate := range candidates {
			input := candidate.ViewInput
			input.Revision = 0
			if candidate.Revision == 1 && reflect.DeepEqual(source.ViewInput, input) {
				matching = append(matching, id)
			}
		}
		if len(matching) != 1 {
			unresolved = append(unresolved, source)
			continue
		}
		ids[source.SourceID] = matching[0]
		delete(candidates, matching[0])
	}
	if len(unresolved) == 1 && len(candidates) == 1 {
		for id := range candidates {
			ids[unresolved[0].SourceID] = id
		}
		return true
	}
	return len(unresolved) == 0
}
