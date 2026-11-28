package api

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectRoleDefaultBindings(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.ProjectRoleDefaultBindings(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) replaceProjectRoleDefaultBindings(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		ExpectedRevision       *int64                            `json:"expectedRevision"`
		ExpectedConfigRevision *int64                            `json:"expectedConfigRevision,omitempty"`
		Bindings               []store.ProjectRoleDefaultBinding `json:"bindings"`
	}](ctx, maxConfigJSONBody, validateProjectRoleDefaultBindingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Bindings == nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_role_default_bindings", "supply a nonnegative expected revision and a bindings array")
	}
	if input.ExpectedConfigRevision != nil && *input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive expected config revision")
	}
	for _, binding := range input.Bindings {
		if !validIdentifier(binding.Key) || binding.MemberIDs == nil || !validIdentifiers(binding.MemberIDs) {
			return writeError(ctx, http.StatusBadRequest, "invalid_role_default_bindings", "use a valid binding key and an array of member identifiers")
		}
	}
	result, err := s.storage.ReplaceProjectRoleDefaultBindings(ctx, actor, ctx.Vars().Get("projectId"), store.ReplaceProjectRoleDefaultBindingsInput{
		ExpectedRevision:       *input.ExpectedRevision,
		ExpectedConfigRevision: input.ExpectedConfigRevision,
		Bindings:               input.Bindings,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateProjectRoleDefaultBindingsJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "expectedRevision", "expectedConfigRevision", "bindings"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if name != "bindings" {
			return nil
		}
		var bindings []json.RawMessage
		if err := json.Unmarshal(value, &bindings); err != nil {
			return err
		}
		for _, binding := range bindings {
			if err := validateObjectProperties(binding, "key", "memberIds"); err != nil {
				return err
			}
		}
		return nil
	})
}
