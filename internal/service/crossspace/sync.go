package crossspace

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

func (h *Handler) listCrossSpaceSync(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	vars := ctx.Vars()
	items, err := h.service.ListCrossSpaceSync(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []crossspacemodel.CrossSpaceSyncDirection `json:"items"`
	}{Items: items})
}

func (h *Handler) listCrossSpaceSyncRuns(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := h.readPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := h.service.ListCrossSpaceSyncRuns(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) setCrossSpaceSyncGrant(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CrossSpaceSyncGrantInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceSyncGrantJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	direction, err := h.service.SetCrossSpaceSyncGrant(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, direction)
}

func (h *Handler) setCrossSpaceSyncRule(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CrossSpaceSyncRuleInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceSyncRuleJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	direction, err := h.service.SetCrossSpaceSyncRule(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, direction)
}

func (v JSONValidation) validateCrossSpaceSyncGrantJSON(raw []byte) error {
	if err := v.ObjectProperties(raw, "expectedRevision", "enabled", "workflowIds", "fieldIds"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "workflowIds" && name != "fieldIds" {
			return nil
		}
		var ids []*string
		if err := json.Unmarshal(value, &ids); err != nil {
			return err
		}
		for _, id := range ids {
			if id == nil {
				return errors.New("expected an ID string")
			}
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceSyncRuleJSON(raw []byte) error {
	if err := v.ObjectProperties(raw, "expectedRevision", "expectedGrantRevision", "enabled", "mappings"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "expectedGrantRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "mappings" {
			return nil
		}
		var mappings []json.RawMessage
		if err := json.Unmarshal(value, &mappings); err != nil {
			return err
		}
		for _, mapping := range mappings {
			if err := v.validateCrossSpaceSyncMappingJSON(mapping); err != nil {
				return err
			}
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceSyncMappingJSON(raw json.RawMessage) error {
	if err := v.ObjectProperties(raw, "sourceFieldId", "targetFieldId", "options"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"sourceFieldId", "targetFieldId"}, func(name string, value json.RawMessage) error {
		if name != "options" {
			return nil
		}
		return v.ObjectMembers(value, false, func(_ string, option json.RawMessage) error {
			var id string
			return json.Unmarshal(option, &id)
		})
	})
}

func (v JSONValidation) validateCrossSpaceSyncRequired(raw []byte, required []string, visit func(string, json.RawMessage) error) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, name := range required {
		if _, present := fields[name]; !present {
			return errors.New("missing required property")
		}
	}
	if visit != nil {
		for name, value := range fields {
			if err := visit(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}
