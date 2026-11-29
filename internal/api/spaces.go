package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func spaceItems[T any](ctx kratoshttp.Context, items []T) error {
	if items == nil {
		items = []T{}
	}
	return ctx.JSON(http.StatusOK, itemList[T]{Items: items})
}

func (s service) spaces(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.Spaces(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}

func (s service) createSpace(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[struct {
		Name                  string  `json:"name"`
		SourceSpaceID         *string `json:"sourceSpaceId"`
		SourceReleaseRevision *int64  `json:"sourceReleaseRevision"`
	}](ctx, maxJSONBody, validateConfigurationJSON)
	if !ok {
		return nil
	}
	var space store.Space
	var err error
	if input.SourceSpaceID == nil && input.SourceReleaseRevision == nil {
		space, err = s.storage.CreateSpace(ctx, actor, input.Name)
	} else {
		if input.SourceSpaceID == nil || !validIdentifier(*input.SourceSpaceID) ||
			input.SourceReleaseRevision == nil || *input.SourceReleaseRevision < 1 {
			return writeError(ctx, http.StatusBadRequest, "invalid_space_copy_source", "supply a source space ID and a positive source release revision")
		}
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		space, err = s.storage.CopySpaceFromRelease(ctx, actor, store.CopySpaceFromReleaseInput{
			Name: input.Name, SourceSpaceID: *input.SourceSpaceID, SourceReleaseRevision: *input.SourceReleaseRevision,
		}, key)
	}
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, space)
}

func (s service) spaceMembers(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.SpaceMembers(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}

func (s service) spaceMemberCandidates(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.SpaceMemberCandidates(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}

func (s service) setSpaceMember(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		Role string `json:"role"`
	}](ctx)
	if !ok {
		return nil
	}
	if input.Role != "admin" && input.Role != "member" {
		return writeError(ctx, http.StatusBadRequest, "invalid_space_role", "role must be admin or member")
	}
	vars := ctx.Vars()
	member, err := s.storage.SetSpaceMember(ctx, actor, vars.Get("spaceId"), vars.Get("memberId"), input.Role)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (s service) removeSpaceMember(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	if err := s.storage.RemoveSpaceMember(ctx, actor, vars.Get("spaceId"), vars.Get("memberId")); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) spaceDraft(ctx kratoshttp.Context, actor store.Principal) error {
	draft, err := s.storage.SpaceDraft(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (s service) saveSpaceDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.SpaceConfiguration](ctx, maxConfigJSONBody, validateConfigurationJSON)
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.Types == nil || input.Fields == nil || input.Roles == nil ||
		input.Relations == nil || input.Workflows == nil || input.Forms == nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_space_configuration", "supply the draft revision and all configuration collections")
	}
	draft, err := s.storage.SaveSpaceDraft(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func (s service) importProjectSpaceDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		ProjectID             string `json:"projectId"`
		ExpectedDraftRevision int64  `json:"expectedDraftRevision"`
	}](ctx)
	if !ok {
		return nil
	}
	if !validIdentifier(input.ProjectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	if input.ExpectedDraftRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current space draft revision")
	}
	draft, err := s.storage.ImportProjectSpaceDraft(ctx, actor, ctx.Vars().Get("spaceId"), input.ProjectID, input.ExpectedDraftRevision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, draft)
}

func validateConfigurationJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("expected a configuration object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := readConfigurationValue(decoder, 0); err != nil {
		return err
	}
	return validateDefinitionProperties(raw)
}

func validateDefinitionProperties(raw []byte) error {
	if err := validateConfigurationFormulaRollups(raw); err != nil {
		return err
	}
	if err := validateConfigurationFieldHelpLinks(raw); err != nil {
		return err
	}
	if err := validateDefinitionRelatedViewsJSON(raw); err != nil {
		return err
	}
	return validateDefinitionWorkPolicies(raw)
}

// Draft definitions have a fixed shape. Reject nested duplicates before the
// standard decoder can treat case variants as aliases for the same property.
func readConfigurationValue(decoder *json.Decoder, depth int) error {
	if depth > 32 {
		return errors.New("configuration exceeds the supported nesting depth")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch token {
	case nil:
		return errors.New("explicit null configuration property")
	case json.Delim('{'):
		names := make(map[string]struct{})
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			for _, character := range name {
				if character > 0x7f {
					return errors.New("configuration property names must be ASCII")
				}
			}
			name = strings.ToLower(name)
			if _, exists := names[name]; exists {
				return errors.New("duplicate configuration property")
			}
			names[name] = struct{}{}
			if err := readConfigurationValue(decoder, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for decoder.More() {
			if err := readConfigurationValue(decoder, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}

func (s service) publishSpaceDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		DraftRevision int64 `json:"draftRevision"`
	}](ctx)
	if !ok {
		return nil
	}
	if input.DraftRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current space draft revision")
	}
	release, err := s.storage.PublishSpaceDraft(ctx, actor, ctx.Vars().Get("spaceId"), input.DraftRevision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}

func (s service) spaceReleases(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.SpaceReleases(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}

func (s service) spaceRelease(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	revision, err := strconv.ParseInt(vars.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive space release revision")
	}
	release, err := s.storage.SpaceRelease(ctx, actor, vars.Get("spaceId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, release)
}
