package store_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"ones.local/backend/internal/store"
)

// Many integration tests describe a project's work item types the compact way a project
// configuration presents them: each type with its own fields and workflow. legacyDefinition turns
// that description into the project definition that produces it, so the test exercises the real
// definition publication path.
func legacyDefinition(types []store.Type, relations []store.Relation) (store.SpaceConfiguration, error) {
	definition := store.SpaceConfiguration{Types: []store.SpaceType{}, Fields: []store.SpaceField{}, Roles: []store.SpaceRole{},
		Relations: slices.Clone(relations), Workflows: []store.SpaceWorkflow{}, Forms: []store.SpaceForm{}}
	if definition.Relations == nil {
		definition.Relations = []store.Relation{}
	}
	fields := map[string]store.SpaceField{}
	keys := map[string]string{}
	roles := map[string]bool{}
	addRoles := func(ids []string) {
		for _, id := range ids {
			if !roles[id] {
				roles[id] = true
				definition.Roles = append(definition.Roles, store.SpaceRole{ID: id, Key: id, Name: id, Multiple: true})
			}
		}
	}
	for _, kind := range types {
		spaceType := store.SpaceType{ID: kind.ID, Key: kind.Key, Name: kind.Name, IsTask: kind.IsTask, Disabled: kind.Disabled,
			WorkTimeTracking: kind.WorkTimeTracking, OverallSchedule: kind.OverallSchedule, Visibility: kind.Visibility,
			ReadGroupIDs: kind.ReadGroupIDs, VisibilityRules: kind.VisibilityRules, ActionPolicy: kind.ActionPolicy,
			FieldBindings: []store.SpaceFieldBinding{}, RoleIDs: []string{}, WorkflowIDs: []string{}}
		if spaceType.Key == "" {
			spaceType.Key = kind.ID
		}
		typeRoles := map[string]bool{}
		for _, field := range kind.Fields {
			definitionField := store.SpaceField{ID: field.ID, Key: field.Key, Name: field.Name, HelpText: field.HelpText, HelpLinks: field.HelpLinks,
				Kind: field.Kind, Options: field.Options, Children: field.Children, CompoundLayout: field.CompoundLayout, Formula: field.Formula}
			if definitionField.Key == "" {
				definitionField.Key = field.ID
			}
			if existing, ok := fields[field.ID]; ok {
				if !reflect.DeepEqual(existing, definitionField) {
					return store.SpaceConfiguration{}, fmt.Errorf("field %s has different definitions in different types", field.ID)
				}
			} else {
				if owner, taken := keys[definitionField.Key]; taken && owner != field.ID {
					definitionField.Key = kind.ID + "-" + definitionField.Key
				}
				keys[definitionField.Key] = field.ID
				fields[field.ID] = definitionField
				definition.Fields = append(definition.Fields, definitionField)
			}
			spaceType.FieldBindings = append(spaceType.FieldBindings, store.SpaceFieldBinding{FieldID: field.ID, Required: field.Required,
				ReadRoleIDs: field.ReadRoleIDs, WriteRoleIDs: field.WriteRoleIDs, ReadGroupIDs: field.ReadGroupIDs, WriteGroupIDs: field.WriteGroupIDs})
			for _, id := range append(slices.Clone(field.ReadRoleIDs), field.WriteRoleIDs...) {
				typeRoles[id] = true
			}
		}
		roleIDs := make([]string, 0, len(typeRoles))
		for id := range typeRoles {
			roleIDs = append(roleIDs, id)
		}
		slices.Sort(roleIDs)
		addRoles(roleIDs)
		spaceType.RoleIDs = roleIDs
		if kind.Workflow != nil {
			workflow := store.SpaceWorkflow{ID: kind.ID + "-flow", Key: kind.ID + "-flow", Name: kind.Name + "流程",
				InitialStatusID: kind.Workflow.InitialStatusID, Statuses: slices.Clone(kind.Workflow.Statuses),
				Transitions: make([]store.SpaceWorkflowTransition, 0, len(kind.Workflow.Transitions))}
			for _, edge := range kind.Workflow.Transitions {
				workflow.Transitions = append(workflow.Transitions, store.SpaceWorkflowTransition{From: edge.From, To: edge.To})
			}
			definition.Workflows = append(definition.Workflows, workflow)
			spaceType.WorkflowIDs, spaceType.DefaultWorkflowID = []string{workflow.ID}, workflow.ID
		}
		definition.Types = append(definition.Types, spaceType)
	}
	return definition, nil
}

// legacyDefinitionSteps maps tenant/project to the revision a definition publish produced and the
// revision it started from, when the project content that followed it was rejected. A described
// configuration publishes all or nothing, so the caller still holding the earlier revision is
// current while nothing else has changed the project.
var legacyDefinitionSteps sync.Map

type legacyDefinitionStep struct{ from, to int64 }

// publishLegacyConfig publishes the types and relations of config as the project's definition when
// they changed, then its modules, task templates, automation templates and numbering series as
// project content.
// config.Revision must be the project's current configuration revision.
func publishLegacyConfig(ctx context.Context, repo *store.Store, actor store.Principal, projectID string, config store.ProjectConfig) (store.ProjectConfig, error) {
	current, err := repo.Config(ctx, actor, projectID)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	key := actor.TenantID + "/" + projectID
	if config.Revision != current.Revision {
		step, ok := legacyDefinitionSteps.Load(key)
		if !ok || step.(legacyDefinitionStep) != (legacyDefinitionStep{from: config.Revision, to: current.Revision}) {
			return store.ProjectConfig{}, &store.Error{Code: "stale_config_revision", Message: "stale configuration", Status: 409}
		}
	}
	definition, err := legacyDefinition(config.Types, config.Relations)
	if err != nil {
		return store.ProjectConfig{}, err
	}
	legacyDefinitionSteps.Delete(key)
	published := current
	// Publish the definition only when the described types or relations changed.
	if existing, err := legacyDefinition(current.Types, current.Relations); err != nil || !reflect.DeepEqual(existing, definition) {
		published, err = publishProjectDefinition(ctx, repo, actor, projectID, definition)
		if err != nil {
			return store.ProjectConfig{}, err
		}
	}
	content := projectContent(config)
	if !contentChanges(content.Modules, current.Modules) && !contentChanges(content.TaskTemplates, current.TaskTemplates) &&
		!contentChanges(content.AutomationTemplates, current.AutomationTemplates) &&
		!contentChanges(content.RecordNumberSeries, current.RecordNumberSeries) {
		return published, nil
	}
	content.Revision = published.Revision
	result, err := repo.PublishConfig(ctx, actor, projectID, content)
	if err != nil && published.Revision != current.Revision {
		legacyDefinitionSteps.Store(key, legacyDefinitionStep{from: config.Revision, to: published.Revision})
	}
	return result, err
}

// contentChanges reports whether a supplied project content section differs from the current one.
// An omitted section keeps the current content.
func contentChanges[T any](supplied, current []T) bool {
	if supplied == nil {
		return false
	}
	return len(supplied) != len(current) || (len(supplied) > 0 && !reflect.DeepEqual(supplied, current))
}
