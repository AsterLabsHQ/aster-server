package workitem

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func (h *Handler) ProjectRoleDefaultBindings(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.ProjectRoleDefaultBindings(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) ReplaceProjectRoleDefaultBindings(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[struct {
		ExpectedRevision       *int64                                  `json:"expectedRevision"`
		ExpectedConfigRevision *int64                                  `json:"expectedConfigRevision,omitempty"`
		Bindings               []workitembiz.ProjectRoleDefaultBinding `json:"bindings"`
	}](h, ctx, h.hooks.ConfigJSONBodyLimit, h.validateProjectRoleDefaultBindingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Bindings == nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_role_default_bindings", "supply a nonnegative expected revision and a bindings array")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	for _, binding := range input.Bindings {
		if !h.hooks.ValidIdentifier(binding.Key) || binding.MemberIDs == nil || !h.hooks.ValidIdentifiers(binding.MemberIDs) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_role_default_bindings", "use a valid binding key and an array of member identifiers")
		}
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.ReplaceProjectRoleDefaultBindings(ctx, actor, ctx.Vars().Get("projectId"), workitembiz.ReplaceProjectRoleDefaultBindingsInput{
		ExpectedRevision:       *input.ExpectedRevision,
		ExpectedConfigRevision: input.ExpectedConfigRevision,
		Bindings:               input.Bindings,
	})
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateProjectRoleDefaultBindingsJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "expectedRevision", "expectedConfigRevision", "bindings"); err != nil {
		return err
	}
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name != "bindings" {
			return nil
		}
		var bindings []json.RawMessage
		if err := json.Unmarshal(value, &bindings); err != nil {
			return err
		}
		for _, binding := range bindings {
			if err := h.hooks.ValidateObjectProperties(binding, "key", "memberIds"); err != nil {
				return err
			}
		}
		return nil
	})
}
