package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type recordNodePersonalPlanBody struct {
	RecordRevision store.WorkItemRevision         `json:"recordRevision"`
	Revision       store.NodePersonalPlanRevision `json:"revision"`
	Mode           string                         `json:"mode"`
	Schedule       json.RawMessage                `json:"schedule"`
}

func (s service) getRecordNodePersonalPlan(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID, nodeID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(nodeID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or workflow node identifier")
	}
	plan, err := s.storage.GetRecordNodePersonalPlan(ctx, actor, projectID, recordID, nodeID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, plan)
}

func (s service) updateRecordNodePersonalPlan(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, recordID, nodeID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) || !validIdentifier(nodeID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project, work item or workflow node identifier")
	}
	body, ok := readJSONWithValidator[recordNodePersonalPlanBody](ctx, maxJSONBody, validateRecordNodePersonalPlanJSON)
	if !ok {
		return nil
	}
	input := store.UpdateRecordNodePersonalPlanInput{
		RecordRevision: body.RecordRevision, Revision: body.Revision, Mode: body.Mode, ScheduleSet: body.Schedule != nil,
	}
	if input.ScheduleSet {
		if err := json.Unmarshal(body.Schedule, &input.Schedule); err != nil {
			writeJSONError(ctx, err)
			return nil
		}
	}
	plan, err := s.storage.UpdateRecordNodePersonalPlan(ctx, actor, projectID, recordID, nodeID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, plan)
}

func validateRecordNodePersonalPlanJSON(raw []byte) error {
	var hasMode bool
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "recordRevision", "revision":
			return nil
		case "mode":
			hasMode = true
			return nil
		case "schedule":
			if string(value) == "null" {
				return nil
			}
			return validateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		default:
			return errors.New("unknown object property")
		}
	}, "schedule"); err != nil {
		return err
	}
	var body recordNodePersonalPlanBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	if !body.RecordRevision.Valid() || !body.Revision.Valid() || hasMode == (body.Schedule != nil) {
		return errors.New("revisions and exactly one change are required")
	}
	if hasMode && body.Mode != store.NodeScheduleModeNodeTotal && body.Mode != store.NodeScheduleModePerPerson && body.Mode != store.NodeScheduleModeDynamic {
		return errors.New("unknown node planning mode")
	}
	if body.Schedule != nil {
		var schedule *store.Schedule
		if err := json.Unmarshal(body.Schedule, &schedule); err != nil {
			return err
		}
		if schedule != nil && schedule.StartDate == "" && schedule.DueDate == "" && schedule.EstimateMinutes == nil {
			return errors.New("a schedule requires a date or an estimate")
		}
	}
	return nil
}
