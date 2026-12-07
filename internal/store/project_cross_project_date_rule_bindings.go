package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/planningkit"
)

type (
	ProjectCrossProjectDateRuleSlot                 = planningkit.ProjectCrossProjectDateRuleSlot
	ProjectCrossProjectDateRuleBinding              = planningkit.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleBindings             = planningkit.ProjectCrossProjectDateRuleBindings
	ReplaceProjectCrossProjectDateRuleBindingsInput = planningkit.ReplaceProjectCrossProjectDateRuleBindingsInput
	projectDateRuleBindingVersion                   = planningkit.DateRuleBindingVersion
)

func loadProjectCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (ProjectCrossProjectDateRuleBindings, error) {
	result := ProjectCrossProjectDateRuleBindings{Bindings: []ProjectCrossProjectDateRuleBinding{}, Slots: []ProjectCrossProjectDateRuleSlot{}}
	var data []byte
	err := tx.QueryRowContext(ctx, `SELECT revision, bindings FROM project_cross_project_date_rule_bindings WHERE (tenant_id, project_id)=($1,$2)`, tenantID, projectID).Scan(&result.Revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	if err := json.Unmarshal(data, &result.Bindings); err != nil {
		return ProjectCrossProjectDateRuleBindings{}, err
	}
	return result, nil
}

func normalizeProjectCrossProjectDateRuleBindings(projectID string, bindings []ProjectCrossProjectDateRuleBinding) ([]ProjectCrossProjectDateRuleBinding, error) {
	return planningkit.NormalizeCrossProjectDateRuleBindings(projectID, bindings)
}

func projectCrossProjectDateRuleSlots(definition *ProjectDefinition) []ProjectCrossProjectDateRuleSlot {
	keys := make(map[ProjectCrossProjectDateRuleSlot]bool)
	if definition != nil {
		for _, workflow := range definition.Workflows {
			if workflow.NodeFlow == nil {
				continue
			}
			for _, preset := range workflow.NodeFlow.CrossProjectDateRulePresets {
				keys[ProjectCrossProjectDateRuleSlot{WorkflowID: workflow.ID, Key: preset.PeerKey}] = true
			}
		}
	}
	return sliceOrEmpty(slices.SortedFunc(maps.Keys(keys), planningkit.CompareCrossProjectDateRuleSlots))
}

func validateProjectCrossProjectDateRuleBindingSlots(bindings []ProjectCrossProjectDateRuleBinding, slots []ProjectCrossProjectDateRuleSlot) error {
	return planningkit.ValidateCrossProjectDateRuleBindingSlots(bindings, slots)
}

func projectCrossProjectDateRuleBindingVersions(ctx context.Context, tx *sql.Tx, actor Principal, bindings []ProjectCrossProjectDateRuleBinding, write bool) ([]projectDateRuleBindingVersion, error) {
	versions := make([]projectDateRuleBindingVersion, 0, len(bindings))
	seen := make(map[CrossProjectPlanEndpoint]projectDateRuleBindingVersion, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		version, cached := seen[ref]
		if !cached {
			var err error
			version, err = projectCrossProjectDateRuleBindingVersion(ctx, tx, actor, ref, write)
			if isProjectCrossProjectDateRuleBindingUnavailable(err) {
				return nil, projectCrossProjectDateRuleBindingUnavailable()
			}
			if err != nil {
				return nil, err
			}
			seen[ref] = version
		}
		versions = append(versions, version)
	}
	return versions, nil
}

func projectCrossProjectDateRuleBindingVersion(ctx context.Context, tx *sql.Tx, actor Principal, ref CrossProjectPlanEndpoint, write bool) (projectDateRuleBindingVersion, error) {
	var result projectDateRuleBindingVersion
	endpoint, valid := parsePlanActivityEndpoint(ref.ActivityID)
	if !valid {
		return result, projectCrossProjectDateRuleBindingUnavailable()
	}
	configRevision, _, err := authorizeRecordForm(ctx, tx, actor, ref.ProjectID, true)
	if err != nil {
		return result, err
	}
	if configRevision == 0 {
		return result, projectCrossProjectDateRuleBindingUnavailable()
	}
	access, err := loadRecordAccess(ctx, tx, actor, ref.ProjectID)
	if err != nil {
		return result, err
	}
	access.writing = write
	if err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint); err != nil {
		return result, err
	}
	root, err := requireRecordPlanScheduleRoot(ctx, access, ref.RootRecordID)
	if err != nil {
		return result, err
	}
	activity := root
	if endpoint.recordID != root.ID {
		activity, err = findRecord(ctx, tx, actor.TenantID, ref.ProjectID, endpoint.recordID)
		if err != nil {
			return result, err
		}
		action, err := access.loadRecordActionAccess(ctx, activity.ID)
		if err != nil {
			return result, err
		}
		if err := action.require(ctx, access, activity, action.policy.Update, write); err != nil {
			return result, err
		}
	}
	plan, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, ref.ProjectID, ref.RootRecordID)
	if err != nil {
		return result, err
	}
	return projectDateRuleBindingVersion{ConfigRevision: configRevision, RootRevision: root.Revision, PlanRevision: plan.Revision, ActivityRevision: activity.Revision}, nil
}

func projectCrossProjectDateRuleBindingUnavailable() *Error {
	return planningkit.ProjectCrossProjectDateRuleBindingUnavailable()
}

func isProjectCrossProjectDateRuleBindingUnavailable(err error) bool {
	return planningkit.IsProjectCrossProjectDateRuleBindingUnavailable(err)
}
