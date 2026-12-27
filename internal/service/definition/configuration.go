package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const maxProjectCreationJSONBody = 1 << 18

func (h *Handler) CreateProject(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.CreateProjectInput](h, ctx, maxProjectCreationJSONBody, h.validateCreateProjectJSON)
	if !ok {
		return nil
	}
	if err := h.validateProjectCreationSource(input); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	input.IdempotencyKey = key
	result, err := h.service.CreateProject(ctx, actor, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) PreviewProjectCreation(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.CreateProjectInput](h, ctx, maxProjectCreationJSONBody, func(raw []byte) error {
		return h.validateProjectCreationJSON(raw, false)
	})
	if !ok {
		return nil
	}
	if err := h.validateProjectCreationSource(input); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	result, err := h.service.PreviewProjectCreation(ctx, actor, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateProjectCreationSource(input definitionbiz.CreateProjectInput) error {
	if input.TemplateID != "" && !h.hooks.ValidIdentifier(input.TemplateID) {
		return errs.Invalid("invalid_identifier", "invalid template identifier")
	}
	if input.SpaceID == "" {
		return errs.Invalid("project_space_required", "请在空间内创建项目")
	}
	if !h.hooks.ValidIdentifier(input.SpaceID) {
		return errs.Invalid("invalid_identifier", "invalid space identifier")
	}
	if input.TemplateRevision < 0 || (input.TemplateRevision > 0 && input.TemplateID == "") {
		return errs.Invalid("invalid_template_revision", "supply a positive template revision with a template identifier")
	}
	return nil
}

func (h *Handler) validateCreateProjectJSON(raw []byte) error {
	return h.validateProjectCreationJSON(raw, true)
}

func (h *Handler) validateProjectCreationJSON(raw []byte, allowPreviewHash bool) error {
	properties := []string{"name", "templateId", "templateRevision", "templateParts", "includeSampleData", "spaceId", "groupMappings", "crossProjectDateRuleBindings"}
	if allowPreviewHash {
		properties = append(properties, "previewHash")
	}
	if err := h.hooks.ValidateObjectProperties(raw, properties...); err != nil {
		return err
	}
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "groupMappings":
			return h.hooks.ValidateObjectMembers(value, false, nil)
		case "crossProjectDateRuleBindings":
			return h.hooks.ValidateCrossProjectDateRuleBindingArray(value)
		}
		return nil
	})
}

func (h *Handler) ProjectConfig(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	result, err := h.service.Config(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) PublishConfig(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.ProjectContentInput](h, ctx, h.hooks.ConfigJSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "recordNumberSeries":
				return h.validateRecordNumberSeriesJSON(value)
			case "automationTemplates":
				return h.hooks.ValidateAutomationTemplates(value)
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
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_configuration", "supply the current configuration revision")
	}
	result, err := h.service.PublishConfig(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) Templates(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.Templates(ctx, actor)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) validateTemplateCaptureSource(projectID, hash string) error {
	if projectID != "" && !h.hooks.ValidIdentifier(projectID) {
		return errs.Invalid("invalid_identifier", "invalid source project identifier")
	}
	if (projectID == "") != (hash == "") {
		return errs.Invalid("invalid_template_capture_preview", "supply projectId and capturePreviewHash together")
	}
	return nil
}

func (h *Handler) CreateTemplate(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	var templateSource bool
	input, ok := readJSONWithValidator[definitionbiz.CreateTemplateInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "sourceTemplateId", "sourceTemplateRevision":
				templateSource = true
			case "projectId":
				return validateTemplateCaptureProjectIDJSON(value)
			case "capturePreviewHash":
				return h.validateTemplateCapturePreviewHashJSON(value)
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
	if err := h.validateTemplateCaptureSource(input.ProjectID, input.CapturePreviewHash); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if templateSource {
		if !h.hooks.ValidIdentifier(input.SourceTemplateID) || input.SourceTemplateRevision < 1 || !h.hooks.ValidIdentifier(input.SpaceID) ||
			!input.DraftOnly || input.ProjectID != "" {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_template_source", "supply a published template revision and a destination space for a new draft")
		}
	} else if (input.ProjectID == "" && (!h.hooks.ValidIdentifier(input.SpaceID) || !input.DraftOnly)) ||
		(input.ProjectID != "" && input.SpaceID != "") {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_template_source", "supply a source project, or a space for a new template draft")
	}
	result, err := h.service.CreateTemplate(ctx, actor, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}
