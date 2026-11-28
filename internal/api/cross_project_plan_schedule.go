package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"ones.local/backend/internal/store"
)

const maxCrossProjectPlanScheduleJSONBody = 1 << 19

func (s service) previewCrossProjectPlanSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossProjectPlanScheduleInput](ctx, maxCrossProjectPlanScheduleJSONBody, func(raw []byte) error {
		return validateCrossProjectPlanScheduleJSON(raw, false)
	})
	if !ok {
		return nil
	}
	result, err := s.storage.PreviewCrossProjectPlanSchedule(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) applyCrossProjectPlanSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ApplyCrossProjectPlanScheduleInput](ctx, maxCrossProjectPlanScheduleJSONBody, func(raw []byte) error {
		return validateCrossProjectPlanScheduleJSON(raw, true)
	})
	if !ok {
		return nil
	}
	result, err := s.storage.ApplyCrossProjectPlanSchedule(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) undoCrossProjectPlanSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		ApplicationID string `json:"applicationId"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "applicationId")
	})
	if !ok {
		return nil
	}
	id, err := uuid.Parse(input.ApplicationID)
	if err != nil || id.String() != input.ApplicationID {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid cross-project schedule application identifier")
	}
	result, err := s.storage.UndoCrossProjectPlanSchedule(ctx, actor, input.ApplicationID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateCrossProjectPlanScheduleJSON(raw []byte, applying bool) error {
	allowed := []string{"plans", "anchorDate", "direction", "fixed", "durations", "change"}
	if applying {
		allowed = append(allowed, "previewHash")
	}
	if err := validateObjectProperties(raw, allowed...); err != nil {
		return err
	}
	var input store.ApplyCrossProjectPlanScheduleInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if input.Direction != "forward" && input.Direction != "backward" {
		return errors.New("schedule direction is required")
	}
	if input.Change == nil && !validRecordPlanDate(input.AnchorDate) {
		return errors.New("anchor date is required for a whole plan schedule")
	}
	if applying && !validRecordPlanPreviewHash(input.PreviewHash) {
		return errors.New("a valid preview hash is required")
	}
	if len(input.Plans) < 2 {
		return errors.New("at least two plan roots are required")
	}
	for _, plan := range input.Plans {
		if !validIdentifier(plan.ProjectID) || !store.ValidWorkItemID(plan.RecordID) {
			return errors.New("valid plan root identifiers are required")
		}
	}
	for _, activity := range input.Fixed {
		if err := validateCrossProjectScheduleActivity(activity); err != nil {
			return err
		}
	}
	for _, duration := range input.Durations {
		if err := validateCrossProjectScheduleActivity(duration.CrossProjectPlanEndpoint); err != nil || duration.Workdays < 1 || duration.Workdays > 366 {
			return errors.New("a valid activity and 1 to 366 workdays are required")
		}
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if input.Change != nil && (name == "anchorDate" || name == "durations" || name == "fixed") {
			return errors.New("activity changes cannot include whole plan scheduling options")
		}
		switch name {
		case "change":
			return validateCrossProjectPlanScheduleChangeJSON(value)
		case "plans":
			return validateRecordPlanArray(value, 8, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "projectId", "recordId")
			})
		case "fixed":
			return validateRecordPlanArray(value, 551, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "projectId", "rootRecordId", "activityId")
			})
		case "durations":
			return validateRecordPlanArray(value, 551, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "projectId", "rootRecordId", "activityId", "workdays")
			})
		}
		return nil
	})
}

func validateCrossProjectPlanScheduleChangeJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "projectId", "rootRecordId", "activityId", "date", "workdays", "plannedDuration", "keep", "schedule", "expectedRecordRevision", "expectedPlanRevision"); err != nil {
		return err
	}
	var change struct {
		store.CrossProjectPlanEndpoint
		recordPlanScheduleChangeOriginJSON
		Keep json.RawMessage `json:"keep"`
	}
	if err := json.Unmarshal(raw, &change); err != nil {
		return err
	}
	if err := validateCrossProjectScheduleActivity(change.CrossProjectPlanEndpoint); err != nil {
		return err
	}
	if err := change.validate(change.ActivityID); err != nil {
		return err
	}
	if len(change.Keep) > 0 {
		return validateRecordPlanArray(change.Keep, 550, func(raw json.RawMessage) error {
			if err := validateObjectProperties(raw, "projectId", "rootRecordId", "activityId"); err != nil {
				return err
			}
			var endpoint store.CrossProjectPlanEndpoint
			if err := json.Unmarshal(raw, &endpoint); err != nil {
				return err
			}
			return validateCrossProjectScheduleActivity(endpoint)
		})
	}
	return nil
}

func validateCrossProjectScheduleActivity(activity store.CrossProjectPlanEndpoint) error {
	if !validIdentifier(activity.ProjectID) || !store.ValidWorkItemID(activity.RootRecordID) || !validPlanActivityID(activity.ActivityID) {
		return errors.New("valid plan activity identifiers are required")
	}
	return nil
}
