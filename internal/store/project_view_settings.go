package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
)

type ProjectViewSettingsRevision string

type ProjectViewEditInput struct {
	ViewInput
	Revision        ProjectViewSettingsRevision `json:"revision"`
	ReplaceCriteria bool                        `json:"replaceCriteria,omitempty"`
}

type ProjectViewSettings struct {
	SavedView
	Revision           ProjectViewSettingsRevision   `json:"revision"`
	MembershipRevision ProjectViewMembershipRevision `json:"membershipRevision,omitempty"`
	CanAddFixedMembers bool                          `json:"canAddFixedMembers,omitempty"`
	LifecycleRevision  ProjectViewLifecycleRevision  `json:"lifecycleRevision,omitempty"`
	CanReplaceCriteria bool                          `json:"canReplaceCriteria"`
}

func ValidProjectViewSettingsRevision(revision ProjectViewSettingsRevision) bool {
	if len(revision) != sha256.Size*2 {
		return false
	}
	bytes, err := hex.DecodeString(string(revision))
	return err == nil && hex.EncodeToString(bytes) == string(revision)
}

// Settings returns the settings transport. Other view commands use their own
// revision contract and never accept a settings revision as their row version.
func (view SavedView) Settings() ProjectViewSettings {
	return ProjectViewSettings{SavedView: view, Revision: view.SettingsRevision,
		MembershipRevision: view.MembershipRevision, CanAddFixedMembers: view.CanAddFixedMembers,
		LifecycleRevision: view.LifecycleRevision, CanReplaceCriteria: view.CanEdit && (view.Visibility == "private" || view.CanManageAccess)}
}

func projectViewSettingsRevisionFor(access recordAccess, view SavedView) (ProjectViewSettingsRevision, error) {
	input := view.ViewInput
	input.Revision = 0
	scope := struct {
		TenantID, MemberID, ProjectID, ViewID, AccessMode string
		AppID, InstallationID                             string `json:",omitempty"`
		ActiveGeneration                                  int64
		CanEdit, CanManageAccess                          bool
		TreeState                                         string `json:",omitempty"`
		Settings                                          ViewInput
	}{
		TenantID: access.actor.TenantID, MemberID: access.memberID(), ProjectID: access.projectID, ViewID: view.ID,
		AccessMode: view.AccessMode, ActiveGeneration: view.activeGeneration, CanEdit: view.CanEdit,
		AppID: access.actor.AppID, InstallationID: access.actor.InstallationID,
		CanManageAccess: view.CanManageAccess, TreeState: view.treeRevisionState, Settings: input,
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("project-view-settings:v1\x00"), raw...))
	return ProjectViewSettingsRevision(hex.EncodeToString(sum[:])), nil
}

func (projection projectViewSettingsProjection) validateSubmittedFields(ctx context.Context, input ViewInput) error {
	if projection.access.admin {
		return nil
	}
	fields, err := projection.readableFields(ctx, input.TypeID)
	if err != nil {
		return err
	}
	projected := projectSavedViewFieldSettings(input, fields)
	if (input.Filter != nil && savedViewFilterHasUnreadableField(*input.Filter, fields)) ||
		input.FormulaSort != projected.FormulaSort || input.GroupFieldID != projected.GroupFieldID ||
		(input.Columns != nil && slices.ContainsFunc(*input.Columns, func(id string) bool {
			return !projectViewSystemColumn(id) && !fields[id]
		})) {
		return projectViewCriteriaForbidden()
	}
	return projection.validateSubmittedTreeLevels(ctx, input)
}

func (projection projectViewSettingsProjection) validateSubmittedTreeLevels(ctx context.Context, input ViewInput) error {
	if input.Tree == nil || len(input.Tree.Levels) == 0 {
		return nil
	}
	tree, _, err := projectTreeViewDefinition(projection.catalog.definition, input)
	if err != nil {
		return err
	}
	for _, level := range input.Tree.Levels {
		fields, visible, err := projection.treeLevelFields(ctx, projectTreeLevelType(tree, level.Level))
		if err != nil {
			return err
		}
		if !visible || (level.Filter != nil && savedViewFilterHasUnreadableField(*level.Filter, fields)) ||
			(level.FormulaSort != nil && !fields[level.FormulaSort.FieldID]) ||
			(level.Columns != nil && slices.ContainsFunc(*level.Columns, func(id string) bool {
				return !projectViewSystemColumn(id) && !fields[id]
			})) {
			return projectViewCriteriaForbidden()
		}
	}
	return nil
}

func (projection projectViewSettingsProjection) validateTreeSelection(ctx context.Context, input ViewInput) error {
	if projection.access.admin || input.Mode != projectViewModeTree {
		return nil
	}
	unavailable := invalid("invalid_tree_view_reference", "所选层级树不存在或无法访问")
	tree, _, err := projectTreeViewDefinition(projection.catalog.definition, input)
	if err != nil {
		return unavailable
	}
	for _, level := range tree.Levels {
		_, allowed, err := projection.treeLevelFields(ctx, level.TypeID)
		if err != nil {
			return err
		}
		if !allowed {
			return unavailable
		}
	}
	return nil
}

func savedViewFilterHasUnreadableField(filter RecordQueryFilter, readable map[string]bool) bool {
	return slices.ContainsFunc(collectRecordFilterFields(filter, nil), func(id string) bool { return !readable[id] })
}

func projectViewCriteriaForbidden() error {
	return &Error{Code: "project_view_criteria_forbidden", Message: "当前成员不能替换此视图的部分设置", Status: 403}
}

func (projection projectViewSettingsProjection) prepareTreeViewUpdate(ctx context.Context, stored, visible SavedView, input *ViewInput, replace bool) (string, error) {
	if input.Mode != stored.Mode && (input.Mode == projectViewModeTree || stored.Mode == projectViewModeTree) && !replace {
		return "", projectViewCriteriaForbidden()
	}
	if input.Mode != projectViewModeTree || replace {
		return bindProjectTreeView(projection.catalog.definition, *input)
	}
	if input.Tree == nil {
		input.Tree = stored.Tree
		return stored.treeBinding, nil
	}
	if stored.Tree == nil || input.Tree.TreeID != stored.Tree.TreeID || input.Tree.Depth != stored.Tree.Depth ||
		input.Tree.RootSort != stored.Tree.RootSort || input.Tree.HideEmptyAncestors != stored.Tree.HideEmptyAncestors {
		return "", projectViewCriteriaForbidden()
	}
	tree, err := resolveProjectTreeView(projection.catalog.definition, stored)
	if err != nil {
		if len(input.Tree.Levels) != 0 && !reflect.DeepEqual(input.Tree.Levels, visible.Tree.Levels) {
			return "", projectViewCriteriaForbidden()
		}
		input.Tree = stored.Tree
		return stored.treeBinding, nil
	}
	merged := *stored.Tree
	merged.Levels = slices.Clone(stored.Tree.Levels)
	for _, level := range input.Tree.Levels {
		shown := visible.Tree.level(level.Level)
		if (level.Filter != nil && !reflect.DeepEqual(level.Filter, shown.Filter)) ||
			(level.FormulaSort != nil && !reflect.DeepEqual(level.FormulaSort, shown.FormulaSort)) ||
			(level.Sort != "" && level.Sort != shown.Sort) {
			return "", projectViewCriteriaForbidden()
		}
		if level.Columns == nil {
			continue
		}
		oldLevel := stored.Tree.level(level.Level)
		if projection.access.admin {
			oldLevel.Columns = level.Columns
		} else {
			fields, allowed, err := projection.treeLevelFields(ctx, projectTreeLevelType(tree, level.Level))
			if err != nil {
				return "", err
			}
			if !allowed {
				return "", projectViewCriteriaForbidden()
			}
			oldLevel.Columns, err = mergeScopedProjectViewColumns(oldLevel.Columns, shown.Columns, level.Columns, fields)
			if err != nil {
				return "", err
			}
		}
		index := slices.IndexFunc(merged.Levels, func(item ProjectTreeViewLevel) bool { return item.Level == level.Level })
		if index < 0 {
			merged.Levels = append(merged.Levels, oldLevel)
		} else {
			merged.Levels[index] = oldLevel
		}
	}
	input.Tree, err = normalizeProjectTreeViewSettings(&merged, input.FormulaSort)
	return stored.treeBinding, err
}

// Scoped saves may update neighboring settings. Omission retains exact stored
// criteria; echoing the visible criteria does not replace their private terms.
func mergeScopedProjectViewSettings(stored, visible, input ViewInput, fields map[string]bool) (ViewInput, error) {
	if (input.Filter != nil && !reflect.DeepEqual(projectSavedViewFilter(input.Filter, fields), visible.Filter)) ||
		(input.FormulaSort != nil && !reflect.DeepEqual(input.FormulaSort, visible.FormulaSort)) ||
		(input.GroupFieldID != "" && input.GroupFieldID != visible.GroupFieldID) {
		return ViewInput{}, projectViewCriteriaForbidden()
	}
	input.Filter, input.FormulaSort, input.GroupFieldID = stored.Filter, stored.FormulaSort, stored.GroupFieldID
	var err error
	input.Columns, err = mergeScopedProjectViewColumns(stored.Columns, visible.Columns, input.Columns, fields)
	return input, err
}

func mergeScopedProjectViewColumns(stored, visible, submitted *[]string, fields map[string]bool) (*[]string, error) {
	if submitted == nil {
		return stored, nil
	}
	// Replace visible slots only. Unknown occupied slots cannot affect how
	// many columns a scoped command may submit.
	var visibleColumns []string
	if visible != nil {
		visibleColumns = *visible
	}
	remaining := *submitted
	if len(remaining) > len(visibleColumns) {
		return nil, projectViewCriteriaForbidden()
	}
	columns := make([]string, 0, len(remaining))
	if stored != nil {
		for _, id := range *stored {
			if !projectViewSystemColumn(id) && !fields[id] {
				columns = append(columns, id)
				continue
			}
			if len(remaining) != 0 {
				columns = append(columns, remaining[0])
				remaining = remaining[1:]
			}
		}
	}
	return &columns, nil
}
