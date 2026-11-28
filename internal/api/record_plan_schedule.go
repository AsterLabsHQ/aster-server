package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) discoverRecordPlanScheduleScope(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "schedule scope discovery takes no query parameters")
	}
	scope, err := s.storage.DiscoverRecordPlanScheduleScope(ctx, actor, projectID, recordID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, scope)
}

func (s service) previewRecordPlanSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.RecordPlanScheduleInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordPlanScheduleJSON(raw, false)
	})
	if !ok {
		return nil
	}
	preview, err := s.storage.PreviewRecordPlanSchedule(ctx, actor, projectID, recordID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (s service) applyRecordPlanSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.ApplyRecordPlanScheduleInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordPlanScheduleJSON(raw, true)
	})
	if !ok {
		return nil
	}
	result, err := s.storage.ApplyRecordPlanSchedule(ctx, actor, projectID, recordID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) undoRecordPlanSchedule(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[struct {
		ApplicationID string `json:"applicationId"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "applicationId")
	})
	if !ok {
		return nil
	}
	if !validIdentifier(input.ApplicationID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid schedule application identifier")
	}
	result, err := s.storage.UndoRecordPlanSchedule(ctx, actor, projectID, recordID, input.ApplicationID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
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
			return validateRecordPlanArray(value, 551, validateRecordPlanScheduleDurationJSON)
		case "fixedRowIds":
			return validateRecordPlanArray(value, 551, validateRecordPlanScheduleRowJSON)
		}
		return nil
	})
}

func validRecordPlanPreviewHash(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 64 && strings.ToLower(value) == value && err == nil
}

func validateRecordPlanScheduleRowJSON(raw json.RawMessage) error {
	var id string
	if json.Unmarshal(raw, &id) != nil || !validPlanActivityID(id) {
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
	if json.Unmarshal(raw, &change) != nil || !validPlanActivityID(change.RowID) {
		return errors.New("a valid plan activity row is required")
	}
	if err := change.validate(change.RowID); err != nil {
		return err
	}
	if len(change.KeepRowIDs) > 0 {
		return validateRecordPlanArray(change.KeepRowIDs, 550, validateRecordPlanScheduleRowJSON)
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
	var schedule store.Schedule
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
	var input store.RecordPlanScheduleDuration
	if json.Unmarshal(raw, &input) != nil || !validPlanActivityID(input.RowID) || input.Workdays < 1 || input.Workdays > 366 {
		return errors.New("activity row and workdays between 1 and 366 are required")
	}
	return nil
}
