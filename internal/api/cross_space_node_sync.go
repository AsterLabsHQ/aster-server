package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listCrossSpaceNodeSync(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	items, err := s.storage.ListCrossSpaceNodeSync(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.CrossSpaceNodeSyncDirection `json:"items"`
	}{Items: items})
}

func (s service) setCrossSpaceNodeSyncGrant(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossSpaceNodeSyncGrantInput](ctx, maxJSONBody, validateCrossSpaceNodeSyncGrant)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := s.storage.SetCrossSpaceNodeSyncGrant(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (s service) setCrossSpaceNodeSyncRules(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossSpaceNodeSyncRulesInput](ctx, maxJSONBody, validateCrossSpaceNodeSyncRules)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	item, err := s.storage.SetCrossSpaceNodeSyncRules(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func validateCrossSpaceNodeSyncGrant(raw []byte) error {
	required := []string{"expectedRevision", "expectedDefinitionRevision", "enabled"}
	if err := validateObjectProperties(raw, "expectedRevision", "expectedDefinitionRevision", "enabled", "nodes"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, required, func(name string, value json.RawMessage) error {
		if name != "nodes" {
			return nil
		}
		var nodes []json.RawMessage
		if err := json.Unmarshal(value, &nodes); err != nil {
			return err
		}
		for _, node := range nodes {
			fields := []string{"workflowId", "nodeId", "includeSchedule"}
			if err := validateObjectProperties(node, fields...); err != nil {
				return err
			}
			if err := validateCrossSpaceSyncRequired(node, fields, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateCrossSpaceNodeSyncRules(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedGrantRevision", "expectedDefinitionRevision", "enabled", "rules"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "expectedGrantRevision", "expectedDefinitionRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "rules" {
			return nil
		}
		var rules []json.RawMessage
		if err := json.Unmarshal(value, &rules); err != nil {
			return err
		}
		for _, rule := range rules {
			if err := validateCrossSpaceNodeSyncRule(rule); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateCrossSpaceNodeSyncRule(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "id", "name", "source", "target", "targetRoleId", "mode"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"name", "source", "target", "mode"}, func(name string, value json.RawMessage) error {
		switch name {
		case "id", "targetRoleId":
			var id string
			if err := json.Unmarshal(value, &id); err != nil {
				return err
			}
			if !validIdentifier(id) {
				return errors.New("expected a non-empty identifier")
			}
			return nil
		case "source", "target":
			fields := []string{"workflowId", "nodeId"}
			if err := validateObjectProperties(value, fields...); err != nil {
				return err
			}
			return validateCrossSpaceSyncRequired(value, fields, nil)
		default:
			return nil
		}
	})
}
