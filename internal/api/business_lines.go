package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const maxBusinessLineDirectoryJSONBody = 2 << 20

func (s service) spaceBusinessLines(ctx kratoshttp.Context, actor store.Principal) error {
	id := ctx.Vars().Get("spaceId")
	result, err := s.storage.SpaceBusinessLines(ctx, actor, id)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) replaceSpaceBusinessLines(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ReplaceBusinessLineDirectoryInput](ctx, maxBusinessLineDirectoryJSONBody, validateBusinessLineDirectoryJSON)
	if !ok {
		return nil
	}
	id := ctx.Vars().Get("spaceId")
	result, err := s.storage.ReplaceSpaceBusinessLines(ctx, actor, id, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) projectBusinessLines(ctx kratoshttp.Context, actor store.Principal) error {
	id := ctx.Vars().Get("projectId")
	result, err := s.storage.ProjectBusinessLines(ctx, actor, id)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateBusinessLineDirectoryJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "items"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if !nonnegativeJSONRevision(fields["revision"]) {
		return errors.New("supply a nonnegative directory revision")
	}
	var items []json.RawMessage
	if json.Unmarshal(fields["items"], &items) != nil || items == nil || len(items) > 2000 {
		return errors.New("supply an array of up to 2000 business lines")
	}
	for _, item := range items {
		if err := validateBusinessLineJSON(item); err != nil {
			return err
		}
	}
	return nil
}

func validateBusinessLineJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "id", "name", "parentId", "routingKey", "position", "active"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields["id"] == nil || fields["name"] == nil || fields["active"] == nil {
		return errors.New("id, name, and active are required for each business line")
	}
	if rawParent := fields["parentId"]; rawParent != nil {
		var parentID string
		if json.Unmarshal(rawParent, &parentID) != nil || !validIdentifier(parentID) {
			return errors.New("invalid parent business line identifier")
		}
	}
	if rawRoutingKey := fields["routingKey"]; rawRoutingKey != nil {
		var routingKey string
		if json.Unmarshal(rawRoutingKey, &routingKey) != nil || !validIdentifier(routingKey) {
			return errors.New("invalid business line routing key")
		}
	}
	var position int
	if json.Unmarshal(fields["position"], &position) != nil || position < 0 || position > 1000000 {
		return errors.New("supply a business line position from 0 to 1000000")
	}
	return nil
}
