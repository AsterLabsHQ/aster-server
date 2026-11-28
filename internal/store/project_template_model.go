package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SourceID identifies a portable view within the template. Instantiation assigns a new ID.
type ProjectTemplateSharedView = templateViewSnapshot

type ProjectTemplateDraftSummary struct {
	Template
	DraftRevision               int64  `json:"draftRevision"`
	ProjectID                   string `json:"projectId,omitempty"`
	SourceProjectConfigRevision int64  `json:"sourceProjectConfigRevision,omitempty"`
	SpaceAuthored               bool   `json:"spaceAuthored,omitempty"`
}

type ProjectTemplateDraft struct {
	ProjectTemplateDraftSummary
	Configuration      ProjectConfig               `json:"configuration"`
	SpaceConfiguration *SpaceConfiguration         `json:"spaceConfiguration,omitempty"`
	SharedViews        []ProjectTemplateSharedView `json:"sharedViews"`
}

type ProjectTemplateRelease struct {
	Template
	DraftRevision               int64                       `json:"draftRevision,omitempty"`
	PublishedAt                 time.Time                   `json:"publishedAt,omitzero"`
	SourceProjectID             string                      `json:"sourceProjectId,omitempty"`
	SourceProjectConfigRevision int64                       `json:"sourceProjectConfigRevision,omitempty"`
	Configuration               ProjectConfig               `json:"configuration"`
	SpaceConfiguration          *SpaceConfiguration         `json:"spaceConfiguration,omitempty"`
	SharedViews                 []ProjectTemplateSharedView `json:"sharedViews"`
}

type SaveProjectTemplateDraftInput struct {
	DraftRevision        int64                        `json:"draftRevision"`
	Name                 string                       `json:"name"`
	Description          string                       `json:"description,omitempty"`
	ProjectID            string                       `json:"projectId,omitempty"`
	CapturePreviewHash   string                       `json:"capturePreviewHash,omitempty"`
	SpaceReleaseRevision *int64                       `json:"spaceReleaseRevision,omitempty"`
	SpaceConfiguration   *SpaceConfiguration          `json:"spaceConfiguration,omitempty"`
	Modules              *[]Module                    `json:"modules,omitempty"`
	TaskTemplates        *[]TaskTemplate              `json:"taskTemplates,omitempty"`
	SharedViews          *[]ProjectTemplateSharedView `json:"sharedViews,omitempty"`
	AutomationTemplates  *[]AutomationTemplate        `json:"automationTemplates,omitempty"`
	RecordNumberSeries   *[]RecordNumberSeries        `json:"recordNumberSeries,omitempty"`
}

func normalizeProjectTemplateTitle(name, description *string) error {
	*name, *description = strings.TrimSpace(*name), strings.TrimSpace(*description)
	if !configText(*name, 120) || (*description != "" && !configText(*description, 500)) {
		return invalid("invalid_template", "模板名称须为 1 至 120 字，说明最多 500 字")
	}
	return nil
}

type projectTemplateContents struct {
	config                      ProjectConfig
	views                       []ProjectTemplateSharedView
	release                     *SpaceRelease
	independent                 bool
	sourceProjectConfigRevision int64
}

func (contents projectTemplateContents) snapshot() ([]byte, error) {
	if contents.release != nil {
		snapshot := releaseProjectTemplateSnapshot{
			Modules: contents.config.Modules, TaskTemplates: contents.config.TaskTemplates, SharedViews: contents.views,
			AutomationTemplates: contents.config.AutomationTemplates,
			RecordNumberSeries:  contents.config.RecordNumberSeries,
		}
		if contents.independent {
			snapshot.Definition = &contents.release.Configuration
		}
		return json.Marshal(snapshot)
	}
	return json.Marshal(projectTemplateSnapshot{ProjectConfig: contents.config, SharedViews: contents.views})
}

func decodeProjectTemplateSnapshot(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, releaseRevision int64, raw []byte) (projectTemplateContents, error) {
	if spaceID != "" {
		var snapshot releaseProjectTemplateSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			return projectTemplateContents{}, err
		}
		var release SpaceRelease
		independent := releaseRevision == 0
		if independent {
			if snapshot.Definition == nil {
				return projectTemplateContents{}, fmt.Errorf("template definition snapshot missing for space %q", spaceID)
			}
			release.Configuration = *snapshot.Definition
		} else {
			var err error
			release, err = loadScopedSpaceRelease(ctx, tx, tenantID, spaceID, releaseRevision)
			if err != nil {
				return projectTemplateContents{}, err
			}
		}
		config := materializeProjectRelease(release)
		config.Modules, config.TaskTemplates = snapshot.Modules, snapshot.TaskTemplates
		config.AutomationTemplates = snapshot.AutomationTemplates
		config.RecordNumberSeries = snapshot.RecordNumberSeries
		if err := normalizeTemplateViewSnapshots(snapshot.SharedViews); err != nil {
			return projectTemplateContents{}, err
		}
		return projectTemplateContents{config: config, views: snapshot.SharedViews, release: &release, independent: independent}, nil
	}
	var snapshot projectTemplateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return projectTemplateContents{}, err
	}
	snapshot.SpaceReleaseRevision = 0
	if snapshot.Modules == nil {
		snapshot.Modules = defaultModulesForTypes(snapshot.Types)
	}
	if err := normalizeTemplateViewSnapshots(snapshot.SharedViews); err != nil {
		return projectTemplateContents{}, err
	}
	seen := make(map[string]bool, len(snapshot.SharedViews)+len(snapshot.Modules))
	for _, view := range snapshot.SharedViews {
		seen[view.SourceID] = true
	}
	for _, module := range snapshot.Modules {
		seen[module.DefaultViewID] = true
	}
	for i, candidate := 0, 1; i < len(snapshot.SharedViews); i++ {
		if snapshot.SharedViews[i].SourceID != "" {
			continue
		}
		for {
			id := "portable-template-view-" + strconv.Itoa(candidate)
			candidate++
			if !seen[id] {
				snapshot.SharedViews[i].SourceID = id
				seen[id] = true
				break
			}
		}
	}
	return projectTemplateContents{config: snapshot.ProjectConfig, views: snapshot.SharedViews}, nil
}

func (contents *projectTemplateContents) applyDraftEdits(input SaveProjectTemplateDraftInput) error {
	if input.SpaceConfiguration != nil {
		definition := *input.SpaceConfiguration
		definition.Revision = input.DraftRevision + 1
		if err := normalizeSpaceConfiguration(&definition); err != nil {
			return err
		}
		serialized, err := json.Marshal(definition)
		if err != nil {
			return err
		}
		if len(serialized) > maxSpaceConfigurationBytes {
			return invalid("space_configuration_limit", "模板定义草稿超出 1 MiB 上限")
		}
		config := materializeProjectRelease(SpaceRelease{Configuration: definition})
		config.Modules, config.TaskTemplates = contents.config.Modules, contents.config.TaskTemplates
		config.AutomationTemplates = contents.config.AutomationTemplates
		config.RecordNumberSeries = contents.config.RecordNumberSeries
		contents.config, contents.release.Configuration = config, definition
	}
	if input.Modules != nil {
		contents.config.Modules = slices.Clone(*input.Modules)
	}
	if input.TaskTemplates != nil {
		contents.config.TaskTemplates = slices.Clone(*input.TaskTemplates)
		for i := range contents.config.TaskTemplates {
			pack := &contents.config.TaskTemplates[i]
			if err := validateTaskTemplateNodeDependencyShape(*pack); err != nil {
				return err
			}
			if err := normalizeTaskTemplateScheduleRules(pack); err != nil {
				return err
			}
			pack.Items = slices.Clone(pack.Items)
			for j := range pack.Items {
				if nodeID := pack.Items[j].OwnerNodeID; nodeID != "" && !configIdentifier.MatchString(nodeID) {
					return invalidTaskTemplateOwnerNode()
				}
				if err := normalizeTaskTemplateScheduleExclusions(&pack.Items[j]); err != nil {
					return err
				}
			}
			pack.NodeDependencies = normalizeTaskTemplateNodeDependencies(pack.NodeDependencies)
		}
	}
	if input.SharedViews != nil {
		if len(*input.SharedViews) > 160 {
			return invalid("invalid_template_shared_views", "模板最多可编辑 160 个共享视图")
		}
		contents.views = slices.Clone(*input.SharedViews)
		for i := range contents.views {
			view := &contents.views[i]
			if err := normalizeTemplateViewScope(&view.ViewInput); err != nil {
				return err
			}
			if err := templateViewBusinessLineFilter(view.BusinessLineFilter); err != nil {
				return err
			}
			var err error
			view.BusinessLineFilter, err = normalizeBusinessLineFilter(view.BusinessLineFilter)
			if err != nil {
				return err
			}
		}
	}
	if input.AutomationTemplates != nil {
		contents.config.AutomationTemplates = slices.Clone(*input.AutomationTemplates)
		if err := normalizeAutomationTemplates(contents.config.AutomationTemplates); err != nil {
			return err
		}
	}
	if input.RecordNumberSeries != nil {
		var err error
		contents.config.RecordNumberSeries, err = normalizeRecordNumberSeries(*input.RecordNumberSeries, nil)
		if err != nil {
			return err
		}
	}
	if contents.independent {
		// As with space drafts, structural editing can temporarily leave references
		// unresolved. The release command validates the complete definition graph.
		contents.release.Configuration.Revision = input.DraftRevision + 1
		var err error
		contents.config.TaskTemplates, err = materializeTaskTemplateResources(contents.config.TaskTemplates, &contents.release.Configuration, false)
		return err
	}
	return contents.validate()
}

func (contents *projectTemplateContents) validate() error {
	var definition *SpaceConfiguration
	if contents.release != nil {
		definition = &contents.release.Configuration
	}
	templates, err := materializeTaskTemplateResources(contents.config.TaskTemplates, definition, true)
	if err != nil {
		return err
	}
	contents.config.TaskTemplates = templates
	config, err := normalizeConfigWithCatalog(contents.config, contents.independent || contents.config.managedDefinitions(), definition)
	if err != nil {
		return err
	}
	contents.config = config
	if contents.release != nil {
		if err := validateTaskTemplateCreateForms(contents.release.Configuration, config.TaskTemplates); err != nil {
			return err
		}
	}
	catalog := viewCatalog{types: indexBy(config.Types, func(kind Type) string { return kind.ID }), workflowStatuses: viewWorkflowStatuses(contents.release)}
	views := make(map[string]ViewInput, len(contents.views))
	for i := range contents.views {
		view := &contents.views[i]
		if err := validateProjectTemplateView(view, catalog, views); err != nil {
			return err
		}
	}
	for _, module := range config.Modules {
		if err := validateProjectTemplateDefaultView(module, views); err != nil {
			return err
		}
	}
	return nil
}

func validateProjectTemplateView(view *ProjectTemplateSharedView, catalog viewCatalog, views map[string]ViewInput) error {
	if _, duplicate := views[view.SourceID]; duplicate || !configIdentifier.MatchString(view.SourceID) || view.Visibility != "shared" || view.Revision != 0 {
		return invalid("invalid_template_shared_view", "模板视图须有唯一标识，为共享视图且不绑定来源版本")
	}
	if err := normalizeTemplateViewScope(&view.ViewInput); err != nil {
		return err
	}
	if err := normalizeView(&view.ViewInput); err != nil {
		return err
	}
	if err := validateTemplateViewPortability(view.ViewInput, catalog); err != nil {
		return err
	}
	if err := catalog.validate(view.ViewInput); err != nil {
		return err
	}
	views[view.SourceID] = view.ViewInput
	return nil
}

func validateProjectTemplateDefaultView(module Module, views map[string]ViewInput) error {
	if module.DefaultViewID != "" && views[module.DefaultViewID].TypeID != module.TypeID {
		return invalid("invalid_module_default_view", "模板模块的默认视图须为模板内同类型的共享视图")
	}
	return nil
}

func (contents *projectTemplateContents) validateForPublication(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) error {
	if contents.independent {
		if err := validateSpacePublicationInScope(ctx, tx, tenantID, spaceID, contents.release.Configuration); err != nil {
			return err
		}
	}
	if err := contents.validate(); err != nil {
		return err
	}
	if err := contents.validateAutomationPresets(); err != nil {
		return err
	}
	return validateModuleVisibilityGroups(ctx, tx, tenantID, spaceID, contents.config.Modules)
}

func (contents *projectTemplateContents) validateAutomationPresets() error {
	var definition *SpaceConfiguration
	if contents.release != nil {
		definition = &contents.release.Configuration
	}
	return validateAutomationTemplates(contents.config.AutomationTemplates, contents.config.Types, definition)
}

func (contents projectTemplateContents) preview(includeRestricted bool) (ProjectConfig, *SpaceConfiguration, []ProjectTemplateSharedView) {
	// A preview shows the configuration a new project would start with.
	contents.config.Revision = 1
	if contents.config.Types == nil {
		contents.config.Types = []Type{}
	}
	if contents.config.Modules == nil {
		contents.config.Modules = []Module{}
	}
	if contents.config.Relations == nil {
		contents.config.Relations = []Relation{}
	}
	if contents.views == nil {
		contents.views = []ProjectTemplateSharedView{}
	}
	if !includeRestricted {
		contents.views = redactRestrictedTemplateViews(contents.views, &contents.config, contents.release)
	}
	var spaceConfig *SpaceConfiguration
	if contents.release != nil {
		release := contents.release
		if !includeRestricted {
			projected := *release
			redactRestrictedDefinitionData(&projected)
			release = &projected
		}
		spaceConfig = &release.Configuration
	}
	if !includeRestricted {
		contents.config.Types = slices.Clone(contents.config.Types)
		restricted := make(map[string]map[string]bool, len(contents.config.Types))
		for i := range contents.config.Types {
			kind := &contents.config.Types[i]
			kind.VisibilityRules = nil
			kind.Fields = redactFieldFormulaExpressions(kind.Fields)
			fields := make(map[string]bool)
			for _, field := range kind.Fields {
				fields[field.ID] = len(field.ReadRoleIDs) > 0 || len(field.ReadGroupIDs) > 0
			}
			restricted[kind.ID] = fields
		}
		contents.config.TaskTemplates = slices.Clone(contents.config.TaskTemplates)
		for i := range contents.config.TaskTemplates {
			template := &contents.config.TaskTemplates[i]
			if condition := template.CreateCondition; condition != nil && restricted[template.ParentTypeID][condition.FieldID] {
				template.CreateCondition = nil
			}
			template.Items = slices.Clone(template.Items)
			for j := range template.Items {
				item := &template.Items[j]
				item.ResourceID = ""
				item.Values = maps.Clone(item.Values)
				for id := range item.Values {
					if restricted[item.TypeID][id] {
						delete(item.Values, id)
					}
				}
			}
		}
	}
	return contents.config, spaceConfig, contents.views
}

func (preview *ProjectTemplateRelease) filterGroupRestrictedTypes(groups []string) {
	config := &preview.Configuration
	visibleTypes := filterReleaseItems(config.Types, func(kind Type) bool {
		return len(kind.ReadGroupIDs) == 0 || matchesGroupIDs(groups, kind.ReadGroupIDs)
	})
	if len(visibleTypes) == len(config.Types) {
		return
	}
	config.Types = visibleTypes
	types := indexBy(visibleTypes, func(kind Type) string { return kind.ID })
	config.Modules = keepModulesForTypes(config.Modules, visibleTypes)
	config.Relations = filterReleaseItems(config.Relations, func(relation Relation) bool {
		return types[relation.SourceTypeID].ID != "" && types[relation.TargetTypeID].ID != ""
	})
	config.TaskTemplates = filterReleaseItems(config.TaskTemplates, func(template TaskTemplate) bool {
		return types[template.ParentTypeID].ID != "" && !slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool {
			return types[item.TypeID].ID == ""
		})
	})
	if len(config.RecordNumberSeries) != 0 {
		visibleSeries := make([]RecordNumberSeries, 0, len(config.RecordNumberSeries))
		for _, series := range config.RecordNumberSeries {
			series.TypeIDs = filterReleaseItems(series.TypeIDs, func(typeID string) bool { return types[typeID].ID != "" })
			if len(series.TypeIDs) != 0 {
				visibleSeries = append(visibleSeries, series)
			}
		}
		config.RecordNumberSeries = visibleSeries
	}
	preview.SharedViews = filterReleaseItems(preview.SharedViews, func(view ProjectTemplateSharedView) bool {
		return view.TypeID == "" || types[view.TypeID].ID != ""
	})
	if preview.SpaceConfiguration != nil {
		release := projectRuntimeRelease(&SpaceRelease{Configuration: *preview.SpaceConfiguration}, config.Types)
		preview.SpaceConfiguration = &release.Configuration
	}
}
