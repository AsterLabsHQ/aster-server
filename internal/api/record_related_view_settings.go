package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) getRecordRelatedViewSettings(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "related view settings do not accept query parameters")
	}
	vars := ctx.Vars()
	result, err := s.storage.GetRecordRelatedViewSettings(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) putRecordRelatedViewSettings(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply related view settings in the request body")
	}
	input, ok := readJSONWithValidator[store.RecordRelatedViewSettingsInput](ctx, maxRecordValueJSONBody, validateRecordRelatedViewSettingsJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.PutRecordRelatedViewSettings(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordRelatedViewSettingsJSON(raw []byte) error {
	var configRevision, revision *int64
	var formID string
	var hasOperations, reset bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedConfigRevision":
			return json.Unmarshal(value, &configRevision)
		case "expectedRevision":
			return json.Unmarshal(value, &revision)
		case "expectedFormId":
			return json.Unmarshal(value, &formID)
		case "operations":
			hasOperations = true
			return validateRecordRelatedViewSettingsOperationsJSON(value)
		case "resetToDefaults":
			var option *bool
			if json.Unmarshal(value, &option) != nil || option == nil {
				return errors.New("resetToDefaults must be a boolean")
			}
			reset = *option
			return nil
		default:
			return errors.New("unknown related view settings property")
		}
	})
	if err != nil {
		return err
	}
	if configRevision == nil || *configRevision < 1 || revision == nil || *revision < 0 || !validIdentifier(formID) {
		return errors.New("supply the adopted configuration revision, current form ID and settings revision")
	}
	if hasOperations == reset {
		return errors.New("supply operations or resetToDefaults:true")
	}
	return nil
}

func validateRecordRelatedViewSettingsOperationsJSON(raw []byte) error {
	var sortColumn, direction bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "filter", "sortColumnId", "sortDirection", "groupColumnId":
			sortColumn = sortColumn || name == "sortColumnId"
			direction = direction || name == "sortDirection"
			return validateMappedViewOperationProperty(name, value)
		default:
			return errors.New("unknown related view operation property")
		}
	})
	if err == nil && direction && !sortColumn {
		return errors.New("sortDirection requires sortColumnId")
	}
	return err
}
