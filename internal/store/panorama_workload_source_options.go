package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
)

type PanoramaWorkloadSourceOptions struct {
	ProjectID      string                         `json:"projectId"`
	ProjectName    string                         `json:"projectName"`
	ConfigRevision int64                          `json:"configRevision"`
	Types          []PanoramaWorkloadSourceOption `json:"types"`
}

type PanoramaWorkloadSourceOption struct {
	TypeID                 string                       `json:"typeId"`
	Name                   string                       `json:"name"`
	ScheduleKinds          []string                     `json:"scheduleKinds"`
	TeamWorkloadConfigured bool                         `json:"teamWorkloadConfigured"`
	Nodes                  []PanoramaWorkloadSourceNode `json:"nodes"`
}

type PanoramaWorkloadSourceNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Store) PanoramaWorkloadSourceOptions(ctx context.Context, actor Principal, projectID string) (PanoramaWorkloadSourceOptions, error) {
	if actor.IsApplication() {
		return PanoramaWorkloadSourceOptions{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaWorkloadSourceOptions{}, err
	}
	defer tx.Rollback()
	project, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
	if err != nil {
		return PanoramaWorkloadSourceOptions{}, err
	}
	result := PanoramaWorkloadSourceOptions{
		ProjectID: project.ID, ProjectName: project.Name, ConfigRevision: revision, Types: []PanoramaWorkloadSourceOption{},
	}
	if revision == 0 {
		return result, tx.Commit()
	}
	types, err := loadProjectTypes(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return PanoramaWorkloadSourceOptions{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return PanoramaWorkloadSourceOptions{}, err
	}
	admin := role == "admin"
	var groups []string
	if !admin {
		groups, err = activePermissionGroupIDs(ctx, tx, actor, permissionGroupScope{projectID: projectID})
		if err != nil {
			return PanoramaWorkloadSourceOptions{}, err
		}
	}
	result.Types = projectPanoramaWorkloadSourceOptions(types, &definition, admin, groups)
	return result, tx.Commit()
}

func projectPanoramaWorkloadSourceOptions(types []Type, definition *ProjectDefinition, admin bool, groups []string) []PanoramaWorkloadSourceOption {
	var definitions map[string]ProjectWorkItemType
	var workflows map[string]ProjectWorkflow
	if definition != nil {
		definitions = indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
		workflows = indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	}
	options := make([]PanoramaWorkloadSourceOption, 0, len(types))
	for _, kind := range types {
		if kind.Disabled || (!admin && (kind.Visibility == participantsRecordVisibility ||
			len(kind.ReadGroupIDs) != 0 && !matchesGroupIDs(groups, kind.ReadGroupIDs))) {
			continue
		}
		nodes, hasNodeSchedule := panoramaWorkloadSourceNodes(definitions[kind.ID], workflows, admin)
		option := PanoramaWorkloadSourceOption{TypeID: kind.ID, Name: kind.Name, Nodes: nodes, ScheduleKinds: make([]string, 0, 3),
			TeamWorkloadConfigured: kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil}
		if hasNodeSchedule {
			option.ScheduleKinds = append(option.ScheduleKinds, "node")
		}
		if schedule := kind.OverallSchedule; schedule != nil && len(schedule.RoleIDs) != 0 {
			fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
			readable := formulaReadability(fields, func(id string) bool {
				field := fields[id]
				return admin || !field.hasReadRestrictions() || matchesGroupIDs(groups, field.ReadGroupIDs)
			})
			if readable(schedule.DateRangeFieldID) && readable(schedule.EstimateFieldID) {
				option.ScheduleKinds = append(option.ScheduleKinds, "overall")
			}
		}
		if kind.IsTask {
			option.ScheduleKinds = append(option.ScheduleKinds, "task")
		}
		options = append(options, option)
	}
	return options
}

func panoramaWorkloadSourceNodes(kind ProjectWorkItemType, workflows map[string]ProjectWorkflow, admin bool) ([]PanoramaWorkloadSourceNode, bool) {
	byID := make(map[string]PanoramaWorkloadSourceNode)
	hasNodeSchedule := false
	for _, workflowID := range kind.WorkflowIDs {
		flow := workflows[workflowID].NodeFlow
		if flow == nil {
			continue
		}
		for _, node := range flow.Nodes {
			if !recordNodeSupportsPersonalPlan(node) {
				continue
			}
			hasNodeSchedule = true
			if node.Restricted && !admin {
				continue
			}
			if _, exists := byID[node.ID]; !exists || workflowID == kind.DefaultWorkflowID {
				byID[node.ID] = PanoramaWorkloadSourceNode{ID: node.ID, Name: node.Name}
			}
		}
	}
	nodes := make([]PanoramaWorkloadSourceNode, 0, len(byID))
	for _, node := range byID {
		nodes = append(nodes, node)
	}
	slices.SortFunc(nodes, func(a, b PanoramaWorkloadSourceNode) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return nodes, hasNodeSchedule
}
