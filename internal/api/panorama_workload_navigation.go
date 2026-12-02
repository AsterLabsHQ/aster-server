package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) panoramaWorkloadNavigation(ctx kratoshttp.Context, actor store.Principal) error {
	navigation, err := s.storage.PanoramaWorkloadNavigation(ctx, actor, ctx.Vars().Get("spaceId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if navigation.System == nil {
		navigation.System = []store.PanoramaWorkloadNavigationView{}
	}
	if navigation.Personal == nil {
		navigation.Personal = []store.PanoramaWorkloadViewPin{}
	}
	return ctx.JSON(http.StatusOK, navigation)
}

func (s service) setPanoramaWorkloadNavigation(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaWorkloadNavigationPublication](ctx, maxJSONBody, validatePanoramaWorkloadNavigationPublicationJSON)
	if !ok {
		return nil
	}
	if !store.ValidPanoramaSettingsRevision(input.Revision) {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current view revision")
	}
	result, err := s.storage.SetPanoramaWorkloadNavigation(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validatePanoramaWorkloadNavigationPublicationJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "revision", "published"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if len(fields) != 2 || bytes.Equal(fields["revision"], []byte("null")) ||
		!bytes.Equal(fields["published"], []byte("true")) && !bytes.Equal(fields["published"], []byte("false")) {
		return errors.New("revision and published are required")
	}
	return nil
}
