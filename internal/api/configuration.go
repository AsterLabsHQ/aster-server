package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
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
	if input.SpaceID != "" && !validIdentifier(input.SpaceID) {
		return &store.Error{Status: http.StatusBadRequest, Code: "invalid_identifier", Message: "invalid space identifier"}
	}
	if input.TemplateRevision < 0 || (input.TemplateRevision > 0 && input.TemplateID == "") {
		return &store.Error{Status: http.StatusBadRequest, Code: "invalid_template_revision", Message: "supply a positive template revision with a template identifier"}
	}
	if input.SpaceReleaseRevision < 0 || (input.SpaceReleaseRevision > 0 && (input.SpaceID == "" || input.TemplateID != "")) {
		return &store.Error{Status: http.StatusBadRequest, Code: "invalid_space_release_source", Message: "use a positive release revision with a space ID and omit templateId"}
	}
	return nil
}

func validateCreateProjectJSON(raw []byte) error {
	return validateProjectCreationJSON(raw, true)
}

func validateProjectCreationJSON(raw []byte, allowPreviewHash bool) error {
	properties := []string{"name", "templateId", "templateRevision", "templateParts", "includeSampleData", "spaceId", "spaceReleaseRevision", "groupMappings", "crossProjectDateRuleBindings"}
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
			return validateProjectCrossProjectDateRuleBindingArray(value)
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

func (s service) previewProjectSpaceRelease(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("releaseRevision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive space release revision")
	}
	result, err := s.storage.PreviewProjectSpaceRelease(ctx, actor, vars.Get("projectId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) adoptProjectSpaceRelease(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		ExpectedRevision int64 `json:"expectedRevision"`
		ReleaseRevision  int64 `json:"releaseRevision"`
	}](ctx)
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 || input.ReleaseRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply positive project and space release revisions")
	}
	result, err := s.storage.AdoptProjectSpaceRelease(ctx, actor, ctx.Vars().Get("projectId"), input.ExpectedRevision, input.ReleaseRevision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) publishConfig(ctx kratoshttp.Context, actor store.Principal) error {
	var typeAvailabilitySpecified map[int]bool
	input, ok := readJSONWithValidator[store.ProjectConfig](ctx, maxConfigJSONBody, func(raw []byte) error {
		return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
			if name == "recordnumberseries" {
				return validateRecordNumberSeriesJSON(value)
			}
			if strings.EqualFold(name, "types") {
				if typeAvailabilitySpecified != nil {
					return errors.New("duplicate project types")
				}
				var err error
				typeAvailabilitySpecified, err = projectTypeAvailabilityProperties(value)
				return err
			}
			if !strings.EqualFold(name, "automationtemplates") {
				return nil
			}
			if name != "automationtemplates" {
				return errors.New("invalid automation template property")
			}
			return validateAutomationTemplatesJSON(value)
		})
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.Types == nil || input.Relations == nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_configuration", "supply a revision, types and relations")
	}
	input.TypeAvailabilitySpecified = typeAvailabilitySpecified
	result, err := s.storage.PublishConfig(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// Preserve explicit availability and validate newer type properties that
// cannot use the legacy decoder's treatment of aliases, duplicates or null.
func projectTypeAvailabilityProperties(raw json.RawMessage) (map[int]bool, error) {
	var types []json.RawMessage
	if err := json.Unmarshal(raw, &types); err != nil {
		return nil, err
	}
	specified := make(map[int]bool)
	for i, kind := range types {
		var fieldsSpecified, trackingSpecified, actionPolicySpecified, strictActionSpecified, scheduleSpecified bool
		decoder := json.NewDecoder(bytes.NewReader(kind))
		start, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		if start != json.Delim('{') {
			continue
		}
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				return nil, err
			}
			name, ok := token.(string)
			if !ok {
				continue
			}
			if strings.EqualFold(name, "fields") {
				if fieldsSpecified {
					return nil, errors.New("duplicate project type fields")
				}
				fieldsSpecified = true
				fieldDecoder := json.NewDecoder(bytes.NewReader(value))
				fieldDecoder.UseNumber()
				if err := readConfigurationValue(fieldDecoder, 0); err != nil {
					return nil, err
				}
				if err := validateFieldDefinitionHelpLinks(value); err != nil {
					return nil, err
				}
				if err := validateFieldFormulaRollups(value); err != nil {
					return nil, err
				}
				continue
			}
			if strings.EqualFold(name, "workTimeTracking") {
				if name != "workTimeTracking" || trackingSpecified {
					return nil, errors.New("invalid work time tracking property")
				}
				if err := validateWorkTimeTrackingMode(value); err != nil {
					return nil, err
				}
				trackingSpecified = true
				continue
			}
			if strings.EqualFold(name, "actionPolicy") {
				hasStrictAction, err := validateStrictWorkItemActionRules(value)
				if err != nil {
					return nil, err
				}
				if actionPolicySpecified && (hasStrictAction || strictActionSpecified) {
					return nil, errors.New("duplicate work item action policy")
				}
				actionPolicySpecified, strictActionSpecified = true, hasStrictAction
				continue
			}
			if strings.EqualFold(name, "overallSchedule") {
				if name != "overallSchedule" || scheduleSpecified {
					return nil, errors.New("invalid work item overall schedule property")
				}
				if err := validateOverallScheduleJSON(value); err != nil {
					return nil, err
				}
				scheduleSpecified = true
				continue
			}
			if !strings.EqualFold(name, "disabled") {
				continue
			}
			if name != "disabled" || specified[i] || (string(value) != "true" && string(value) != "false") {
				return nil, errors.New("invalid work item type availability property")
			}
			specified[i] = true
		}
	}
	return specified, nil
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
			case "projectId", "spaceReleaseRevision":
				otherSource = true
			case "capturePreviewHash":
				return validateTemplateCapturePreviewHashJSON(value)
			case "spaceId", "name", "description", "draftOnly", "independentDefinitions":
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
	} else if (input.IndependentDefinitions && !input.DraftOnly) ||
		(input.ProjectID == "" && (!validIdentifier(input.SpaceID) || input.SpaceReleaseRevision < 0 ||
			(input.SpaceReleaseRevision == 0 && !input.IndependentDefinitions))) ||
		(input.ProjectID != "" && (input.SpaceID != "" || input.SpaceReleaseRevision != 0)) {
		return writeError(ctx, http.StatusBadRequest, "invalid_template_source", "supply a source project, a shared space release, or an independent template draft in a space")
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
