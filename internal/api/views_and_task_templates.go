package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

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
			return crossSpaceJSONValidation().ValidateCrossSpaceFieldValuesJSON(value)
		case "crossspacerelatedview":
			return crossSpaceJSONValidation().ValidateCreateRecordCrossSpaceViewJSON(value)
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
