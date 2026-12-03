package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listCrossProjectPlanDependencies(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	paging, ok := readCrossProjectPlanPage(ctx)
	if !ok {
		return nil
	}
	input := store.CrossProjectPlanDependencyQuery{Limit: paging.Limit, Cursor: paging.Cursor}
	result, err := s.storage.ListCrossProjectPlanDependencies(ctx, actor, projectID, rootID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readCrossProjectPlanPage(ctx kratoshttp.Context) (store.RecordPageQuery, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return store.RecordPageQuery{}, false
	}
	for name := range values {
		if name != "limit" && name != "cursor" {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown cross-project plan query parameter")
			return store.RecordPageQuery{}, false
		}
	}
	return readRecordPageValues(ctx, values, 512)
}

func (s service) updateCrossProjectPlanDependency(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	projectID, rootID := vars.Get("projectId"), vars.Get("recordId")
	if !validIdentifier(projectID) || !store.ValidWorkItemID(rootID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or work item identifier")
	}
	input, ok := readJSONWithValidator[store.UpdateCrossProjectPlanDependencyInput](ctx, maxJSONBody, validateCrossProjectPlanDependencyJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.UpdateCrossProjectPlanDependency(ctx, actor, projectID, rootID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateCrossProjectPlanDependencyJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "targetId", "predecessor", "kind", "remove", "scheduleLinked"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validateObjectProperties(fields["predecessor"], "projectId", "rootRecordId", "activityId"); err != nil {
		return err
	}
	var input store.UpdateCrossProjectPlanDependencyInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	peer := input.Predecessor
	if !input.Revision.Valid() || !validPlanActivityID(input.TargetID) ||
		!validIdentifier(peer.ProjectID) || !store.ValidWorkItemID(peer.RootRecordID) || !validPlanActivityID(peer.ActivityID) {
		return errors.New("plan endpoint identifiers and target revision are required")
	}
	if input.Remove {
		if _, supplied := fields["kind"]; supplied {
			return errors.New("dependency removal does not take a kind")
		}
		if _, supplied := fields["scheduleLinked"]; supplied {
			return errors.New("dependency removal does not take schedule linkage")
		}
		return nil
	}
	if input.Kind == "finish_to_finish" || input.Kind == "finish_to_start" {
		return nil
	}
	return errors.New("choose finish to finish or finish to start")
}
