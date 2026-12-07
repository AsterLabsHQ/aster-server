package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/store"
)

const maxProjectCreationJSONBody = 1 << 18

func (s service) createProject(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateProjectInput](ctx, maxProjectCreationJSONBody, validateCreateProjectJSON)
	if !ok {
		return nil
	}
	if err := validateProjectCreationSource(input); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	input.IdempotencyKey = key
	result, err := s.storage.CreateProject(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (s service) previewProjectCreation(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateProjectInput](ctx, maxProjectCreationJSONBody, func(raw []byte) error {
		return validateProjectCreationJSON(raw, false)
	})
	if !ok {
		return nil
	}
	if err := validateProjectCreationSource(input); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	result, err := s.storage.PreviewProjectCreation(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateProjectCreationSource(input store.CreateProjectInput) error {
	if input.TemplateID != "" && !validIdentifier(input.TemplateID) {
		return &store.Error{Status: http.StatusBadRequest, Code: "invalid_identifier", Message: "invalid template identifier"}
	}
	if input.SpaceID == "" {
		return &store.Error{Status: http.StatusBadRequest, Code: "project_space_required", Message: "请在空间内创建项目"}
	}
	if !validIdentifier(input.SpaceID) {
		return &store.Error{Status: http.StatusBadRequest, Code: "invalid_identifier", Message: "invalid space identifier"}
	}
	if input.TemplateRevision < 0 || (input.TemplateRevision > 0 && input.TemplateID == "") {
		return &store.Error{Status: http.StatusBadRequest, Code: "invalid_template_revision", Message: "supply a positive template revision with a template identifier"}
	}
	return nil
}

func validateCreateProjectJSON(raw []byte) error {
	return validateProjectCreationJSON(raw, true)
}

func validateProjectCreationJSON(raw []byte, allowPreviewHash bool) error {
	properties := []string{"name", "templateId", "templateRevision", "templateParts", "includeSampleData", "spaceId", "groupMappings", "crossProjectDateRuleBindings"}
	if allowPreviewHash {
		properties = append(properties, "previewHash")
	}
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "groupMappings":
			return validateObjectMembers(value, false, nil)
		case "crossProjectDateRuleBindings":
			return planningapi.ValidateCrossProjectDateRuleBindingArray(value)
		}
		return nil
	})
}

func (s service) projectConfig(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.Config(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) publishConfig(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ProjectContentInput](ctx, maxConfigJSONBody, func(raw []byte) error {
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "recordNumberSeries":
				return validateRecordNumberSeriesJSON(value)
			case "automationTemplates":
				return validateAutomationTemplatesJSON(value)
			case "revision", "modules", "taskTemplates":
				return nil
			}
			return errors.New("the definition is edited through definition drafts")
		})
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_configuration", "supply the current configuration revision")
	}
	result, err := s.storage.PublishConfig(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) templates(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.Templates(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.Template{}
	}
	return ctx.JSON(http.StatusOK, templateList{Items: items})
}

func (s service) createTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	var templateSource, otherSource bool
	input, ok := readJSONWithValidator[store.CreateTemplateInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "sourceTemplateId", "sourceTemplateRevision":
				templateSource = true
			case "projectId":
				otherSource = true
			case "capturePreviewHash":
				return validateTemplateCapturePreviewHashJSON(value)
			case "spaceId", "name", "description", "draftOnly":
			default:
				return errors.New("unknown object property")
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	if input.ProjectID != "" && !validIdentifier(input.ProjectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid source project identifier")
	}
	if templateSource {
		if !validIdentifier(input.SourceTemplateID) || input.SourceTemplateRevision < 1 || !validIdentifier(input.SpaceID) ||
			!input.DraftOnly || otherSource {
			return writeError(ctx, http.StatusBadRequest, "invalid_template_source", "supply a published template revision and a destination space for a new draft")
		}
	} else if (input.ProjectID == "" && (!validIdentifier(input.SpaceID) || !input.DraftOnly)) ||
		(input.ProjectID != "" && input.SpaceID != "") {
		return writeError(ctx, http.StatusBadRequest, "invalid_template_source", "supply a source project, or a space for a new template draft")
	}
	result, err := s.storage.CreateTemplate(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

type templateList struct {
	Items []store.Template `json:"items"`
}
