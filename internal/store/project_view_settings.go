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
		Settings                                          ViewInput
	}{
		TenantID: access.actor.TenantID, MemberID: access.memberID(), ProjectID: access.projectID, ViewID: view.ID,
		AccessMode: view.AccessMode, ActiveGeneration: view.activeGeneration, CanEdit: view.CanEdit,
		AppID: access.actor.AppID, InstallationID: access.actor.InstallationID,
		CanManageAccess: view.CanManageAccess, Settings: input,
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
	return nil
}

func savedViewFilterHasUnreadableField(filter RecordQueryFilter, readable map[string]bool) bool {
	return slices.ContainsFunc(collectRecordFilterFields(filter, nil), func(id string) bool { return !readable[id] })
}

func projectViewCriteriaForbidden() error {
	return &Error{Code: "project_view_criteria_forbidden", Message: "当前成员不能替换此视图的部分设置", Status: 403}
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
	if input.Columns == nil {
		input.Columns = stored.Columns
		return input, nil
	}

	// Replace visible slots only. Unknown occupied slots cannot affect how
	// many columns a scoped command may submit.
	var visibleColumns []string
	if visible.Columns != nil {
		visibleColumns = *visible.Columns
	}
	submitted := *input.Columns
	if len(submitted) > len(visibleColumns) {
		return ViewInput{}, projectViewCriteriaForbidden()
	}
	columns := make([]string, 0, len(submitted))
	if stored.Columns != nil {
		for _, id := range *stored.Columns {
			if !projectViewSystemColumn(id) && !fields[id] {
				columns = append(columns, id)
				continue
			}
			if len(submitted) != 0 {
				columns = append(columns, submitted[0])
				submitted = submitted[1:]
			}
		}
	}
	input.Columns = &columns
	return input, nil
}
