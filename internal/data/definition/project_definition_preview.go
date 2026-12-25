package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type projectDefinitionPublication struct {
	// invalid is the draft's own validation failure. Other issues are conflicts with the project.
	invalid              error
	previous             definitionbiz.ProjectConfig
	next                 definitionbiz.ProjectConfig
	roleDefaultLimits    map[string]int
	crossSpaceFields     *crossSpaceFieldAdoption
	upgrade              *projectTemplateUpgradeDraft
	upgradePreviousViews []viewsmodel.SavedView
}

func newProjectDefinitionPublishPreview(draft definitionbiz.ProjectDefinitionDraft) *definitionbiz.ProjectDefinitionPublishPreview {
	return &definitionbiz.ProjectDefinitionPublishPreview{
		ProjectID:            draft.ProjectID,
		DraftRevision:        draft.Revision,
		BaseProjectRevision:  draft.BaseProjectRevision,
		RestoredFromRevision: draft.RestoredFromRevision,
		Issues:               []ProjectDefinitionPublishIssue{},
	}
}

func (s *Service) PreviewProjectDefinitionDraft(ctx context.Context, actor definitionbiz.Actor, projectID string,
	input definitionbiz.PreviewProjectDefinitionDraftInput,
) (definitionbiz.ProjectDefinitionPublishPreview, error) {
	if input.Revision < 1 || input.BaseProjectRevision < 1 {
		return definitionbiz.ProjectDefinitionPublishPreview{}, invalid("invalid_revision", "请提供项目配置及待预检草稿的修订号")
	}
	var result definitionbiz.ProjectDefinitionPublishPreview
	err := s.tx.WithTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, func(tx *sql.Tx) error {
		authorization, err := projectAuthorizationContext(tx, actor, projectID, "project_definition.publish")
		if err != nil {
			return err
		}
		current, role, err := manageProjectConfiguration(ctx, authorization.Transaction(), actor, authorization.ProjectID(), true)
		if err != nil {
			return err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		draft, err := scope.requireProjectDefinitionDraft(ctx, current, input.Revision, input.BaseProjectRevision)
		if err != nil {
			return err
		}
		var alreadyPublished bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_config_revisions
			WHERE (tenant_id, project_id, definition_draft_revision) = ($1, $2, $3))`, scope.args(draft.Revision)...).
			Scan(&alreadyPublished); err != nil {
			return err
		}
		if alreadyPublished {
			return staleProjectDefinitionDraft()
		}
		preview := newProjectDefinitionPublishPreview(draft)
		plan, err := scope.planProjectDefinitionPublication(ctx, draft, preview, role)
		if err != nil {
			return err
		}
		if len(preview.Issues) == 0 {
			if err := scope.addWorkflowUpgradeCounts(ctx, actor, role, draft, plan, input.AutoUpgradeUnfinished, preview); err != nil {
				return err
			}
		}
		if err := finalizeProjectDefinitionPreview(preview, actor, draft.Configuration); err != nil {
			return err
		}
		result = *preview
		return nil
	})
	return result, err
}

func (scope configScope) addWorkflowUpgradeCounts(ctx context.Context, actor definitionbiz.Actor, role string,
	draft definitionbiz.ProjectDefinitionDraft, plan projectDefinitionPublication, automatic bool, preview *definitionbiz.ProjectDefinitionPublishPreview,
) error {
	if automatic && preview.TemplateUpgrade != nil {
		return invalid("template_upgrade_workflow_upgrade_separate", "模板升级发布后，请单独升级已有工作项")
	}
	executor, err := scope.service.requireWorkflowUpgrades()
	if err != nil {
		return err
	}
	// Creation and migration validation read both immutable definitions and their
	// SQL projections. Install the candidate in a savepoint so both validators see
	// the same configuration the worker will use, then discard every write.
	if _, err := scope.tx.ExecContext(ctx, "SAVEPOINT workflow_upgrade_preview"); err != nil {
		return err
	}
	publication := definitionPublication{draftRevision: draft.Revision, restoredFrom: draft.RestoredFromRevision}
	countErr := scope.persist(ctx, plan.previous, plan.next, draft.Configuration, publication)
	var counts ProjectWorkflowUpgradeCounts
	if countErr == nil {
		counts, countErr = executor.CountWorkflowUpgrades(ctx, scope.tx, actor, scope.project, role, draft.Configuration, plan.next.Revision)
	}
	_, rollbackErr := scope.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT workflow_upgrade_preview")
	_, releaseErr := scope.tx.ExecContext(ctx, "RELEASE SAVEPOINT workflow_upgrade_preview")
	if err := errors.Join(countErr, rollbackErr, releaseErr); err != nil {
		return err
	}
	preview.WorkflowUpgrade, preview.AutoUpgradeUnfinished = &counts, automatic
	return nil
}

func (scope configScope) requireProjectDefinitionDraft(ctx context.Context, current, draftRevision,
	baseRevision int64,
) (definitionbiz.ProjectDefinitionDraft, error) {
	if current != baseRevision {
		return definitionbiz.ProjectDefinitionDraft{}, staleProjectDefinitionBase()
	}
	draft, err := loadProjectDefinitionDraft(ctx, scope.tx, scope.tenant, scope.project)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (draft.Revision != draftRevision || draft.BaseProjectRevision != current)) {
		return definitionbiz.ProjectDefinitionDraft{}, staleProjectDefinitionDraft()
	}
	return draft, err
}

func finalizeProjectDefinitionPreview(preview *definitionbiz.ProjectDefinitionPublishPreview, actor definitionbiz.Actor, draft definitionbiz.ProjectDefinition) error {
	preview.CanPublish = len(preview.Issues) == 0
	if !preview.CanPublish {
		return nil
	}
	// Bind approval to the administrator, immutable draft input, and displayed impact.
	encoded, err := json.Marshal(struct {
		Tenant, Member string
		Draft          definitionbiz.ProjectDefinition
		Preview        definitionbiz.ProjectDefinitionPublishPreview
		Upgrade        json.RawMessage `json:",omitempty"`
	}{actor.TenantID(), actor.MemberID(), draft, *preview, preview.UpgradeSnapshot})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	preview.PreviewHash = hex.EncodeToString(digest[:])
	return nil
}

func projectDefinitionConfirmation(memberID, previewHash string) string {
	if previewHash == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(memberID + "\x00" + previewHash))
	return hex.EncodeToString(digest[:])
}

func staleProjectDefinitionPreview() error {
	return conflict("stale_project_definition_preview", "项目配置发布影响已变化，请重新预检")
}

func checkProjectDefinitionPreview(preview *definitionbiz.ProjectDefinitionPublishPreview, err error, location TemplatePublicationLocation) error {
	if err == nil {
		return err
	}
	problem, ok := templatePublicationProblem(err)
	if !ok {
		return err
	}
	issue := ProjectDefinitionPublishIssue{Code: problem.Code, Message: problem.Message}
	if location.Section != "" && configIdentifier.MatchString(location.ID) {
		issue.Location = &location
	}
	if slices.ContainsFunc(preview.Issues, func(other ProjectDefinitionPublishIssue) bool {
		if other.Code != issue.Code || other.Message != issue.Message {
			return false
		}
		if other.Location == nil || issue.Location == nil {
			return other.Location == issue.Location
		}
		return *other.Location == *issue.Location
	}) {
		return nil
	}
	if len(preview.Issues) == maxTemplatePublicationIssues {
		preview.IssuesTruncated = true
	} else {
		preview.Issues = append(preview.Issues, issue)
	}
	return nil
}

func (scope configScope) planProjectDefinitionPublication(ctx context.Context, draft definitionbiz.ProjectDefinitionDraft,
	preview *definitionbiz.ProjectDefinitionPublishPreview, projectRole string,
) (projectDefinitionPublication, error) {
	upgrade, err := loadProjectTemplateUpgradeDraft(ctx, scope, draft.Revision)
	if err != nil {
		return projectDefinitionPublication{}, err
	}
	return planProjectDefinitionPublicationForUpgrade(ctx, scope, draft, preview, upgrade, projectRole)
}

func planProjectDefinitionPublicationForUpgrade(ctx context.Context, scope configScope, draft definitionbiz.ProjectDefinitionDraft,
	preview *definitionbiz.ProjectDefinitionPublishPreview, upgrade *projectTemplateUpgradeDraft, projectRole string,
) (projectDefinitionPublication, error) {
	var plan projectDefinitionPublication
	roleDefaults, err := scope.service.requireRoleDefaults()
	if err != nil {
		return plan, err
	}
	if err := checkProjectDefinitionPreview(preview, scope.checkWorkItemTypeReuseClaims(ctx, draft.BaseProjectRevision, draft.Configuration),
		TemplatePublicationLocation{}); err != nil {
		return plan, err
	}
	var spaceID string
	if err := scope.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`,
		scope.args()...).Scan(&spaceID); err != nil {
		return plan, err
	}
	definitionErr := validateProjectPublicationInScope(ctx, scope.tx, scope.tenant, spaceID, draft.Configuration)
	if definitionErr != nil {
		primary, problem := templatePublicationProblem(definitionErr)
		if !problem {
			return plan, definitionErr
		}
		var diagnosticErr error
		if err := configengine.CollectProjectTemplatePublicationIssues(draft.Configuration, spaceGroupLookupTx(ctx, scope.tx, scope.tenant, spaceID),
			func(err error, location TemplatePublicationLocation) {
				if checked := checkProjectDefinitionPreview(preview, err, location); checked != nil && diagnosticErr == nil {
					diagnosticErr = checked
				}
			}); err != nil {
			return plan, err
		}
		if diagnosticErr != nil {
			return plan, diagnosticErr
		}
		if !slices.ContainsFunc(preview.Issues, func(issue ProjectDefinitionPublishIssue) bool {
			return issue.Code == primary.Code && issue.Message == primary.Message
		}) {
			if err := checkProjectDefinitionPreview(preview, definitionErr, TemplatePublicationLocation{}); err != nil {
				return plan, err
			}
		}
	}
	if err := checkProjectDefinitionPreview(preview, scope.checkProjectDefinitionLinkScope(ctx, draft.Configuration), TemplatePublicationLocation{}); err != nil {
		return plan, err
	}
	previous, err := readConfig(ctx, scope.tx, scope.tenant, scope.project, draft.BaseProjectRevision)
	if err != nil {
		return plan, err
	}
	prior, err := loadProjectDefinition(ctx, scope.tx, scope.tenant, scope.project, previous.Revision)
	if err != nil {
		return plan, err
	}
	if definitionErr == nil {
		if err := configengine.RequireProjectViewCriteriaPolicyChange(projectRole, &prior, &draft.Configuration); err != nil {
			return plan, err
		}
	}
	preview.Changes, preview.AffectedTypes, err = projectDefinitionImpact(ctx, scope, prior, draft.Configuration)
	if err != nil || definitionErr != nil {
		plan.invalid = definitionErr
		return plan, err
	}
	revision := previous.Revision + 1
	target := draft.Configuration
	next := configengine.MaterializeProjectDefinition(target)
	next.Revision, next.Modules, next.RecordNumberSeries = revision, previous.Modules, previous.RecordNumberSeries
	next.AutomationTemplates = previous.AutomationTemplates
	tasks := previous.TaskTemplates
	if upgrade != nil {
		if draft.BaseProjectRevision != upgrade.BaseProjectRevision {
			return plan, checkProjectDefinitionPreview(preview, staleProjectTemplateUpgradeDraft(), TemplatePublicationLocation{})
		}
		preview.TemplateUpgrade = projectDefinitionTemplateUpgrade(upgrade)
		preview.UpgradeSnapshot, err = upgrade.Contents.snapshot()
		if err != nil {
			return plan, err
		}
		next.Modules = upgrade.Contents.config.Modules
		next.RecordNumberSeries = upgrade.Contents.config.RecordNumberSeries
		next.AutomationTemplates = upgrade.Contents.config.AutomationTemplates
		tasks = upgrade.Contents.config.TaskTemplates
	}
	next.TaskTemplates, err = configengine.MaterializeTaskTemplateResources(tasks, &draft.Configuration, true)
	if err != nil {
		return plan, checkProjectDefinitionPreview(preview, err, TemplatePublicationLocation{})
	}
	next, err = configengine.NormalizeConfigWithCatalog(next, &draft.Configuration)
	if err != nil {
		if len(next.TaskTemplates) > 0 {
			reported, taskErr := collectProjectTaskTemplatePreviewIssues(next, &draft.Configuration, preview)
			if taskErr != nil {
				return plan, taskErr
			}
			if reported {
				return plan, nil
			}
		}
		return plan, checkProjectDefinitionPreview(preview, err, TemplatePublicationLocation{})
	}
	plan = projectDefinitionPublication{previous: previous, next: next, roleDefaultLimits: roleDefaults.KeyLimits(&target), upgrade: upgrade}
	if upgrade != nil {
		plan.upgradePreviousViews, err = readTemplateUpgradeProjectViewsTx(ctx, scope)
		if err != nil {
			return plan, err
		}
		err = checkTemplateUpgradeViewRevisions(plan.upgradePreviousViews, upgrade.ViewBaseRevisions)
		if err != nil {
			return plan, checkProjectDefinitionPreview(preview, err, TemplatePublicationLocation{})
		}
	}
	plan.crossSpaceFields, err = scope.planCrossSpaceFieldAdoption(ctx, target)
	if err := checkProjectDefinitionPreview(preview, err, TemplatePublicationLocation{}); err != nil {
		return plan, err
	}
	return plan, scope.checkProjectDefinitionPublication(ctx, roleDefaults, plan, &prior, &target, preview)
}

func (scope configScope) checkProjectDefinitionPublication(ctx context.Context, roleDefaults ProjectRoleDefaultCollaborator,
	plan projectDefinitionPublication, prior, target *definitionbiz.ProjectDefinition, preview *definitionbiz.ProjectDefinitionPublishPreview,
) error {
	previous, next := plan.previous, plan.next
	checks := []func() error{
		func() error {
			return scope.checkCompatibility(ctx, previous, next)
		},
	}
	if plan.upgrade != nil {
		checks = append(checks, func() error {
			return scope.checkTemplateUpgradeViews(ctx, previous, next, prior, target,
				plan.upgradePreviousViews, plan.upgrade.Contents.views)
		})
	} else {
		// Keep the regular publication checks and their issue order.
		checks = append(checks,
			func() error {
				return scope.checkModuleDefaultViews(ctx, previous, next, prior, target)
			},
			func() error {
				return scope.checkDefinitionViews(ctx, previous, next, prior, target)
			})
	}
	for _, check := range checks {
		if err := checkProjectDefinitionPreview(preview, check(), TemplatePublicationLocation{}); err != nil {
			return err
		}
	}
	if err := checkProjectTaskTemplatesPreview(next, target, preview); err != nil {
		return err
	}
	if err := checkProjectAutomationTemplatesPreview(next, target, preview); err != nil {
		return err
	}
	if err := scope.checkPublishedAutomationRules(ctx, previous, next, preview); err != nil {
		return err
	}
	return checkProjectDefinitionPreview(preview, roleDefaults.CheckAdoption(ctx, scope.tx, scope.tenant, scope.project, plan.roleDefaultLimits), TemplatePublicationLocation{})
}

func collectProjectTaskTemplatePreviewIssues(next definitionbiz.ProjectConfig, target *definitionbiz.ProjectDefinition,
	preview *definitionbiz.ProjectDefinitionPublishPreview,
) (reported bool, unexpected error) {
	configengine.CollectProjectTaskTemplateIssues(next.TaskTemplates, next.Types, next.Relations, target,
		func(issueErr error, location TemplatePublicationLocation) {
			reported = true
			if checked := checkProjectDefinitionPreview(preview, issueErr, location); checked != nil && unexpected == nil {
				unexpected = checked
			}
		})
	return reported, unexpected
}

func checkProjectTaskTemplatesPreview(next definitionbiz.ProjectConfig, target *definitionbiz.ProjectDefinition,
	preview *definitionbiz.ProjectDefinitionPublishPreview,
) error {
	if err := configengine.ValidateTaskTemplateCreateForms(*target, next.TaskTemplates); err != nil {
		reported, unexpected := collectProjectTaskTemplatePreviewIssues(next, target, preview)
		if unexpected != nil {
			return unexpected
		}
		if !reported {
			return checkProjectDefinitionPreview(preview, err, TemplatePublicationLocation{})
		}
	}
	return nil
}

func fieldUnavailableOptions(field Field) map[string]bool {
	switch field.Kind {
	case "select", "multi_select":
		disabled := configmodel.OptionEffectivelyDisabled(field.Options)
		parents := configmodel.OptionHasChildren(field.Options)
		if len(disabled) == 0 && len(parents) == 0 {
			return nil
		}
		unavailable := make(map[string]bool, len(disabled)+len(parents))
		for id := range disabled {
			unavailable[id] = true
		}
		for id := range parents {
			unavailable[id] = true
		}
		return unavailable
	case workitemmodel.CompoundFieldKind:
		var unavailable map[string]bool
		for _, child := range field.Children {
			if child.Kind != "select" && child.Kind != "multi_select" {
				continue
			}
			for id := range fieldUnavailableOptions(child.AsField()) {
				if unavailable == nil {
					unavailable = make(map[string]bool)
				}
				unavailable[child.ID+"\x00"+id] = true
			}
		}
		return unavailable
	default:
		return nil
	}
}

func hasNewlyUnavailableOptions(previous, next definitionbiz.ProjectConfig) bool {
	prevTypes := indexBy(previous.Types, func(kind Type) string { return kind.ID })
	for _, nextKind := range next.Types {
		prevFields := indexBy(prevTypes[nextKind.ID].Fields, func(field Field) string { return field.ID })
		for _, nextField := range nextKind.Fields {
			nextUnavailable := fieldUnavailableOptions(nextField)
			if len(nextUnavailable) == 0 {
				continue
			}
			prevUnavailable := fieldUnavailableOptions(prevFields[nextField.ID])
			for key := range nextUnavailable {
				if !prevUnavailable[key] {
					return true
				}
			}
		}
	}
	return false
}

func checkProjectAutomationTemplatesPreview(next definitionbiz.ProjectConfig, target *definitionbiz.ProjectDefinition,
	preview *definitionbiz.ProjectDefinitionPublishPreview,
) error {
	if len(next.AutomationTemplates) == 0 {
		return nil
	}
	if err := configengine.NormalizeAutomationTemplates(next.AutomationTemplates); err != nil {
		return checkProjectDefinitionPreview(preview, err, TemplatePublicationLocation{Section: "automationTemplates"})
	}
	kinds := indexBy(next.Types, func(kind Type) string { return kind.ID })
	for _, preset := range next.AutomationTemplates {
		if err := configengine.ValidateAutomationRuleReferences(kinds, target, preset.Trigger, preset.EffectiveConditionMatch(), preset.Conditions, preset.EffectiveActions()); err != nil {
			location := TemplatePublicationLocation{Section: "automationTemplates", ID: preset.ID, Name: preset.Name}
			if checkErr := checkProjectDefinitionPreview(preview, configengine.AutomationTemplateError(preset.ID, err), location); checkErr != nil {
				return checkErr
			}
		}
	}
	return nil
}

// checkPublishedAutomationRules refuses disabling an option or making it a parent
// when an active project automation rule's action would still write that option.
func (scope configScope) checkPublishedAutomationRules(ctx context.Context, previous, next definitionbiz.ProjectConfig,
	preview *definitionbiz.ProjectDefinitionPublishPreview,
) error {
	if !hasNewlyUnavailableOptions(previous, next) {
		return nil
	}
	rows, err := scope.tx.QueryContext(ctx, `SELECT h.id, r.name, r.trigger, r.action, r.actions
		FROM automation_rules h
		JOIN automation_rule_revisions r
		  ON (r.tenant_id, r.project_id, r.rule_id, r.revision) = (h.tenant_id, h.project_id, h.id, h.current_revision)
		WHERE h.tenant_id = $1 AND h.project_id = $2 AND h.deleted_at IS NULL
		ORDER BY h.id`, scope.args()...)
	rules, err := querySpaceRows(rows, err, func(row scanner) (automationmodel.AutomationRule, error) {
		var rule automationmodel.AutomationRule
		var trigger, action, actions []byte
		if err := row.Scan(&rule.ID, &rule.Name, &trigger, &action, &actions); err != nil {
			return automationmodel.AutomationRule{}, err
		}
		if err := json.Unmarshal(trigger, &rule.Trigger); err != nil {
			return automationmodel.AutomationRule{}, err
		}
		if len(action) > 0 {
			if err := json.Unmarshal(action, &rule.Action); err != nil {
				return automationmodel.AutomationRule{}, err
			}
		}
		if len(actions) > 0 {
			if err := json.Unmarshal(actions, &rule.Actions); err != nil {
				return automationmodel.AutomationRule{}, err
			}
		}
		rule.SyncActions()
		return rule, nil
	})
	if err != nil || len(rules) == 0 {
		return err
	}
	kinds := indexBy(next.Types, func(kind Type) string { return kind.ID })
	fieldsByType := make(map[string]map[string]Field, len(next.Types))
	for _, kind := range next.Types {
		fieldsByType[kind.ID] = indexBy(kind.Fields, func(field Field) string { return field.ID })
	}
	for _, rule := range rules {
		location := TemplatePublicationLocation{Section: "automationRules", ID: rule.ID, Name: rule.Name}
		for _, action := range rule.EffectiveActions() {
			var targetTypeID string
			switch action.Kind {
			case "set_fields":
				targetTypeID = rule.Trigger.TypeID
			case "create_record":
				targetTypeID = action.TypeID
			default:
				continue
			}
			if _, ok := kinds[targetTypeID]; !ok {
				continue
			}
			targetFields := fieldsByType[targetTypeID]
			for _, fieldID := range slices.Sorted(maps.Keys(action.Values)) {
				field, ok := targetFields[fieldID]
				if !ok {
					continue
				}
				if err := workitemmodel.ValidateFieldValueOptionAvailability(field, nil, action.Values[fieldID]); err != nil {
					if checkErr := checkProjectDefinitionPreview(preview, err, location); checkErr != nil {
						return checkErr
					}
				}
			}
		}
	}
	return nil
}
