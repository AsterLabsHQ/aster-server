package views

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/viewscontract"
)

func (h *WriteHandler) PanoramaViews(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	items, err := h.service.PanoramaViews(ctx, actor)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []viewscontract.PanoramaView{}
	}
	return ctx.JSON(http.StatusOK, itemList[viewscontract.PanoramaView]{Items: items})
}

func (h *WriteHandler) PanoramaView(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	item, err := h.service.PanoramaView(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *WriteHandler) CreatePanoramaView(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.PanoramaViewInput
	if !h.hooks.ReadJSON(ctx, h.hooks.PanoramaViewJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validatePanoramaViewJSON(raw, true)
	}) {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	item, err := h.service.CreatePanoramaView(ctx, actor, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, item)
}

func (h *WriteHandler) UpdatePanoramaView(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.PanoramaViewEditInput
	if !h.hooks.ReadJSON(ctx, h.hooks.PanoramaViewJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validatePanoramaViewJSON(raw, false)
	}) {
		return nil
	}
	if !viewscontract.ValidPanoramaSettingsRevision(input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	item, err := h.service.UpdatePanoramaView(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *WriteHandler) PanoramaViewAccess(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	access, err := h.service.PanoramaViewAccess(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (h *WriteHandler) UpdatePanoramaViewAccess(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.PanoramaViewAccessInput
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateViewAccessJSON(raw, "space", true)
	}) {
		return nil
	}
	if !viewscontract.ValidPanoramaViewAccessRevision(input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view access revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	access, err := h.service.UpdatePanoramaViewAccess(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (h *WriteHandler) DeletePanoramaView(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current view revision")
	}
	revision := viewscontract.PanoramaSettingsRevision(query.Get("revision"))
	if !viewscontract.ValidPanoramaSettingsRevision(revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	if err := h.service.DeletePanoramaView(ctx, actor, ctx.Vars().Get("viewId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) PanoramaViewRecycleBin(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	page, err := h.service.PanoramaViewRecycleBin(ctx, actor, ctx.Vars().Get("spaceId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []viewscontract.PanoramaViewRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *WriteHandler) RestorePanoramaViewFromRecycleBin(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input struct {
		Revision *viewscontract.PanoramaRecycleRevision `json:"revision"`
	}
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision")
	}) {
		return nil
	}
	if input.Revision == nil {
		h.hooks.WriteJSONError(ctx, errors.New("revision is required"))
		return nil
	}
	if !viewscontract.ValidPanoramaRecycleRevision(*input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current deleted view revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	entry, err := h.service.RestorePanoramaViewFromRecycleBin(ctx, actor, vars.Get("spaceId"), vars.Get("viewId"), *input.Revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *WriteHandler) UpdatePanoramaViewMembership(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.PanoramaViewMembershipInput
	if !h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, h.hooks.validatePanoramaViewMembershipJSON) {
		return nil
	}
	if !viewscontract.ValidPanoramaSettingsRevision(input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if len(input.AddRecords)+len(input.RemoveRecords) == 0 || !validPanoramaMembershipEdit(input.AddRecords, input.RemoveRecords) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_panorama_view_membership", "supply 1 to 500 distinct project and work item references across addRecords and removeRecords")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	view, err := h.service.UpdatePanoramaViewMembership(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, view)
}

func (h *WriteHandler) PanoramaWorkloadViewPins(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	items, err := h.service.PanoramaWorkloadViewPins(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []viewscontract.PanoramaWorkloadViewPin{}
	}
	return ctx.JSON(http.StatusOK, itemList[viewscontract.PanoramaWorkloadViewPin]{Items: items})
}

func (h *WriteHandler) PinPanoramaWorkloadView(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "pinning a workload view takes no request body")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	item, err := h.service.PinPanoramaWorkloadView(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *WriteHandler) UnpinPanoramaWorkloadView(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_request_body", "unpinning a workload view takes no request body")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	if err := h.service.UnpinPanoramaWorkloadView(ctx, actor, ctx.Vars().Get("viewId")); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) SetPanoramaWorkloadNavigation(ctx kratoshttp.Context, actor viewscontract.Actor) error {
	var input viewscontract.PanoramaWorkloadNavigationPublication
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, h.hooks.validatePanoramaWorkloadNavigationPublicationJSON) {
		return nil
	}
	if !viewscontract.ValidPanoramaSettingsRevision(input.Revision) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	result, err := h.service.SetPanoramaWorkloadNavigation(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (hooks Hooks) validatePanoramaViewJSON(raw []byte, create bool) error {
	properties := []string{"name", "sort", "sources", "columns", "defaultOperations", "workloadTimelineDefaults"}
	if create {
		properties = append(properties, "spaceId", "visibility", "scope", "access", "records")
	} else {
		properties = append(properties, "revision", "rebindFields")
	}
	if err := hooks.ValidateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var visibility json.RawMessage
	var scope string
	hasAccess := false
	hasRecords := false
	err := hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if string(value) == "null" {
			return errors.New("panorama settings cannot be null")
		}
		switch name {
		case "visibility":
			visibility = value
		case "access":
			hasAccess = true
			return hooks.validateViewAccessJSON(value, "space", false)
		case "scope":
			if json.Unmarshal(value, &scope) != nil || (scope != "fixed" && scope != "condition") {
				return errors.New("invalid panorama view scope")
			}
		case "records":
			hasRecords = true
			return hooks.validatePanoramaViewSeedJSON(value)
		case "sources":
			return visitPanoramaViewArray(value, viewscontract.MaxPanoramaSources, hooks.validatePanoramaViewSourceJSON)
		case "columns":
			return visitPanoramaViewArray(value, 20, hooks.validatePanoramaViewColumnJSON)
		case "defaultOperations":
			if err := hooks.ValidateObjectProperties(value, "filter", "sortColumnId", "sortDirection", "groupColumnId"); err != nil {
				return err
			}
			return hooks.ValidateObjectMembers(value, false, hooks.ValidateMappedViewOperationProperty)
		case "workloadTimelineDefaults":
			return hooks.ValidateWorkloadDefaults(value)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasRecords && scope != "fixed" {
		return errors.New("records requires a fixed panorama view scope")
	}
	if hasAccess {
		var savedVisibility string
		if json.Unmarshal(visibility, &savedVisibility) != nil || savedVisibility != "shared" {
			return errors.New("access requires shared visibility")
		}
	}
	return nil
}

func (hooks Hooks) validatePanoramaViewSourceJSON(raw json.RawMessage) error {
	if err := hooks.ValidateObjectProperties(raw, "projectId", "typeId", "filter"); err != nil {
		return err
	}
	return hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "filter" {
			return hooks.ValidateRecordFilter(value)
		}
		return nil
	})
}

func (hooks Hooks) validatePanoramaViewColumnJSON(raw json.RawMessage) error {
	if err := hooks.ValidateObjectProperties(raw, "id", "name", "mappings"); err != nil {
		return err
	}
	return hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "mappings" {
			return visitPanoramaViewArray(value, viewscontract.MaxPanoramaSources, func(mapping json.RawMessage) error {
				return hooks.ValidateObjectProperties(mapping, "projectId", "typeId", "fieldId")
			})
		}
		return nil
	})
}

func visitPanoramaViewArray(raw json.RawMessage, limit int, visit func(json.RawMessage) error) error {
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	if len(entries) > limit {
		return errors.New("panorama view array exceeds the supported limit")
	}
	for _, entry := range entries {
		if err := visit(entry); err != nil {
			return err
		}
	}
	return nil
}

// ValidateMappedViewOperationProperty validates a filter, sort, or group
// operation property shared between panorama views and related view settings.
func (hooks Hooks) ValidateMappedViewOperationProperty(name string, value json.RawMessage) error {
	switch name {
	case "filter":
		return hooks.ValidateRecordFilter(value)
	case "sortColumnId", "groupColumnId":
		var id string
		if json.Unmarshal(value, &id) != nil || !hooks.ValidIdentifier(id) {
			return errors.New("invalid view column identifier")
		}
	case "sortDirection":
		var direction string
		if json.Unmarshal(value, &direction) != nil || (direction != "asc" && direction != "desc") {
			return errors.New("invalid view column sort direction")
		}
	}
	return nil
}

func (hooks Hooks) validatePanoramaViewMembershipJSON(raw []byte) error {
	if err := hooks.ValidateObjectProperties(raw, "revision", "addRecords", "removeRecords"); err != nil {
		return err
	}
	return hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "addRecords" || name == "removeRecords" {
			return hooks.validatePanoramaRecordReferencesJSON(value)
		}
		return nil
	})
}

func (hooks Hooks) validatePanoramaViewSeedJSON(raw json.RawMessage) error {
	if err := hooks.validatePanoramaRecordReferencesJSON(raw); err != nil {
		return err
	}
	var records []viewscontract.PanoramaViewRecordRef
	if json.Unmarshal(raw, &records) != nil || !validPanoramaMembershipEdit(records, nil) {
		return errors.New("records must contain distinct project and work item references")
	}
	return nil
}

func (hooks Hooks) validatePanoramaRecordReferencesJSON(raw json.RawMessage) error {
	return visitPanoramaViewArray(raw, maxPanoramaMembership, func(record json.RawMessage) error {
		if err := hooks.ValidateObjectProperties(record, "projectId", "recordId"); err != nil {
			return err
		}
		var ref viewscontract.PanoramaViewRecordRef
		if json.Unmarshal(record, &ref) != nil || !hooks.ValidIdentifier(ref.ProjectID) || !viewscontract.ValidWorkItemID(ref.RecordID) {
			return errors.New("each panorama record reference requires valid projectId and recordId")
		}
		return nil
	})
}

func validPanoramaMembershipEdit(first, second []viewscontract.PanoramaViewRecordRef) bool {
	count := len(first) + len(second)
	if count > maxPanoramaMembership {
		return false
	}
	seen := make(map[viewscontract.PanoramaViewRecordRef]struct{}, count)
	for _, records := range [][]viewscontract.PanoramaViewRecordRef{first, second} {
		for _, ref := range records {
			if _, exists := seen[ref]; exists {
				return false
			}
			seen[ref] = struct{}{}
		}
	}
	return true
}

func (hooks Hooks) validatePanoramaWorkloadNavigationPublicationJSON(raw []byte) error {
	if err := hooks.ValidateObjectProperties(raw, "revision", "published"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if len(fields) != 2 || bytes.Equal(fields["revision"], []byte("null")) ||
		!bytes.Equal(fields["published"], []byte("true")) && !bytes.Equal(fields["published"], []byte("false")) {
		return errors.New("revision and published are required")
	}
	return nil
}
