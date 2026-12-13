package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) Projects(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.Projects(ctx, actor)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) ProjectMembers(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.ProjectMembers(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) MemberCandidates(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.MemberCandidates(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) SetProjectMember(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSON[struct {
		Role string `json:"role"`
	}](h, ctx)
	if !ok {
		return nil
	}
	switch input.Role {
	case "admin", "editor", "viewer":
	default:
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_role", "role must be admin, editor or viewer")
	}
	vars := ctx.Vars()
	member, err := h.service.SetProjectMember(ctx, actor, vars.Get("projectId"), vars.Get("memberId"), input.Role)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) RemoveProjectMember(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	if err := h.service.RemoveProjectMember(ctx, actor, vars.Get("projectId"), vars.Get("memberId")); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) PreviewProjectPermissions(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.ProjectPermissionPreviewInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "memberId", "typeId", "recordId")
	})
	if !ok {
		return nil
	}
	result, err := h.service.PreviewProjectPermissions(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ProjectPermissionGroups(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	items, err := h.service.ProjectPermissionGroups(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}
