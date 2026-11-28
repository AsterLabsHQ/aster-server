package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listCrossSpaceFlows(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	items, err := s.storage.ListCrossSpaceFlows(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.CrossSpaceFlowDirection `json:"items"`
	}{Items: items})
}

func (s service) setCrossSpaceFlowGrant(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossSpaceFlowGrantInput](ctx, maxJSONBody, validateCrossSpaceFlowGrant)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := s.storage.SetCrossSpaceFlowGrant(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (s service) setCrossSpaceFlowRules(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossSpaceFlowRulesInput](ctx, maxJSONBody, validateCrossSpaceFlowRules)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := s.storage.SetCrossSpaceFlowRules(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func validateCrossSpaceFlowGrant(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "enabled", "workflowIds"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "enabled"}, func(name string, value json.RawMessage) error {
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

func validateCrossSpaceFlowRules(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedGrantRevision", "enabled", "rules"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "expectedGrantRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "rules" {
			return nil
		}
		var rules []json.RawMessage
		if err := json.Unmarshal(value, &rules); err != nil {
			return err
		}
		for _, rule := range rules {
			if err := validateCrossSpaceFlowRule(rule); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateCrossSpaceFlowRule(raw []byte) error {
	if err := validateObjectProperties(raw, "id", "name", "mode", "source", "target"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"name", "source", "target"}, func(name string, value json.RawMessage) error {
		switch name {
		case "source":
			return validateCrossSpaceFlowSource(value)
		case "target":
			required := []string{"workflowId", "fromStatusId", "toStatusId"}
			var shape map[string]json.RawMessage
			if err := json.Unmarshal(value, &shape); err != nil {
				return err
			}
			if _, hasNode := shape["nodeId"]; hasNode {
				required = []string{"workflowId", "nodeId"}
			}
			if err := validateObjectProperties(value, required...); err != nil {
				return err
			}
			return validateCrossSpaceSyncRequired(value, required, nil)
		default:
			return nil
		}
	})
}

func validateCrossSpaceFlowSource(raw json.RawMessage) error {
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
	if err := validateObjectProperties(raw, required...); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, required, nil)
}
