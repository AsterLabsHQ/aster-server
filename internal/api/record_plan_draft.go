package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/store"
)

func (s service) recordPlanDraft(ctx kratoshttp.Context, actor store.Principal) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "plan draft takes no query parameters")
	}
	draft, err := s.storage.RecordPlanDraft(ctx, actor, projectID, recordID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func recordPlanDraftCommand[Input, Result any](s service, ctx kratoshttp.Context, actor store.Principal,
	validator func([]byte) error, operation func(context.Context, store.Principal, string, string, Input) (Result, error)) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[Input](ctx, maxRecordValueJSONBody, validator)
	if !ok {
		return nil
	}
	result, err := operation(ctx, actor, projectID, recordID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) saveRecordPlanDraft(ctx kratoshttp.Context, actor store.Principal) error {
	return recordPlanDraftCommand(s, ctx, actor, validateSaveRecordPlanDraftJSON, s.storage.SaveRecordPlanDraft)
}

func (s service) resetRecordPlanDraft(ctx kratoshttp.Context, actor store.Principal) error {
	return recordPlanDraftCommand(s, ctx, actor, func(raw []byte) error {
		_, err := recordPlanDraftJSON(raw)
		return err
	}, s.storage.ResetRecordPlanDraft)
}

func (s service) previewRecordPlanDraft(ctx kratoshttp.Context, actor store.Principal) error {
	return recordPlanDraftCommand(s, ctx, actor, func(raw []byte) error {
		return validateRecordPlanDraftReviewJSON(raw, false)
	}, s.storage.PreviewRecordPlanDraft)
}

func (s service) publishRecordPlanDraft(ctx kratoshttp.Context, actor store.Principal) error {
	return recordPlanDraftCommand(s, ctx, actor, func(raw []byte) error {
		return validateRecordPlanDraftReviewJSON(raw, true)
	}, s.storage.PublishRecordPlanDraft)
}

func recordPlanDraftJSON(raw []byte, properties ...string) (map[string]json.RawMessage, error) {
	if err := validateObjectProperties(raw, append([]string{"revision"}, properties...)...); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var revision string
	if json.Unmarshal(fields["revision"], &revision) != nil || !validRecordPlanPreviewHash(revision) {
		return nil, errors.New("a draft revision is required")
	}
	return fields, nil
}

func validateSaveRecordPlanDraftJSON(raw []byte) error {
	fields, err := recordPlanDraftJSON(raw, "changes")
	if err != nil {
		return err
	}
	return validateRecordPlanArray(fields["changes"], 551, func(raw json.RawMessage) error {
		if err := validateObjectProperties(raw, "rowId", "dates", "estimate", "plannedDuration", "assignees", "dependencies", "deliverables", "revert"); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "dates":
				return validateObjectProperties(value, "startDate", "dueDate")
			case "estimate":
				return validateObjectProperties(value, "minutes")
			case "plannedDuration":
				return validateObjectProperties(value, "workdays")
			case "dependencies":
				return validateRecordPlanArray(value, 100, func(entry json.RawMessage) error {
					return validatePlanDependencyJSON(entry, validPlanActivityID)
				})
			case "deliverables":
				return validatePlanDraftDeliverablesJSON(value)
			}
			return nil
		})
	})
}

func validatePlanDraftDeliverablesJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "fields", "links"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "links" {
			return validateRecordPlanArray(value, 40, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "relationId", "direction", "targetIds")
			})
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(value, &fields) != nil || fields == nil || len(fields) > 40 {
			return errors.New("deliverable fields require a bounded field map")
		}
		nullable := make([]string, 0, len(fields))
		for id := range fields {
			if !validIdentifier(id) {
				return errors.New("invalid deliverable field identifier")
			}
			nullable = append(nullable, id)
		}
		return validateObjectMembers(value, false, nil, nullable...)
	})
}

func validateRecordPlanDraftReviewJSON(raw []byte, publishing bool) error {
	allowed := []string{"direction"}
	if publishing {
		allowed = append(allowed, "previewHash", "createBaseline")
	}
	fields, err := recordPlanDraftJSON(raw, allowed...)
	if err != nil {
		return err
	}
	if value, present := fields["direction"]; present {
		var direction string
		if json.Unmarshal(value, &direction) != nil || (direction != "forward" && direction != "backward") {
			return errors.New("draft preview direction must be forward or backward")
		}
	}
	if publishing {
		var hash string
		if json.Unmarshal(fields["previewHash"], &hash) != nil || !validRecordPlanPreviewHash(hash) {
			return errors.New("a valid draft preview hash is required")
		}
		if value, present := fields["createBaseline"]; present {
			if err := planningapi.ValidateCreatePlanBaselineJSON(value); err != nil {
				return err
			}
		}
	}
	return nil
}
