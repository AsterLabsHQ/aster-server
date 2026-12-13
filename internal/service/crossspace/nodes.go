package crossspace

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

func (h *Handler) listCrossSpaceNodeSync(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	vars := ctx.Vars()
	items, err := h.service.ListCrossSpaceNodeSync(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []crossspacemodel.CrossSpaceNodeSyncDirection `json:"items"`
	}{Items: items})
}

func (h *Handler) setCrossSpaceNodeSyncGrant(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CrossSpaceNodeSyncGrantInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceNodeSyncGrant)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := h.service.SetCrossSpaceNodeSyncGrant(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *Handler) setCrossSpaceNodeSyncRules(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CrossSpaceNodeSyncRulesInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceNodeSyncRules)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := h.service.SetCrossSpaceNodeSyncRules(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (v JSONValidation) validateCrossSpaceNodeSyncGrant(raw []byte) error {
	required := []string{"expectedRevision", "expectedDefinitionRevision", "enabled"}
	if err := v.ObjectProperties(raw, "expectedRevision", "expectedDefinitionRevision", "enabled", "nodes"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, required, func(name string, value json.RawMessage) error {
		if name != "nodes" {
			return nil
		}
		var nodes []json.RawMessage
		if err := json.Unmarshal(value, &nodes); err != nil {
			return err
		}
		for _, node := range nodes {
			fields := []string{"workflowId", "nodeId", "includeSchedule"}
			if err := v.ObjectProperties(node, fields...); err != nil {
				return err
			}
			if err := v.validateCrossSpaceSyncRequired(node, fields, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceNodeSyncRules(raw []byte) error {
	if err := v.ObjectProperties(raw, "expectedRevision", "expectedGrantRevision", "expectedDefinitionRevision", "enabled", "rules"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "expectedGrantRevision", "expectedDefinitionRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "rules" {
			return nil
		}
		var rules []json.RawMessage
		if err := json.Unmarshal(value, &rules); err != nil {
			return err
		}
		for _, rule := range rules {
			if err := v.validateCrossSpaceNodeSyncRule(rule); err != nil {
				return err
			}
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceNodeSyncRule(raw json.RawMessage) error {
	if err := v.ObjectProperties(raw, "id", "name", "source", "target", "targetRoleId", "mode"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"name", "source", "target", "mode"}, func(name string, value json.RawMessage) error {
		switch name {
		case "id", "targetRoleId":
			var id string
			if err := json.Unmarshal(value, &id); err != nil {
				return err
			}
			if !crossspacemodel.ValidIdentifier(id) {
				return errors.New("expected a non-empty identifier")
			}
			return nil
		case "source", "target":
			fields := []string{"workflowId", "nodeId"}
			if err := v.ObjectProperties(value, fields...); err != nil {
				return err
			}
			return v.validateCrossSpaceSyncRequired(value, fields, nil)
		default:
			return nil
		}
	})
}
