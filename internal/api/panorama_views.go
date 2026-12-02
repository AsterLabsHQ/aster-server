package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) panoramaViews(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.PanoramaViews(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.PanoramaView{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.PanoramaView]{Items: items})
}

func (s service) panoramaView(ctx kratoshttp.Context, actor store.Principal) error {
	item, err := s.storage.PanoramaView(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

const maxPanoramaViewJSONBody = 1 << 20

func (s service) createPanoramaView(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaViewInput](ctx, maxPanoramaViewJSONBody, func(raw []byte) error {
		return validatePanoramaViewJSON(raw, true)
	})
	if !ok {
		return nil
	}
	item, err := s.storage.CreatePanoramaView(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, item)
}

func (s service) updatePanoramaView(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaViewEditInput](ctx, maxPanoramaViewJSONBody, func(raw []byte) error {
		return validatePanoramaViewJSON(raw, false)
	})
	if !ok {
		return nil
	}
	if !store.ValidPanoramaSettingsRevision(input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	item, err := s.storage.UpdatePanoramaView(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (s service) panoramaViewAccess(ctx kratoshttp.Context, actor store.Principal) error {
	access, err := s.storage.PanoramaViewAccess(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (s service) updatePanoramaViewAccess(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaViewAccessInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateViewAccessJSON(raw, "space", true)
	})
	if !ok {
		return nil
	}
	if !store.ValidPanoramaViewAccessRevision(input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view access revision")
	}
	access, err := s.storage.UpdatePanoramaViewAccess(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, access)
}

func (s service) deletePanoramaView(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current view revision")
	}
	revision := store.PanoramaSettingsRevision(query.Get("revision"))
	if !store.ValidPanoramaSettingsRevision(revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	if err := s.storage.DeletePanoramaView(ctx, actor, ctx.Vars().Get("viewId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) queryPanoramaView(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaViewQueryInput](ctx, maxJSONBody, validatePanoramaQueryJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.QueryPanoramaView(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validatePanoramaViewJSON(raw []byte, create bool) error {
	properties := []string{"name", "sort", "sources", "columns", "defaultOperations", "workloadTimelineDefaults"}
	if create {
		properties = append(properties, "spaceId", "visibility", "scope", "access", "records")
	} else {
		properties = append(properties, "revision")
	}
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var visibility json.RawMessage
	var scope string
	hasAccess := false
	hasRecords := false
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if string(value) == "null" {
			return errors.New("panorama settings cannot be null")
		}
		switch name {
		case "visibility":
			visibility = value
		case "access":
			hasAccess = true
			return validateViewAccessJSON(value, "space", false)
		case "scope":
			if json.Unmarshal(value, &scope) != nil || (scope != "fixed" && scope != "condition") {
				return errors.New("invalid panorama view scope")
			}
		case "records":
			hasRecords = true
			return validatePanoramaViewSeedJSON(value)
		case "sources":
			return visitPanoramaViewArray(value, store.MaxPanoramaSources, validatePanoramaViewSourceJSON)
		case "columns":
			return visitPanoramaViewArray(value, 20, validatePanoramaViewColumnJSON)
		case "defaultOperations":
			if err := validateObjectProperties(value, "filter", "sortColumnId", "sortDirection", "groupColumnId"); err != nil {
				return err
			}
			return validateObjectMembers(value, false, validateMappedViewOperationProperty)
		case "workloadTimelineDefaults":
			return validatePanoramaWorkloadTimelineDefaultsJSON(value)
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

func validatePanoramaViewSourceJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "projectId", "typeId", "filter"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "filter" {
			nodes := 32
			return validateRecordFilterJSON(value, 1, &nodes)
		}
		return nil
	})
}

func validatePanoramaViewColumnJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "id", "name", "mappings"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name == "mappings" {
			return visitPanoramaViewArray(value, store.MaxPanoramaSources, func(mapping json.RawMessage) error {
				return validateObjectProperties(mapping, "projectId", "typeId", "fieldId")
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

func validatePanoramaQueryJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "search", "limit", "cursor", "filter", "sortColumnId", "sortDirection", "groupColumnId", "skipViewDefaults"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid panorama query page size")
			}
		case "skipViewDefaults":
			var skip *bool
			if json.Unmarshal(value, &skip) != nil || skip == nil {
				return errors.New("panorama defaults override must be a boolean")
			}
		default:
			return validateMappedViewOperationProperty(name, value)
		}
		return nil
	})
}

func validateMappedViewOperationProperty(name string, value json.RawMessage) error {
	switch name {
	case "filter":
		nodes := 32
		return validateRecordFilterJSON(value, 1, &nodes)
	case "sortColumnId", "groupColumnId":
		var id string
		if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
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
