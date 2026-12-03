package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) views(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.Views(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	settings := make([]store.ProjectViewSettings, 0, len(items))
	for _, item := range items {
		settings = append(settings, item.Settings())
	}
	return ctx.JSON(http.StatusOK, itemList[store.ProjectViewSettings]{Items: settings})
}

func (s service) view(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.View(ctx, actor, vars.Get("projectId"), vars.Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result.Settings())
}

func (s service) createView(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ViewInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateSavedViewJSON(raw, savedViewCreate)
	})
	if !ok {
		return nil
	}
	projectID := ctx.Vars().Get("projectId")
	result, err := s.storage.CreateView(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/projects/"+url.PathEscape(projectID)+"/views/"+url.PathEscape(result.ID))
	return ctx.JSON(http.StatusCreated, result.Settings())
}

func (s service) updateView(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ProjectViewEditInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateSavedViewJSON(raw, savedViewUpdate)
	})
	if !ok {
		return nil
	}
	if !store.ValidProjectViewSettingsRevision(input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view settings revision")
	}
	vars := ctx.Vars()
	result, err := s.storage.UpdateView(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result.Settings())
}

func (s service) updateFixedViewMembership(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.FixedViewMembershipInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision", "addRecordIds", "removeRecordIds")
	})
	if !ok {
		return nil
	}
	if !store.ValidProjectViewMembershipRevision(input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current fixed membership revision")
	}
	if len(input.AddRecordIDs)+len(input.RemoveRecordIDs) == 0 || !validFixedViewRecordIDs(input.AddRecordIDs, input.RemoveRecordIDs) {
		return writeError(ctx, http.StatusBadRequest, "invalid_fixed_view_membership", "supply 1 to 500 distinct work item identifiers across addRecordIds and removeRecordIds")
	}
	vars := ctx.Vars()
	result, err := s.storage.UpdateFixedViewMembership(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result.Settings())
}

type savedViewJSONOperation uint8

const (
	savedViewCreate savedViewJSONOperation = iota
	savedViewUpdate
	savedViewTemplate
)

func validateSavedViewJSON(raw []byte, operation savedViewJSONOperation) error {
	if err := validateObject(raw); err != nil {
		return err
	}
	var typeID json.RawMessage
	var visibility json.RawMessage
	noncanonicalVisibility := false
	var scope string
	hasRecordIDs := false
	hasAccess := false
	requiresType := false
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch {
		case strings.EqualFold(name, "revision"):
			if name != "revision" || operation != savedViewUpdate {
				return errors.New("revision can only be specified when updating project view settings")
			}
			var revision store.ProjectViewSettingsRevision
			if json.Unmarshal(value, &revision) != nil || !store.ValidProjectViewSettingsRevision(revision) {
				return errors.New("invalid project view settings revision")
			}
		case strings.EqualFold(name, "replaceCriteria"):
			if name != "replaceCriteria" || operation != savedViewUpdate || (string(value) != "true" && string(value) != "false") {
				return errors.New("replaceCriteria can only be specified as a boolean when updating view settings")
			}
		case strings.EqualFold(name, "typeId"):
			typeID = value
		case strings.EqualFold(name, "visibility"):
			if name == "visibility" {
				visibility = value
			} else {
				noncanonicalVisibility = true
			}
		case strings.EqualFold(name, "access"):
			if name != "access" || operation != savedViewCreate {
				return errors.New("access can only be specified when creating a shared project view")
			}
			hasAccess = true
			return validateViewAccessJSON(value, "project", false)
		case strings.EqualFold(name, "scope"):
			if name != "scope" || json.Unmarshal(value, &scope) != nil ||
				(scope != "condition" && scope != "fixed") || (scope == "fixed" && operation == savedViewTemplate) {
				return errors.New("invalid saved view scope")
			}
		case strings.EqualFold(name, "tree"):
			if name != "tree" {
				return errors.New("use the tree saved view property")
			}
			requiresType = true
			return validateProjectTreeViewSettingsJSON(value)
		case strings.EqualFold(name, "schedule"):
			if name != "schedule" {
				return errors.New("use the schedule saved view property")
			}
			return validateProjectViewScheduleSettingsJSON(value, operation == savedViewTemplate)
		case strings.EqualFold(name, "recordIds"):
			if name != "recordIds" || operation != savedViewCreate {
				return errors.New("recordIds can only seed a new fixed view")
			}
			var ids []string
			if json.Unmarshal(value, &ids) != nil || !validFixedViewRecordIDs(ids, nil) {
				return errors.New("recordIds must contain up to 500 distinct work item identifiers")
			}
			hasRecordIDs = true
		case strings.EqualFold(name, "businessLineFilter"):
			if name != "businessLineFilter" {
				return errors.New("invalid business line filter property")
			}
			return validateBusinessLineFilterJSON(value)
		case strings.EqualFold(name, "filter"):
			if name != "filter" {
				return errors.New("invalid saved view filter property")
			}
			requiresType = true
			nodes := 32
			return validateRecordFilterJSON(value, 1, &nodes)
		case strings.EqualFold(name, "formulaSort"):
			if name != "formulaSort" {
				return errors.New("invalid saved view formulaSort property")
			}
			requiresType = true
			return validateRecordFormulaSortJSON(value)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasRecordIDs && scope != "fixed" {
		return errors.New("recordIds requires a fixed view scope")
	}
	if hasAccess {
		var visibilityValue string
		if noncanonicalVisibility || json.Unmarshal(visibility, &visibilityValue) != nil || visibilityValue != "shared" {
			return errors.New("access requires shared visibility")
		}
	}
	if requiresType || scope == "fixed" {
		var selectedType string
		if json.Unmarshal(typeID, &selectedType) != nil || !validIdentifier(selectedType) {
			return errors.New("a saved filter, formulaSort, or fixed scope requires a valid typeId")
		}
	}
	return nil
}

func validFixedViewRecordIDs(first, second []string) bool {
	count := len(first) + len(second)
	if count > 500 {
		return false
	}
	seen := make(map[string]struct{}, count)
	for _, ids := range [][]string{first, second} {
		for _, id := range ids {
			if _, exists := seen[id]; exists || !validIdentifier(id) {
				return false
			}
			seen[id] = struct{}{}
		}
	}
	return true
}

func (s service) deleteView(ctx kratoshttp.Context, actor store.Principal) error {
	values := ctx.Request().URL.Query()["revision"]
	if len(values) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current view revision")
	}
	revision := store.ProjectViewLifecycleRevision(values[0])
	if !store.ValidProjectViewLifecycleRevision(revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "invalid view lifecycle revision")
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteView(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) taskTemplates(ctx kratoshttp.Context, actor store.Principal) error {
	catalog, err := s.storage.TaskTemplateCatalog(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if catalog.Items == nil {
		catalog.Items = []store.TaskTemplate{}
	}
	return ctx.JSON(http.StatusOK, catalog)
}

func (s service) applyTaskTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ApplyTaskTemplateInput](ctx, maxRecordValueJSONBody, validateTaskTemplateRequestJSON)
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	if input.ExpectedRoleDefaultsRevision != nil && *input.ExpectedRoleDefaultsRevision < 0 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a nonnegative role defaults revision")
	}
	if !validIdentifiers(input.AssigneeIDs) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid member identifier")
	}
	for id, assignments := range input.ItemAssignments {
		if !validIdentifier(id) || (assignments.AssigneeIDs != nil && !validIdentifiers(*assignments.AssigneeIDs)) {
			return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid task template item or member identifier")
		}
		if !validRoleAssignments(assignments.RoleAssignments) {
			return writeError(ctx, http.StatusBadRequest, "invalid_role_assignments", "use role identifiers and arrays of member identifiers")
		}
	}
	vars := ctx.Vars()
	result, err := s.storage.ApplyTaskTemplate(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("templateId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) previewTaskTemplateSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.TaskTemplateScheduleInput](ctx, maxJSONBody, func(raw []byte) error {
		if err := validateObjectProperties(raw, "anchorDate", "scheduleDirection"); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			if name == "scheduleDirection" {
				return validateTaskScheduleDirection(value)
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	projectID, recordID, templateID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("templateId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(templateID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or task template identifier")
	}
	preview, err := s.storage.PreviewTaskTemplateSchedule(ctx, actor, projectID, recordID, templateID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func validateCreateRecordJSON(raw []byte) error {
	var hasBusinessLine, skipBusinessLineDefault bool
	err := validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		for _, character := range name {
			if character > 0x7f {
				return errors.New("work item property names must be ASCII")
			}
		}
		switch name {
		case "ownernodeid":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid owner node identifier")
			}
		case "businesslineid":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid business line identifier")
			}
			hasBusinessLine = true
		case "expectedbusinesslinedirectoryrevision":
			if !nonnegativeJSONRevision(value) {
				return errors.New("expected business line directory revision must be nonnegative")
			}
		case "skipbusinesslinedefault":
			if err := json.Unmarshal(value, &skipBusinessLineDefault); err != nil {
				return err
			}
		case "roleappearanceoverrides":
			return validateRoleAppearanceOverridesJSON(value, false)
		case "tasktemplate":
			return validateTaskTemplateRequestJSON(value)
		case "crossspacefieldvalues":
			return validateCrossSpaceFieldValuesJSON(value)
		case "crossspacerelatedview":
			return validateCreateRecordCrossSpaceViewJSON(value)
		case "initiallinks":
			var links []json.RawMessage
			if err := json.Unmarshal(value, &links); err != nil {
				return err
			}
			for _, link := range links {
				if err := validateCreateRecordInitialLinkJSON(link); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasBusinessLine && skipBusinessLineDefault {
		return errors.New("supply a business line identifier or skip the default")
	}
	return nil
}

func validateCreateRecordInitialLinkJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "relationId", "direction", "recordId", "viewId", "sourceId", "expectedFormId", "expectedAnchorRevision"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	view := fields["viewId"] != nil
	if (fields["sourceId"] != nil) != view || (fields["expectedFormId"] != nil) != view || (fields["expectedAnchorRevision"] != nil) != view {
		return errors.New("initial links require the view, source, expected form and expected anchor revision together")
	}
	return nil
}

func validateUpdateRecordJSON(raw []byte) error {
	return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		for _, character := range name {
			if character > 0x7f {
				return errors.New("work item property names must be ASCII")
			}
		}
		if name == "roleappearanceoverrides" {
			return validateRoleAppearanceOverridesJSON(value, true)
		}
		return nil
	})
}

func validateTaskTemplateRequestJSON(raw []byte) error {
	return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		for _, character := range name {
			if character > 0x7f {
				return errors.New("task template property names must be ASCII")
			}
		}
		switch name {
		case "itemvalues":
			return validateObjectMembers(value, false, func(_ string, fields json.RawMessage) error {
				return validateObjectMembers(fields, false, nil)
			})
		case "scheduledirection":
			return validateTaskScheduleDirection(value)
		case "expectedcalendarrevision":
			if !nonnegativeJSONRevision(value) {
				return errors.New("expected calendar revision must be nonnegative")
			}
		case "expectedbusinesslinedirectoryrevision":
			if !nonnegativeJSONRevision(value) {
				return errors.New("expected business line directory revision must be nonnegative")
			}
		}
		return nil
	})
}

func validateTaskScheduleDirection(raw json.RawMessage) error {
	var direction string
	if json.Unmarshal(raw, &direction) != nil || (direction != "forward" && direction != "backward") {
		return errors.New("task schedule direction must be forward or backward")
	}
	return nil
}
