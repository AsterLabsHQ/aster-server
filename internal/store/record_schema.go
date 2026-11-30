package store

import (
	"context"
	"database/sql"
	"slices"
)

type ProjectRecordSchema struct {
	ConfigRevision int64              `json:"configRevision"`
	Types          []RecordSchemaType `json:"types"`
	Relations      []Relation         `json:"relations"`
}

type RecordSchemaType struct {
	ID                     string                   `json:"id"`
	Key                    string                   `json:"key"`
	Name                   string                   `json:"name"`
	IsTask                 bool                     `json:"isTask"`
	Disabled               bool                     `json:"disabled,omitempty"`
	WorkTimeTracking       string                   `json:"workTimeTracking,omitempty"`
	OverallSchedule        *WorkItemOverallSchedule `json:"overallSchedule,omitempty"`
	Visibility             string                   `json:"visibility"`
	Fields                 []Field                  `json:"fields"`
	PublicFilterFieldIDs   []string                 `json:"publicFilterFieldIds,omitempty"`
	Workflows              []RecordSchemaWorkflow   `json:"workflows"`
	DefaultWorkflowID      string                   `json:"defaultWorkflowId,omitempty"`
	WorkflowSelectionRules []WorkflowSelectionRule  `json:"workflowSelectionRules,omitempty"`
}

type RecordSchemaWorkflow struct {
	ID              string           `json:"id,omitempty"`
	Name            string           `json:"name,omitempty"`
	InitialStatusID string           `json:"initialStatusId"`
	Statuses        []WorkflowStatus `json:"statuses"`
}

func (s *Store) ProjectRecordSchema(ctx context.Context, actor Principal, projectID string) (ProjectRecordSchema, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectRecordSchema{}, err
	}
	defer tx.Rollback()
	revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return ProjectRecordSchema{}, err
	}
	types, err := loadProjectTypes(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return ProjectRecordSchema{}, err
	}
	relations, err := queryRows(ctx, tx, scanRelation, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, actor.TenantID, projectID)
	if err != nil {
		return ProjectRecordSchema{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return ProjectRecordSchema{}, err
	}
	var groups []string
	if !admin {
		groups, err = activePermissionGroupIDs(ctx, tx, actor, permissionGroupScope{projectID: projectID})
		if err != nil {
			return ProjectRecordSchema{}, err
		}
	}
	result := projectRecordSchema(revision, types, relations, &definition, admin, groups)
	return result, tx.Commit()
}

func projectRecordSchema(revision int64, types []Type, relations []Relation, definition *ProjectDefinition, admin bool, groups []string) ProjectRecordSchema {
	var projectTypes map[string]ProjectWorkItemType
	var workflows map[string]ProjectWorkflow
	if definition != nil {
		projectTypes = indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
		workflows = indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	}
	result := ProjectRecordSchema{ConfigRevision: revision,
		Types: make([]RecordSchemaType, 0, len(types)), Relations: make([]Relation, 0, len(relations))}
	visibleFields := make(map[string]map[string]bool, len(types))
	for _, kind := range types {
		if !admin && (kind.Visibility == participantsRecordVisibility || len(kind.ReadGroupIDs) != 0 && !matchesGroupIDs(groups, kind.ReadGroupIDs)) {
			continue
		}
		definition := RecordSchemaType{ID: kind.ID, Key: kind.Key, Name: kind.Name, IsTask: kind.IsTask, Disabled: kind.Disabled,
			WorkTimeTracking: kind.WorkTimeTracking, Visibility: "project", Fields: make([]Field, 0, len(kind.Fields))}
		if kind.Visibility == participantsRecordVisibility {
			definition.Visibility = participantsRecordVisibility
		}
		readable := make(map[string]bool, len(kind.Fields))
		fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
		canRead := func(id string) bool {
			field := fields[id]
			return admin || !field.hasReadRestrictions() || matchesGroupIDs(groups, field.ReadGroupIDs)
		}
		canReadFormula := formulaReadability(fields, canRead)
		for _, field := range kind.Fields {
			if !canReadFormula(field.ID) {
				continue
			}
			definition.Fields = append(definition.Fields, Field{ID: field.ID, Key: field.Key, Name: field.Name,
				HelpText: field.HelpText, HelpLinks: field.HelpLinks, Kind: field.Kind, Required: field.Required, Options: field.Options,
				Children: field.Children, CompoundLayout: field.CompoundLayout,
				Formula: field.Formula})
			if !field.hasReadRestrictions() && field.Kind != formulaFieldKind {
				definition.PublicFilterFieldIDs = append(definition.PublicFilterFieldIDs, field.ID)
			}
			readable[field.ID] = true
		}
		projectType := projectTypes[kind.ID]
		if schedule := kind.OverallSchedule; schedule != nil && readable[schedule.DateRangeFieldID] && readable[schedule.EstimateFieldID] {
			definition.OverallSchedule = cloneWorkItemOverallSchedule(schedule)
		}
		definition.Workflows, definition.DefaultWorkflowID = recordSchemaWorkflows(kind.Workflow, projectType, workflows)
		definition.WorkflowSelectionRules = visibleWorkflowSelectionRules(projectType.WorkflowSelectionRules, readable)
		visibleFields[kind.ID] = readable
		result.Types = append(result.Types, definition)
	}
	for _, relation := range relations {
		target := visibleFields[relation.TargetTypeID]
		if visibleFields[relation.SourceTypeID] != nil && target != nil && (relation.TargetFieldID == "" || target[relation.TargetFieldID]) {
			result.Relations = append(result.Relations, relation)
		}
	}
	return result
}

func visibleWorkflowSelectionRules(rules []WorkflowSelectionRule, readable map[string]bool) []WorkflowSelectionRule {
	if readable == nil {
		return rules
	}
	var visible []WorkflowSelectionRule
	for _, rule := range rules {
		if !slices.ContainsFunc(rule.Conditions, func(condition ProjectFormCondition) bool { return !readable[condition.FieldID] }) {
			visible = append(visible, rule)
		}
	}
	return visible
}

func matchesGroupIDs(active, required []string) bool {
	return slices.ContainsFunc(required, func(id string) bool { return slices.Contains(active, id) })
}

func recordSchemaWorkflows(fallback *Workflow, kind ProjectWorkItemType, workflows map[string]ProjectWorkflow) ([]RecordSchemaWorkflow, string) {
	definitions := make([]RecordSchemaWorkflow, 0, len(kind.WorkflowIDs))
	var defaultID string
	for _, id := range kind.WorkflowIDs {
		workflow, exists := workflows[id]
		if !exists {
			continue
		}
		definitions = append(definitions, RecordSchemaWorkflow{ID: id, Name: workflow.Name,
			InitialStatusID: workflow.InitialStatusID, Statuses: sliceOrEmpty(workflow.Statuses)})
		if id == kind.DefaultWorkflowID {
			defaultID = id
		}
	}
	if len(definitions) == 0 {
		if fallback == nil {
			fallback = defaultWorkflow()
		}
		definitions = append(definitions, RecordSchemaWorkflow{InitialStatusID: fallback.InitialStatusID, Statuses: sliceOrEmpty(fallback.Statuses)})
	}
	return definitions, defaultID
}
