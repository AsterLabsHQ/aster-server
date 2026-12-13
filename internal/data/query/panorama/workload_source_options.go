package panorama

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
)

// PanoramaWorkloadSourceOptions describes the workload-capable work item types and nodes in a project.
func (s *Service) PanoramaWorkloadSourceOptions(ctx context.Context, subject authz.Subject, projectID string) (panoramaquery.WorkloadSourceOptions, error) {
	if err := requireMemberSubject(subject, errs.Concealed("project_not_found", "项目不存在或无法访问")); err != nil {
		return panoramaquery.WorkloadSourceOptions{}, err
	}
	var result panoramaquery.WorkloadSourceOptions
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		project, revision, role, err := projectRoleAccess(ctx, tx, subject, projectID)
		if err != nil {
			return err
		}
		options := panoramaquery.WorkloadSourceOptions{
			ProjectID: project.ID, ProjectName: project.Name, ConfigRevision: revision, Types: []panoramaquery.WorkloadSourceOption{},
		}
		if revision == 0 {
			result = options
			return nil
		}
		types, err := loadProjectTypes(ctx, tx, subject.TenantID(), projectID)
		if err != nil {
			return err
		}
		definition, err := loadProjectDefinition(ctx, tx, subject.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		admin := role == "admin"
		var groups []string
		if !admin {
			groups, err = activePermissionGroupIDs(ctx, tx, subject, projectID)
			if err != nil {
				return err
			}
		}
		options.Types = projectPanoramaWorkloadSourceOptions(types, &definition, admin, groups)
		result = options
		return nil
	})
	return result, err
}

func projectPanoramaWorkloadSourceOptions(types []entityTypeDef, definition *projectDefinition, admin bool, groups []string) []panoramaquery.WorkloadSourceOption {
	var definitions map[string]projectWorkItemTypeDef
	var workflows map[string]projectWorkflowDef
	if definition != nil {
		definitions = indexBy(definition.Types, func(kind projectWorkItemTypeDef) string { return kind.ID })
		workflows = indexBy(definition.Workflows, func(workflow projectWorkflowDef) string { return workflow.ID })
	}
	options := make([]panoramaquery.WorkloadSourceOption, 0, len(types))
	for _, kind := range types {
		if kind.Disabled || (!admin && (kind.Visibility == panoramaquery.ParticipantsRecordVisibility ||
			len(kind.ReadGroupIDs) != 0 && !matchesGroupIDs(groups, kind.ReadGroupIDs))) {
			continue
		}
		nodes, hasNodeSchedule := panoramaWorkloadSourceNodes(definitions[kind.ID], workflows, admin)
		option := panoramaquery.WorkloadSourceOption{
			TypeID:                 kind.ID,
			Name:                   kind.Name,
			Nodes:                  nodes,
			ScheduleKinds:          make([]string, 0, 3),
			TeamWorkloadConfigured: kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
		}
		if hasNodeSchedule {
			option.ScheduleKinds = append(option.ScheduleKinds, "node")
		}
		if schedule := kind.OverallSchedule; schedule != nil && len(schedule.RoleIDs) != 0 {
			fields := indexBy(kind.Fields, func(field fieldDef) string { return field.ID })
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

func panoramaWorkloadSourceNodes(kind projectWorkItemTypeDef, workflows map[string]projectWorkflowDef, admin bool) ([]panoramaquery.WorkloadSourceNode, bool) {
	byID := make(map[string]panoramaquery.WorkloadSourceNode)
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
				byID[node.ID] = panoramaquery.WorkloadSourceNode{ID: node.ID, Name: node.Name}
			}
		}
	}
	nodes := make([]panoramaquery.WorkloadSourceNode, 0, len(byID))
	for _, node := range byID {
		nodes = append(nodes, node)
	}
	slices.SortFunc(nodes, func(a, b panoramaquery.WorkloadSourceNode) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return nodes, hasNodeSchedule
}
