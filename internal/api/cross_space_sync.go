package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listCrossSpaceSync(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	items, err := s.storage.ListCrossSpaceSync(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []store.CrossSpaceSyncDirection `json:"items"`
	}{Items: items})
}

func (s service) listCrossSpaceSyncRuns(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readRecordPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.ListCrossSpaceSyncRuns(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) setCrossSpaceSyncGrant(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossSpaceSyncGrantInput](ctx, maxJSONBody, validateCrossSpaceSyncGrantJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	direction, err := s.storage.SetCrossSpaceSyncGrant(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, direction)
}

func (s service) setCrossSpaceSyncRule(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossSpaceSyncRuleInput](ctx, maxJSONBody, validateCrossSpaceSyncRuleJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	direction, err := s.storage.SetCrossSpaceSyncRule(ctx, actor, vars.Get("spaceId"), vars.Get("relationId"), vars.Get("direction"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, direction)
}

func validateCrossSpaceSyncGrantJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "enabled", "workflowIds", "fieldIds"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "enabled"}, func(name string, value json.RawMessage) error {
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

func validateCrossSpaceSyncRuleJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedGrantRevision", "enabled", "mappings"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"expectedRevision", "expectedGrantRevision", "enabled"}, func(name string, value json.RawMessage) error {
		if name != "mappings" {
			return nil
		}
		var mappings []json.RawMessage
		if err := json.Unmarshal(value, &mappings); err != nil {
			return err
		}
		for _, mapping := range mappings {
			if err := validateCrossSpaceSyncMappingJSON(mapping); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateCrossSpaceSyncMappingJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "sourceFieldId", "targetFieldId", "options"); err != nil {
		return err
	}
	return validateCrossSpaceSyncRequired(raw, []string{"sourceFieldId", "targetFieldId"}, func(name string, value json.RawMessage) error {
		if name != "options" {
			return nil
		}
		return validateObjectMembers(value, false, func(_ string, option json.RawMessage) error {
			var id string
			return json.Unmarshal(option, &id)
		})
	})
}

func validateCrossSpaceSyncRequired(raw []byte, required []string, visit func(string, json.RawMessage) error) error {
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
