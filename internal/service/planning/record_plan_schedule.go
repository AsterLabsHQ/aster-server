package planning

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// ValidRecordPlanPreviewHash reports whether value is a canonical 64-char lowercase hex SHA-256 hash.
func ValidRecordPlanPreviewHash(value string) bool {
	return validRecordPlanPreviewHash(value)
}

// RecordPlanScheduleRoutes returns the 7 single-project and cross-project
// schedule routes in exact router registration order.
func (h *Handler) RecordPlanScheduleRoutes() []ActorRoute {
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/cross-project-plan-schedules:preview",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.previewCrossProjectPlanSchedule,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/cross-project-plan-schedules:apply",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.applyCrossProjectPlanSchedule,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/cross-project-plan-schedules:undo",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.undoCrossProjectPlanSchedule,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodGet,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule-scope",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.discoverRecordPlanScheduleScope,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:preview",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.previewRecordPlanSchedule,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:apply",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.applyRecordPlanSchedule,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:      http.MethodPost,
				Path:        "/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:undo",
				Credentials: authz.MemberCredentials,
			},
			Handler: h.undoRecordPlanSchedule,
		},
	}
}

func (h *Handler) discoverRecordPlanScheduleScope(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "schedule scope discovery takes no query parameters", nil)
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan schedule service not configured"))
	}
	scope, err := h.planSchedule.DiscoverRecordPlanScheduleScope(ctx, actor, projectID, recordID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, scope)
}

func (h *Handler) previewRecordPlanSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.RecordPlanScheduleInput
	if !h.readJSONWithValidator(ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordPlanScheduleJSON(raw, false)
	}, &input) {
		return nil
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan schedule service not configured"))
	}
	preview, err := h.planSchedule.PreviewRecordPlanSchedule(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (h *Handler) applyRecordPlanSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input planningbiz.ApplyRecordPlanScheduleInput
	if !h.readJSONWithValidator(ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordPlanScheduleJSON(raw, true)
	}, &input) {
		return nil
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan schedule service not configured"))
	}
	result, err := h.planSchedule.ApplyRecordPlanSchedule(ctx, actor, projectID, recordID, input)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) undoRecordPlanSchedule(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier", nil)
	}
	var input struct {
		ApplicationID string `json:"applicationId"`
	}
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "applicationId")
	}, &input) {
		return nil
	}
	if !validIdentifier(input.ApplicationID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid schedule application identifier", nil)
	}
	if h.planSchedule == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("record plan schedule service not configured"))
	}
	result, err := h.planSchedule.UndoRecordPlanSchedule(ctx, actor, projectID, recordID, input.ApplicationID)
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordPlanScheduleJSON(raw []byte, applying bool) error {
	allowed := []string{"anchorDate", "direction", "durations", "fixedRowIds", "change", "containNodeId", "milestoneNodeId"}
	if applying {
		allowed = append(allowed, "previewHash")
	}
	if err := validateObjectProperties(raw, allowed...); err != nil {
		return err
	}
	var input struct {
		AnchorDate      string          `json:"anchorDate"`
		Direction       string          `json:"direction"`
		PreviewHash     string          `json:"previewHash"`
		Change          json.RawMessage `json:"change"`
		ContainNodeID   *string         `json:"containNodeId"`
		MilestoneNodeID json.RawMessage `json:"milestoneNodeId"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if applying && !validRecordPlanPreviewHash(input.PreviewHash) {
		return errors.New("a valid preview hash is required")
	}
	if len(input.MilestoneNodeID) != 0 {
		var nodeID string
		if json.Unmarshal(input.MilestoneNodeID, &nodeID) != nil || !validIdentifier(nodeID) {
			return errors.New("a valid milestone node identifier is required")
		}
		milestoneOptions := []string{"milestoneNodeId", "durations", "fixedRowIds"}
		if applying {
			milestoneOptions = append(milestoneOptions, "previewHash")
		}
		if err := validateObjectProperties(raw, milestoneOptions...); err != nil {
			return err
		}
	} else if input.ContainNodeID != nil {
		if !validIdentifier(*input.ContainNodeID) {
			return errors.New("a valid node identifier is required")
		}
		if applying {
			return validateObjectProperties(raw, "containNodeId", "previewHash")
		}
		return validateObjectProperties(raw, "containNodeId")
	} else {
		if input.Direction != "forward" && input.Direction != "backward" {
			return errors.New("schedule direction is required")
		}
		if len(input.Change) == 0 && !validRecordPlanDate(input.AnchorDate) {
			return errors.New("anchor date is required for a whole plan schedule")
		}
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if len(input.Change) != 0 && (name == "anchorDate" || name == "durations" || name == "fixedRowIds") {
			return errors.New("activity changes cannot include whole plan scheduling options")
		}
		switch name {
		case "change":
			return validateRecordPlanScheduleChangeJSON(value)
		case "durations":
			return ValidateRecordPlanArray(value, 551, validateRecordPlanScheduleDurationJSON)
		case "fixedRowIds":
			return ValidateRecordPlanArray(value, 551, validateRecordPlanScheduleRowJSON)
		}
		return nil
	})
}

func validateRecordPlanScheduleRowJSON(raw json.RawMessage) error {
	var id string
	if json.Unmarshal(raw, &id) != nil || !ValidPlanActivityID(id) {
		return errors.New("invalid plan activity identifier")
	}
	return nil
}

func validRecordPlanDate(value string) bool {
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() >= 1
}

type recordPlanScheduleChangeOriginJSON struct {
	Date                   *string         `json:"date"`
	Workdays               *int            `json:"workdays"`
	PlannedDuration        json.RawMessage `json:"plannedDuration"`
	Schedule               json.RawMessage `json:"schedule"`
	ExpectedRecordRevision *int64          `json:"expectedRecordRevision"`
	ExpectedPlanRevision   *int64          `json:"expectedPlanRevision"`
}

func validateRecordPlanScheduleChangeJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "rowId", "date", "workdays", "plannedDuration", "keepRowIds", "schedule", "expectedRecordRevision", "expectedPlanRevision"); err != nil {
		return err
	}
	var change struct {
		recordPlanScheduleChangeOriginJSON
		RowID      string          `json:"rowId"`
		KeepRowIDs json.RawMessage `json:"keepRowIds"`
	}
	if json.Unmarshal(raw, &change) != nil || !ValidPlanActivityID(change.RowID) {
		return errors.New("a valid plan activity row is required")
	}
	if err := change.validate(change.RowID); err != nil {
		return err
	}
	if len(change.KeepRowIDs) > 0 {
		return ValidateRecordPlanArray(change.KeepRowIDs, 550, validateRecordPlanScheduleRowJSON)
	}
	return nil
}

func (change recordPlanScheduleChangeOriginJSON) validate(activityID string) error {
	if len(change.PlannedDuration) > 0 {
		if change.Workdays != nil || len(change.Schedule) > 0 || change.ExpectedRecordRevision != nil || change.ExpectedPlanRevision != nil ||
			(change.Date != nil && !validRecordPlanDate(*change.Date)) {
			return errors.New("a planned duration can specify a date and excludes temporary workdays and an exact schedule")
		}
		if err := validateObjectProperties(change.PlannedDuration, "workdays"); err != nil {
			return err
		}
		var duration struct {
			Workdays json.RawMessage `json:"workdays"`
		}
		if err := json.Unmarshal(change.PlannedDuration, &duration); err != nil {
			return err
		}
		if len(duration.Workdays) != 0 {
			var workdays int
			if json.Unmarshal(duration.Workdays, &workdays) != nil || workdays < 1 || workdays > 366 {
				return errors.New("planned duration workdays must be an integer from 1 through 366")
			}
		}
		return nil
	}
	if len(change.Schedule) > 0 {
		if change.Date != nil || change.Workdays != nil ||
			change.ExpectedRecordRevision == nil || *change.ExpectedRecordRevision < 1 ||
			(change.ExpectedPlanRevision == nil && strings.HasPrefix(activityID, "node:")) ||
			(change.ExpectedPlanRevision != nil && *change.ExpectedPlanRevision < 0) {
			return errors.New("an exact schedule requires valid revision guards and excludes date and workdays")
		}
		return validateRecordPlanScheduleExactJSON(change.Schedule)
	}
	if change.ExpectedRecordRevision != nil || change.ExpectedPlanRevision != nil ||
		(change.Date == nil && change.Workdays == nil) || (change.Date != nil && !validRecordPlanDate(*change.Date)) ||
		(change.Workdays != nil && (*change.Workdays < 1 || *change.Workdays > 366)) {
		return errors.New("a valid date or workday duration is required without an exact schedule")
	}
	return nil
}

func validateRecordPlanScheduleExactJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "startDate", "dueDate", "estimateMinutes"); err != nil {
		return err
	}
	var schedule planningbiz.Schedule
	if json.Unmarshal(raw, &schedule) != nil || !validRecordPlanDate(schedule.StartDate) ||
		!validRecordPlanDate(schedule.DueDate) || schedule.DueDate < schedule.StartDate ||
		(schedule.EstimateMinutes != nil && (*schedule.EstimateMinutes < 0 || *schedule.EstimateMinutes > 525600)) {
		return errors.New("an exact schedule requires ordered start and due dates and a valid estimate")
	}
	return nil
}

func validateRecordPlanScheduleDurationJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "rowId", "workdays"); err != nil {
		return err
	}
	var input planningbiz.RecordPlanScheduleDuration
	if json.Unmarshal(raw, &input) != nil || !ValidPlanActivityID(input.RowID) || input.Workdays < 1 || input.Workdays > 366 {
		return errors.New("activity row and workdays between 1 and 366 are required")
	}
	return nil
}
