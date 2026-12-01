package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) globalSearch(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send search parameters in the JSON body")
	}
	input, ok := readJSONWithValidator[store.GlobalSearchInput](ctx, maxJSONBody, validateGlobalSearchJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.GlobalSearch(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateGlobalSearchJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("search must use valid UTF-8")
	}
	var hasQuery bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "query":
			hasQuery = true
			var keyword string
			if json.Unmarshal(value, &keyword) != nil || strings.ContainsRune(keyword, 0) {
				return errors.New("invalid search keyword")
			}
		case "categories", "spaceIds", "projectIds", "typeIds", "creatorIds", "participantIds", "matchScopes":
			var values []string
			if json.Unmarshal(value, &values) != nil || slices.Contains(values, "") {
				return errors.New("search filters require nonempty string values")
			}
		case "cursors":
			return validateObjectMembers(value, false, func(_ string, cursor json.RawMessage) error {
				var token string
				return json.Unmarshal(cursor, &token)
			})
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 {
				return errors.New("invalid search page limit")
			}
		case "createdFrom", "createdTo", "updatedFrom", "updatedTo", "includeCompleted", "includeArchived":
			// The typed decoder validates timestamps and booleans.
		default:
			return errors.New("unknown search property")
		}
		return nil
	})
	if err == nil && !hasQuery {
		return errors.New("search query is required")
	}
	return err
}

func (s service) suggestSearch(ctx kratoshttp.Context, actor store.Principal) error {
	params, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, values := range params {
		if key != "q" || len(values) != 1 {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply at most one q parameter")
		}
	}
	keyword := params.Get("q")
	if !utf8.ValidString(keyword) || strings.ContainsRune(keyword, 0) {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a valid search keyword")
	}
	result, err := s.storage.SuggestSearch(ctx, actor, keyword)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
