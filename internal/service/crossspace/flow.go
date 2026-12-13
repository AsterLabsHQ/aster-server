package crossspace

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

func (h *Handler) listCrossSpaceFlows(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	vars := ctx.Vars()
	items, err := h.service.ListCrossSpaceFlows(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []crossspacemodel.CrossSpaceFlowDirection `json:"items"`
	}{Items: items})
}

func (h *Handler) setCrossSpaceFlowGrant(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CrossSpaceFlowGrantInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceFlowGrant)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := h.service.SetCrossSpaceFlowGrant(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *Handler) setCrossSpaceFlowRules(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[crossspacemodel.CrossSpaceFlowRulesInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.Validation.validateCrossSpaceFlowRules)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := h.service.SetCrossSpaceFlowRules(ctx, subject, requestID, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (v JSONValidation) validateCrossSpaceFlowGrant(raw []byte) error {
	if err := v.ObjectProperties(raw, "expectedRevision", "enabled", "workflowIds"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "workflowIds" {
			return nil
		}
		var ids []*string
		if err := json.Unmarshal(value, &ids); err != nil {
			return err
		}
		for _, id := range ids {
			if id == nil {
				return errors.New("expected a workflow ID string")
			}
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceFlowRules(raw []byte) error {
	if err := v.ObjectProperties(raw, "expectedRevision", "expectedGrantRevision", "enabled", "rules"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "expectedGrantRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "rules" {
			return nil
		}
		var rules []json.RawMessage
		if err := json.Unmarshal(value, &rules); err != nil {
			return err
		}
		for _, rule := range rules {
			if err := v.validateCrossSpaceFlowRule(rule); err != nil {
				return err
			}
		}
		return nil
	})
}

func (v JSONValidation) validateCrossSpaceFlowRule(raw []byte) error {
	if err := v.ObjectProperties(raw, "id", "name", "mode", "source", "target"); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, []string{"name", "source", "target"}, func(name string, value json.RawMessage) error {
		switch name {
		case "source":
			return v.validateCrossSpaceFlowSource(value)
		case "target":
			required := []string{"workflowId", "fromStatusId", "toStatusId"}
			var shape map[string]json.RawMessage
			if err := json.Unmarshal(value, &shape); err != nil {
				return err
			}
			if _, hasNode := shape["nodeId"]; hasNode {
				required = []string{"workflowId", "nodeId"}
			}
			if err := v.ObjectProperties(value, required...); err != nil {
				return err
			}
			return v.validateCrossSpaceSyncRequired(value, required, nil)
		default:
			return nil
		}
	})
}

func (v JSONValidation) validateCrossSpaceFlowSource(raw json.RawMessage) error {
	var shape struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return err
	}
	required := []string{"workflowId", "kind"}
	switch shape.Kind {
	case "status_transition":
		required = append(required, "fromStatusId", "toStatusId")
	case "node_activated", "node_completed":
		required = append(required, "nodeId")
	default:
		return errors.New("unknown workflow event")
	}
	if err := v.ObjectProperties(raw, required...); err != nil {
		return err
	}
	return v.validateCrossSpaceSyncRequired(raw, required, nil)
}
