package definition

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) PreviewProjectTemplateCapture(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "template capture preview takes no query parameters")
	}
	preview, err := h.service.PreviewProjectTemplateCapture(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (h *Handler) TemplateDrafts(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.TemplateDrafts(ctx, actor)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) TemplateDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	draft, err := h.service.TemplateDraft(ctx, actor, ctx.Vars().Get("templateId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (h *Handler) SaveTemplateDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.SaveProjectTemplateDraftInput](h, ctx, h.hooks.ConfigJSONBodyLimit, h.ValidateTemplateDraftJSON)
	if !ok {
		return nil
	}
	if input.DraftRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current template draft revision")
	}
	if err := h.validateTemplateCaptureSource(input.ProjectID, input.CapturePreviewHash); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	draft, err := h.service.SaveTemplateDraft(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (h *Handler) ValidateTemplateDraftJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "draftRevision", "name", "description", "projectId", "capturePreviewHash", "definition", "modules", "taskTemplates", "sharedViews", "automationTemplates", "recordNumberSeries"); err != nil {
		return err
	}
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "projectId" {
			return validateTemplateCaptureProjectIDJSON(value)
		}
		if name == "capturePreviewHash" {
			return h.validateTemplateCapturePreviewHashJSON(value)
		}
		if name == "recordNumberSeries" {
			return h.validateRecordNumberSeriesJSON(value)
		}
		if name == "sharedViews" {
			var views []json.RawMessage
			if err := json.Unmarshal(value, &views); err != nil {
				return err
			}
			for _, view := range views {
				if err := h.hooks.ValidateTemplateSavedViewJSON(view); err != nil {
					return err
				}
			}
		}
		if name != "automationTemplates" {
			decoder := json.NewDecoder(bytes.NewReader(value))
			decoder.UseNumber()
			if err := h.hooks.ReadConfigurationValue(decoder, 1); err != nil {
				return err
			}
			if name == "definition" {
				return h.hooks.ValidateDefinitionProperties(value)
			}
			return nil
		}
		return h.hooks.ValidateAutomationTemplates(value)
	})
}

func validateTemplateCaptureProjectIDJSON(raw json.RawMessage) error {
	var id string
	if json.Unmarshal(raw, &id) != nil || id == "" {
		return errors.New("projectId must be a nonempty string")
	}
	return nil
}

func (h *Handler) validateTemplateCapturePreviewHashJSON(raw json.RawMessage) error {
	var hash string
	if json.Unmarshal(raw, &hash) != nil || !h.hooks.ValidRecordPlanPreviewHash(hash) {
		return errors.New("invalid template capture preview hash")
	}
	return nil
}

func (h *Handler) validateRecordNumberSeriesJSON(raw json.RawMessage) error {
	var series []json.RawMessage
	if err := json.Unmarshal(raw, &series); err != nil {
		return err
	}
	for _, definition := range series {
		if err := h.hooks.ValidateObjectProperties(definition, "id", "prefix", "typeIds"); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) readTemplateDraftRevision(ctx kratoshttp.Context) (int64, bool, error) {
	input, ok := readJSONWithValidator[struct {
		DraftRevision int64 `json:"draftRevision"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "draftRevision")
	})
	if !ok {
		return 0, false, nil
	}
	if input.DraftRevision < 1 {
		return 0, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current template draft revision")
	}
	return input.DraftRevision, true, nil
}

func (h *Handler) ValidateTemplateDraftPublication(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	revision, ok, err := h.readTemplateDraftRevision(ctx)
	if !ok {
		return err
	}
	preview, err := h.service.ValidateTemplateDraftPublication(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (h *Handler) PublishTemplateDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.PublishProjectTemplateDraftInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "draftRevision", "autoUpgradeUnfinished")
	})
	if !ok {
		return nil
	}
	if input.DraftRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current template draft revision")
	}
	release, err := h.service.PublishTemplateDraft(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}

func (h *Handler) TemplateReleases(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.TemplateReleases(ctx, actor, ctx.Vars().Get("templateId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) TemplateRelease(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive template release revision")
	}
	release, err := h.service.TemplateRelease(ctx, actor, vars.Get("templateId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}
