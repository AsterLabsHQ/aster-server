package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

const maxCrossProjectPlanScheduleJSONBody = 1 << 19

func (h *Handler) previewCrossProjectPlanSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var input planningbiz.CrossProjectPlanScheduleInput
	if !h.readJSONWithValidator(ctx, maxCrossProjectPlanScheduleJSONBody, func(raw []byte) error {
		return validateCrossProjectPlanScheduleJSON(raw, false)
	}, &input) {
		return nil
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan schedule service not configured"))
	}
	result, err := h.planSchedule.PreviewCrossProjectPlanSchedule(ctx, actor, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) applyCrossProjectPlanSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var input planningbiz.ApplyCrossProjectPlanScheduleInput
	if !h.readJSONWithValidator(ctx, maxCrossProjectPlanScheduleJSONBody, func(raw []byte) error {
		return validateCrossProjectPlanScheduleJSON(raw, true)
	}, &input) {
		return nil
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan schedule service not configured"))
	}
	result, err := h.planSchedule.ApplyCrossProjectPlanSchedule(ctx, actor, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) undoCrossProjectPlanSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var input struct {
		ApplicationID string `json:"applicationId"`
	}
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "applicationId")
	}, &input) {
		return nil
	}
	id, err := uuid.Parse(input.ApplicationID)
	if err != nil || id.String() != input.ApplicationID {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid cross-project schedule application identifier", nil)
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("cross-project plan schedule service not configured"))
	}
	result, err := h.planSchedule.UndoCrossProjectPlanSchedule(ctx, actor, input.ApplicationID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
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
	var input planningbiz.ApplyCrossProjectPlanScheduleInput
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
		if !validIdentifier(plan.ProjectID) || !planningmodel.ValidWorkItemID(plan.RecordID) {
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
			return ValidateRecordPlanArray(value, 8, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "projectId", "recordId")
			})
		case "fixed":
			return ValidateRecordPlanArray(value, 551, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "projectId", "rootRecordId", "activityId")
			})
		case "durations":
			return ValidateRecordPlanArray(value, 551, func(entry json.RawMessage) error {
				return validateObjectProperties(entry, "projectId", "rootRecordId", "activityId", "workdays")
			})
		}
		return nil
	})
}

func validateCrossProjectPlanScheduleChangeJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "projectId", "rootRecordId", "activityId", "date", "workdays", "plannedDuration", "keep", "schedule", "expectedScheduleRevision", "expectedScopeRevision"); err != nil {
		return err
	}
	var change struct {
		planningmodel.CrossProjectPlanEndpoint
		recordPlanScheduleChangeOriginJSON
		ExpectedScopeRevision *planningmodel.ScheduleRevision `json:"expectedScopeRevision"`
		Keep                  json.RawMessage                 `json:"keep"`
	}
	if err := json.Unmarshal(raw, &change); err != nil {
		return err
	}
	if err := validateCrossProjectScheduleActivity(change.CrossProjectPlanEndpoint); err != nil {
		return err
	}
	if err := change.validate(); err != nil {
		return err
	}
	if (len(change.Schedule) > 0 && (change.ExpectedScopeRevision == nil || !change.ExpectedScopeRevision.Valid())) ||
		(len(change.Schedule) == 0 && change.ExpectedScopeRevision != nil) {
		return errors.New("a joint scope revision is required only with an exact schedule")
	}
	if len(change.Keep) > 0 {
		return ValidateRecordPlanArray(change.Keep, 550, func(raw json.RawMessage) error {
			if err := validateObjectProperties(raw, "projectId", "rootRecordId", "activityId"); err != nil {
				return err
			}
			var endpoint planningmodel.CrossProjectPlanEndpoint
			if err := json.Unmarshal(raw, &endpoint); err != nil {
				return err
			}
			return validateCrossProjectScheduleActivity(endpoint)
		})
	}
	return nil
}
