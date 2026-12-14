package definition

import (
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) ProjectDefinitionReleases(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid project definition history parameters")
	}
	for name, entries := range values {
		if len(entries) != 1 || (name != "beforeRevision" && name != "limit") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated project definition history parameter")
		}
	}
	var before int64
	if values.Has("beforeRevision") {
		before, err = strconv.ParseInt(values.Get("beforeRevision"), 10, 64)
		if err != nil || before < 1 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive beforeRevision")
		}
	}
	limit := 25
	if values.Has("limit") {
		limit, err = strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "supply a limit from 1 to 100")
		}
	}
	page, err := h.service.ProjectDefinitionReleases(ctx, actor, ctx.Vars().Get("projectId"), before, limit)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) ProjectDefinitionRelease(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("definitionRevision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive project definition release revision")
	}
	release, err := h.service.ProjectDefinitionRelease(ctx, actor, vars.Get("projectId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}

func (h *Handler) ProjectWorkflowUpgrade(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("definitionRevision"), 10, 64)
	if err != nil || revision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive project definition release revision")
	}
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid project workflow upgrade parameters")
	}
	for name, entries := range values {
		if len(entries) != 1 || (name != "after" && name != "limit") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated workflow upgrade parameter")
		}
	}
	limit := 25
	if values.Has("limit") {
		limit, err = strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_limit", "supply a limit from 1 to 100")
		}
	}
	status, err := h.service.ProjectWorkflowUpgrade(ctx, actor, vars.Get("projectId"), revision, values.Get("after"), limit)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, status)
}

func (h *Handler) CompareProjectDefinitionReleases(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[struct {
		FromRevision int64 `json:"fromRevision"`
		ToRevision   int64 `json:"toRevision"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "fromRevision", "toRevision")
	})
	if !ok {
		return nil
	}
	if input.FromRevision < 1 || input.ToRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply positive from and to project definition release revisions")
	}
	result, err := h.service.CompareProjectDefinitionReleases(ctx, actor, ctx.Vars().Get("projectId"), input.FromRevision, input.ToRevision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) RestoreProjectDefinitionDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	vars := ctx.Vars()
	sourceRevision, err := strconv.ParseInt(vars.Get("definitionRevision"), 10, 64)
	if err != nil || sourceRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive project definition release revision")
	}
	input, ok := readJSONWithValidator[struct {
		Revision            *int64 `json:"revision"`
		BaseProjectRevision int64  `json:"baseProjectRevision"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "revision", "baseProjectRevision")
	})
	if !ok {
		return nil
	}
	if input.Revision == nil || *input.Revision < 0 || input.BaseProjectRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the draft revision and a positive base project revision")
	}
	draft, err := h.service.RestoreProjectDefinitionDraft(ctx, actor, vars.Get("projectId"), sourceRevision, definitionbiz.RestoreProjectDefinitionDraftInput{
		Revision: *input.Revision, BaseProjectRevision: input.BaseProjectRevision,
	})
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}
