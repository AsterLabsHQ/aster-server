package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) spaceSettings(ctx kratoshttp.Context, actor store.Principal) error {
	settings, err := s.storage.SpaceSettings(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (s service) updateSpaceSettings(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.UpdateSpaceSettingsInput](ctx, maxJSONBody, validateSpaceSettingsJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current space settings revision")
	}
	settings, err := s.storage.UpdateSpaceSettings(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func validateSpaceSettingsJSON(raw []byte) error {
	required := [...]string{"name", "iconKey", "baseTimeZone", "showLateNodes", "expectedRevision"}
	count := 0
	if err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		if !slices.Contains(required[:], name) {
			return errors.New("unknown space settings field")
		}
		count++
		return nil
	}); err != nil {
		return err
	}
	if count != len(required) {
		return errors.New("supply all space settings fields and the current revision")
	}
	return nil
}
