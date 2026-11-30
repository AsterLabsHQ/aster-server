package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) workItemTypeReuses(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.WorkItemTypeReuses(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, items)
}

func (s service) incomingWorkItemTypeReuses(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.IncomingWorkItemTypeReuses(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, items)
}

func (s service) createWorkItemTypeReuse(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateWorkItemTypeReuseInput](ctx, maxJSONBody, validateWorkItemTypeReuseJSON)
	if !ok {
		return nil
	}
	item, err := s.storage.CreateWorkItemTypeReuse(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, item)
}

func validateWorkItemTypeReuseJSON(raw []byte) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "sourceProjectId", "sourceTemplateId", "sourceTypeId":
			return nil
		case "groupMappings":
			return validateObjectMembers(value, false, nil)
		default:
			return errors.New("unknown work item type reuse property")
		}
	})
}

func (s service) approveWorkItemTypeReuse(ctx kratoshttp.Context, actor store.Principal) error {
	item, err := s.storage.ApproveWorkItemTypeReuse(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("reuseId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (s service) detachWorkItemTypeReuse(ctx kratoshttp.Context, actor store.Principal) error {
	item, err := s.storage.DetachWorkItemTypeReuse(ctx, actor, ctx.Vars().Get("projectId"), ctx.Vars().Get("reuseId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}
