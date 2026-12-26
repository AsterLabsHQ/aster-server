package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) Spaces(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.Spaces(ctx, actor)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) CreateSpace(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[struct {
		Name string `json:"name"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
			if name != "name" {
				return errors.New("unknown object property")
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	space, err := h.service.CreateSpace(ctx, actor, input.Name, key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, space)
}

func (h *Handler) SpaceMembers(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.SpaceMembers(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) SpaceMemberCandidates(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.SpaceMemberCandidates(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) SetSpaceMember(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSON[struct {
		Role string `json:"role"`
	}](h, ctx)
	if !ok {
		return nil
	}
	if input.Role != "admin" && input.Role != "member" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_role_definition", "role must be admin or member")
	}
	vars := ctx.Vars()
	member, err := h.service.SetSpaceMember(ctx, actor, vars.Get("spaceId"), vars.Get("memberId"), input.Role)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) RemoveSpaceMember(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	if err := h.service.RemoveSpaceMember(ctx, actor, vars.Get("spaceId"), vars.Get("memberId")); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
