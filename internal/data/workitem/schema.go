package workitem

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// ProjectRecordSchema returns the caller-visible work-item types, fields,
// workflows, and relations for a published project.
func (s *Service) ProjectRecordSchema(ctx context.Context, actor workitembiz.Actor, projectID string) (workitembiz.ProjectRecordSchema, error) {
	var result workitembiz.ProjectRecordSchema
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		types, err := loadProjectTypes(ctx, tx, actor.TenantID(), projectID)
		if err != nil {
			return err
		}
		relRows, err := tx.QueryContext(ctx, `SELECT `+relationColumns+
			` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, actor.TenantID(), projectID)
		relations, err := scanRows(relRows, err, scanRelation)
		if err != nil {
			return err
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		var groups []string
		if !admin {
			groups, err = activePermissionGroupIDs(ctx, tx, actor, projectID, "")
			if err != nil {
				return err
			}
		}
		result = projectRecordSchema(revision, types, relations, &definition, admin, groups)
		return nil
	})
	return result, err
}

func projectRecordSchema(revision int64, types []configmodel.Type, relations []configmodel.Relation, definition *configmodel.ProjectDefinition, admin bool, groups []string) workitembiz.ProjectRecordSchema {
	var projectTypes map[string]configmodel.ProjectWorkItemType
	var workflows map[string]configmodel.ProjectWorkflow
	if definition != nil {
		projectTypes = indexBy(definition.Types, func(kind configmodel.ProjectWorkItemType) string { return kind.ID })
		workflows = indexBy(definition.Workflows, func(workflow configmodel.ProjectWorkflow) string { return workflow.ID })
	}
	result := workitembiz.ProjectRecordSchema{
		ConfigRevision: revision,
		Types:          make([]RecordSchemaType, 0, len(types)),
		Relations:      make([]configmodel.Relation, 0, len(relations)),
	}
	visibleFields := make(map[string]map[string]bool, len(types))
	for _, kind := range types {
		if !admin && (kind.Visibility == participantsRecordVisibility || len(kind.ReadGroupIDs) != 0 && !matchesGroupIDs(groups, kind.ReadGroupIDs)) {
			continue
		}
		projected := RecordSchemaType{
			ID: kind.ID, Key: kind.Key, Name: kind.Name, IsTask: kind.IsTask, Disabled: kind.Disabled,
			WorkTimeTracking: kind.WorkTimeTracking, Visibility: "project", Fields: make([]configmodel.Field, 0, len(kind.Fields)),
		}
		if kind.Visibility == participantsRecordVisibility {
			projected.Visibility = participantsRecordVisibility
		}
		readable := make(map[string]bool, len(kind.Fields))
		fields := indexBy(kind.Fields, func(field configmodel.Field) string { return field.ID })
		canRead := func(id string) bool {
			field := fields[id]
			return admin || !field.HasReadRestrictions() || matchesGroupIDs(groups, field.ReadGroupIDs)
		}
		canReadFormula := formulaReadability(fields, canRead)
		for _, field := range kind.Fields {
			if !canReadFormula(field.ID) {
				continue
			}
			projected.Fields = append(projected.Fields, configmodel.Field{
				ID: field.ID, Key: field.Key, Name: field.Name,
				HelpText: field.HelpText, HelpLinks: field.HelpLinks, Kind: field.Kind, Required: field.Required, Options: field.Options,
				Children: field.Children, CompoundLayout: field.CompoundLayout,
				Formula: field.Formula,
			})
			if !field.HasReadRestrictions() && field.Kind != formulaFieldKind {
				projected.PublicFilterFieldIDs = append(projected.PublicFilterFieldIDs, field.ID)
			}
			readable[field.ID] = true
		}
		projectType := projectTypes[kind.ID]
		if schedule := kind.OverallSchedule; schedule != nil && readable[schedule.DateRangeFieldID] && readable[schedule.EstimateFieldID] {
			projected.OverallSchedule = cloneWorkItemOverallSchedule(schedule)
		}
		if len(projectType.TerminationReasons) > 0 {
			projected.TerminationReasons = slices.Clone(projectType.TerminationReasons)
		}
		projected.Workflows, projected.DefaultWorkflowID = recordSchemaWorkflows(kind.Workflow, projectType, workflows)
		projected.WorkflowSelectionRules = visibleWorkflowSelectionRules(projectType.WorkflowSelectionRules, readable)
		visibleFields[kind.ID] = readable
		result.Types = append(result.Types, projected)
	}
	visibleRelations := make(map[string]bool, len(relations))
	for _, relation := range relations {
		target := visibleFields[relation.TargetTypeID]
		if visibleFields[relation.SourceTypeID] != nil && target != nil && (relation.TargetFieldID == "" || target[relation.TargetFieldID]) {
			result.Relations = append(result.Relations, relation)
			visibleRelations[relation.ID] = true
		}
	}
	for i := range result.Types {
		projectType := projectTypes[result.Types[i].ID]
		if projectType.Sprint == nil {
			continue
		}
		ids := make([]string, 0, len(projectType.Sprint.ItemRelationIDs))
		for _, id := range projectType.Sprint.ItemRelationIDs {
			if visibleRelations[id] {
				ids = append(ids, id)
			}
		}
		result.Types[i].Sprint = &configmodel.SprintSettings{ItemRelationIDs: ids}
	}
	return result
}

func cloneWorkItemOverallSchedule(value *configmodel.WorkItemOverallSchedule) *configmodel.WorkItemOverallSchedule {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func visibleWorkflowSelectionRules(rules []configmodel.WorkflowSelectionRule, readable map[string]bool) []configmodel.WorkflowSelectionRule {
	if readable == nil {
		return rules
	}
	var visible []configmodel.WorkflowSelectionRule
	for _, rule := range rules {
		if !slices.ContainsFunc(rule.Conditions, func(condition configmodel.ProjectFormCondition) bool { return !readable[condition.FieldID] }) {
			visible = append(visible, rule)
		}
	}
	return visible
}

func matchesGroupIDs(active, required []string) bool {
	return slices.ContainsFunc(required, func(id string) bool { return slices.Contains(active, id) })
}

func recordSchemaWorkflows(fallback *configmodel.Workflow, kind configmodel.ProjectWorkItemType, workflows map[string]configmodel.ProjectWorkflow) ([]RecordSchemaWorkflow, string) {
	definitions := make([]RecordSchemaWorkflow, 0, len(kind.WorkflowIDs))
	var defaultID string
	for _, id := range kind.WorkflowIDs {
		workflow, exists := workflows[id]
		if !exists {
			continue
		}
		definitions = append(definitions, RecordSchemaWorkflow{
			ID: id, Name: workflow.Name,
			InitialStatusID: workflow.InitialStatusID, Statuses: sliceOrEmpty(workflow.Statuses),
		})
		if id == kind.DefaultWorkflowID {
			defaultID = id
		}
	}
	if len(definitions) == 0 {
		if fallback == nil {
			fallback = defaultWorkflow()
		}
		definitions = append(definitions, RecordSchemaWorkflow{
			InitialStatusID: fallback.InitialStatusID, Statuses: sliceOrEmpty(fallback.Statuses),
		})
	}
	return definitions, defaultID
}
