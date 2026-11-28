package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewProjectTemplateCapture(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	values := query["independentDefinitions"]
	if err != nil || len(values) > 1 || (len(values) == 1 && values[0] != "true" && values[0] != "false") {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "independentDefinitions must be a single true or false value")
	}
	preview, err := s.storage.PreviewProjectTemplateCapture(ctx, actor, ctx.Vars().Get("projectId"), query.Get("independentDefinitions") == "true")
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (s service) templateDrafts(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.TemplateDrafts(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.ProjectTemplateDraftSummary{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.ProjectTemplateDraftSummary]{Items: items})
}

func (s service) templateDraft(ctx kratoshttp.Context, actor store.Principal) error {
	draft, err := s.storage.TemplateDraft(ctx, actor, ctx.Vars().Get("templateId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (s service) saveTemplateDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.SaveProjectTemplateDraftInput](ctx, maxConfigJSONBody, validateTemplateDraftJSON)
	if !ok {
		return nil
	}
	if input.DraftRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current template draft revision")
	}
	if input.ProjectID != "" && !validIdentifier(input.ProjectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid source project identifier")
	}
	if input.SpaceReleaseRevision != nil && (*input.SpaceReleaseRevision < 1 || input.ProjectID != "") {
		return writeError(ctx, http.StatusBadRequest, "invalid_template_source", "supply a positive space release revision without a source project")
	}
	draft, err := s.storage.SaveTemplateDraft(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func validateTemplateDraftJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "draftRevision", "name", "description", "projectId", "capturePreviewHash", "spaceReleaseRevision", "spaceConfiguration", "modules", "taskTemplates", "sharedViews", "automationTemplates", "recordNumberSeries"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "capturePreviewHash" {
			return validateTemplateCapturePreviewHashJSON(value)
		}
		if name == "recordNumberSeries" {
			return validateRecordNumberSeriesJSON(value)
		}
		if name == "sharedViews" {
			var views []json.RawMessage
			if err := json.Unmarshal(value, &views); err != nil {
				return err
			}
			for _, view := range views {
				if err := validateSavedViewJSON(view, savedViewTemplate); err != nil {
					return err
				}
			}
		}
		if name != "automationTemplates" {
			decoder := json.NewDecoder(bytes.NewReader(value))
			decoder.UseNumber()
			if err := readConfigurationValue(decoder, 1); err != nil {
				return err
			}
			if name == "spaceConfiguration" {
				return validateDefinitionProperties(value)
			}
			return nil
		}
		return validateAutomationTemplatesJSON(value)
	})
}

func validateTemplateCapturePreviewHashJSON(raw json.RawMessage) error {
	var hash string
	if json.Unmarshal(raw, &hash) != nil || !validRecordPlanPreviewHash(hash) {
		return errors.New("invalid template capture preview hash")
	}
	return nil
}

func validateRecordNumberSeriesJSON(raw json.RawMessage) error {
	var series []json.RawMessage
	if err := json.Unmarshal(raw, &series); err != nil {
		return err
	}
	for _, definition := range series {
		if err := validateObjectProperties(definition, "id", "prefix", "typeIds"); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationTemplatesJSON(value json.RawMessage) error {
	var presets []json.RawMessage
	if err := json.Unmarshal(value, &presets); err != nil {
		return err
	}
	for _, preset := range presets {
		if err := validateAutomationTemplateJSON(preset); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationTemplateJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "id", "name", "trigger", "conditions", "action"); err != nil {
		return err
	}
	var trigger, matchConditions, action json.RawMessage
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "trigger":
			trigger = value
		case "conditions":
			matchConditions = value
			var conditions []json.RawMessage
			if err := json.Unmarshal(value, &conditions); err != nil {
				return err
			}
			for _, condition := range conditions {
				if err := validateObjectProperties(condition, "fieldId", "equals"); err != nil {
					return err
				}
			}
		case "action":
			action = value
		}
		return nil
	}); err != nil {
		return err
	}
	return validateAutomationAuthoringJSON(trigger, matchConditions, action)
}

// Field assignments use null to clear optional fields.
func validateFieldAssignmentsJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected a field assignment object")
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		id, ok := token.(string)
		if err != nil || !ok || !validIdentifier(id) || seen[id] {
			return errors.New("invalid or duplicate field assignment identifier")
		}
		seen[id] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if bytes.Equal(value, []byte("null")) {
			continue
		}
		valueDecoder := json.NewDecoder(bytes.NewReader(value))
		valueDecoder.UseNumber()
		if err := readConfigurationValue(valueDecoder, 5); err != nil {
			return err
		}
	}
	return nil
}

func readTemplateDraftRevision(ctx kratoshttp.Context) (int64, bool, error) {
	input, ok := readJSONWithValidator[struct {
		DraftRevision int64 `json:"draftRevision"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "draftRevision")
	})
	if !ok {
		return 0, false, nil
	}
	if input.DraftRevision < 1 {
		return 0, false, writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current template draft revision")
	}
	return input.DraftRevision, true, nil
}

func (s service) validateTemplateDraftPublication(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok, err := readTemplateDraftRevision(ctx)
	if !ok {
		return err
	}
	preview, err := s.storage.ValidateTemplateDraftPublication(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (s service) publishTemplateDraft(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok, err := readTemplateDraftRevision(ctx)
	if !ok {
		return err
	}
	release, err := s.storage.PublishTemplateDraft(ctx, actor, ctx.Vars().Get("templateId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}

func (s service) templateReleases(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.TemplateReleases(ctx, actor, ctx.Vars().Get("templateId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.Template{}
	}
	return ctx.JSON(http.StatusOK, templateList{Items: items})
}

func (s service) templateRelease(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive template release revision")
	}
	release, err := s.storage.TemplateRelease(ctx, actor, vars.Get("templateId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}
