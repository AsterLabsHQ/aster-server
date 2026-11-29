package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/google/uuid"
)

func (s *Store) ImportProjectSpaceDraft(ctx context.Context, actor Principal, spaceID, projectID string, expectedDraftRevision int64) (SpaceConfiguration, error) {
	if expectedDraftRevision < 1 {
		return SpaceConfiguration{}, invalid("invalid_revision", "请提供空间草稿的修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	defer tx.Rollback()

	// Adoption and import both lock the project before the space.
	project, projectRevision, projectRole, err := projectAccessWithRole(ctx, tx, actor, projectID, true)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	if projectRole != "admin" {
		return SpaceConfiguration{}, &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	}
	if project.SpaceID != spaceID {
		return SpaceConfiguration{}, missing("project_not_in_space", "此项目不属于目标空间")
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceConfiguration{}, err
	}

	var adopted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2
		AND revision = $3 AND (space_release_revision IS NOT NULL OR definition_template_id IS NOT NULL OR definition_project_revision IS NOT NULL)
	)`, actor.TenantID, projectID, projectRevision).Scan(&adopted); err != nil {
		return SpaceConfiguration{}, err
	}
	if adopted {
		return SpaceConfiguration{}, conflict("project_already_adopted", "此项目已采用发布的定义，请从定义来源复用配置")
	}
	current, err := loadSpaceDraft(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	if current.Revision != expectedDraftRevision {
		return SpaceConfiguration{}, staleSpaceDraft()
	}
	if len(current.Types)+len(current.Fields)+len(current.Roles)+len(current.Relations)+len(current.Workflows)+len(current.Forms)+
		len(current.Rollups)+len(current.AggregateFields)+len(current.NodeResources)+len(current.TaskResources) != 0 {
		return SpaceConfiguration{}, conflict("space_draft_not_empty", "空间草稿已有配置，请保留现有草稿并手动添加所需定义，或清空草稿后重新导入")
	}
	config, err := readConfig(ctx, tx, actor.TenantID, projectID, projectRevision)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	imported, err := projectSpaceDraft(actor.TenantID, projectID, config)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	imported.Revision = current.Revision
	saved, err := persistSpaceDraft(ctx, tx, actor.TenantID, spaceID, imported)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	return saved, tx.Commit()
}

func projectSpaceDraft(tenantID, projectID string, config ProjectConfig) (SpaceConfiguration, error) {
	result, _, err := projectSpaceDraftProjection(tenantID, projectID, config, false)
	return result, err
}

func projectDefinitionLegacyBaseline(tenantID, projectID string, config ProjectConfig) (SpaceConfiguration, map[string]bool, error) {
	return projectSpaceDraftProjection(tenantID, projectID, config, true)
}

func projectSpaceDraftProjection(tenantID, projectID string, config ProjectConfig, impactOnly bool) (SpaceConfiguration, map[string]bool, error) {
	type fieldOrigin struct {
		field    SpaceField
		typeName string
	}
	result := SpaceConfiguration{Relations: slices.Clone(config.Relations)}
	fieldsByID := map[string]fieldOrigin{}
	fieldsByKey := map[string]fieldOrigin{}
	ambiguousFields := map[string]bool{}
	for _, kind := range config.Types {
		workflow := kind.Workflow
		if workflow == nil {
			workflow = defaultWorkflow()
		}
		workflowID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("ones.legacy-project-workflow\x00"+tenantID+"\x00"+projectID+"\x00"+kind.ID)).String()
		spaceWorkflow := SpaceWorkflow{ID: workflowID, Key: workflowID, Name: kind.Name,
			InitialStatusID: workflow.InitialStatusID, Statuses: slices.Clone(workflow.Statuses)}
		for _, edge := range workflow.Transitions {
			spaceWorkflow.Transitions = append(spaceWorkflow.Transitions, SpaceWorkflowTransition{From: edge.From, To: edge.To})
		}
		result.Workflows = append(result.Workflows, spaceWorkflow)

		spaceType := SpaceType{ID: kind.ID, Key: kind.Key, Name: kind.Name, IsTask: kind.IsTask, Disabled: kind.Disabled,
			WorkTimeTracking: kind.WorkTimeTracking, WorkflowIDs: []string{workflowID}, DefaultWorkflowID: workflowID}
		for _, field := range kind.Fields {
			definition := SpaceField{ID: field.ID, Key: field.Key, Name: field.Name, HelpText: field.HelpText,
				HelpLinks: slices.Clone(field.HelpLinks), Kind: field.Kind, Options: slices.Clone(field.Options),
				Children: cloneCompoundChildren(field.Children), CompoundLayout: field.CompoundLayout, Formula: cloneFieldFormula(field.Formula, nil)}
			if existing, ok := fieldsByID[field.ID]; ok {
				previous := existing.field
				if previous.Key != field.Key || previous.Name != field.Name || previous.HelpText != field.HelpText ||
					!slices.Equal(previous.HelpLinks, field.HelpLinks) || previous.Kind != field.Kind || !slices.Equal(previous.Options, field.Options) ||
					previous.CompoundLayout != field.CompoundLayout || !equalCompoundChildren(previous.Children, field.Children) || !reflect.DeepEqual(previous.Formula, field.Formula) {
					if !impactOnly {
						return SpaceConfiguration{}, nil, conflict("space_import_field_conflict", fmt.Sprintf(
							"工作项类型「%s」与「%s」对字段标识 %s 使用了不同定义。请统一字段定义，或在空间中手动配置",
							existing.typeName, kind.Name, field.ID))
					}
					ambiguousFields[field.ID] = true
				}
			} else if existing, ok := fieldsByKey[field.Key]; ok && !impactOnly {
				return SpaceConfiguration{}, nil, conflict("space_import_field_conflict", fmt.Sprintf(
					"工作项类型「%s」与「%s」对字段键 %s 使用了不同标识（%s、%s）。请调整重名键，或在空间中手动配置",
					existing.typeName, kind.Name, field.Key, existing.field.ID, field.ID))
			} else {
				origin := fieldOrigin{field: definition, typeName: kind.Name}
				fieldsByID[field.ID], fieldsByKey[field.Key] = origin, origin
				result.Fields = append(result.Fields, definition)
			}
			spaceType.FieldBindings = append(spaceType.FieldBindings, SpaceFieldBinding{FieldID: field.ID, Required: field.Required})
		}
		result.Types = append(result.Types, spaceType)
	}
	// Legacy fields are normalized per type and can exceed library-wide limits.
	// For impact comparisons, preserve their original IDs and keys.
	fields := result.Fields
	if impactOnly {
		result.Fields = nil
	}
	if err := normalizeSpaceConfiguration(&result); err != nil {
		return SpaceConfiguration{}, nil, err
	}
	if impactOnly {
		result.Fields = fields
	}
	return result, ambiguousFields, nil
}
