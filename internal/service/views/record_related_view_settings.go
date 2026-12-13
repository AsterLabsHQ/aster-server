package views

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func (h *WriteHandler) GetRecordRelatedViewSettings(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "related view settings do not accept query parameters")
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.GetRecordRelatedViewSettings(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *WriteHandler) PutRecordRelatedViewSettings(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply related view settings in the request body")
	}
	var input viewsmodel.RecordRelatedViewSettingsInput
	if !h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, h.hooks.ValidateRecordRelatedViewSettingsJSON) {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.PutRecordRelatedViewSettings(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (hooks Hooks) ValidateRecordRelatedViewSettingsJSON(raw []byte) error {
	var configRevision, revision *int64
	var formID string
	var hasOperations, reset bool
	err := hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedConfigRevision":
			return json.Unmarshal(value, &configRevision)
		case "expectedRevision":
			return json.Unmarshal(value, &revision)
		case "expectedFormId":
			return json.Unmarshal(value, &formID)
		case "operations":
			hasOperations = true
			return hooks.validateRecordRelatedViewSettingsOperationsJSON(value)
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
	if configRevision == nil || *configRevision < 1 || revision == nil || *revision < 0 || !hooks.ValidIdentifier(formID) {
		return errors.New("supply the adopted configuration revision, current form ID and settings revision")
	}
	if hasOperations == reset {
		return errors.New("supply operations or resetToDefaults:true")
	}
	return nil
}

func (hooks Hooks) validateRecordRelatedViewSettingsOperationsJSON(raw []byte) error {
	var sortColumn, direction bool
	err := hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "filter", "sortColumnId", "sortDirection", "groupColumnId":
			sortColumn = sortColumn || name == "sortColumnId"
			direction = direction || name == "sortDirection"
			return hooks.ValidateMappedViewOperationProperty(name, value)
		default:
			return errors.New("unknown related view operation property")
		}
	})
	if err == nil && direction && !sortColumn {
		return errors.New("sortDirection requires sortColumnId")
	}
	return err
}
