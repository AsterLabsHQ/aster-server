package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const maxRecentSearchItemBody = 4 << 10

type recentSearchItemsResult struct {
	Items []store.RecentSearchItem `json:"items"`
}

func (s service) recordRecentSearchItem(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send the item reference in the JSON body")
	}
	input, ok := readJSONWithValidator[store.RecentSearchItemRef](ctx, maxRecentSearchItemBody, validateRecentSearchItemJSON)
	if !ok {
		return nil
	}
	if err := s.storage.RecordRecentSearchItem(ctx, actor, input); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func validateRecentSearchItemJSON(raw []byte) error {
	var ref store.RecentSearchItemRef
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "kind":
			return json.Unmarshal(value, &ref.Kind)
		case "id":
			return json.Unmarshal(value, &ref.ID)
		case "projectId":
			if json.Unmarshal(value, &ref.ProjectID) != nil || !validIdentifier(ref.ProjectID) {
				return errors.New("invalid recent item project identifier")
			}
		default:
			return errors.New("unknown recent item property")
		}
		return nil
	}); err != nil {
		return err
	}
	switch ref.Kind {
	case "work_item":
		if ref.ProjectID != "" && store.ValidWorkItemID(ref.ID) {
			return nil
		}
	case "view":
		if validIdentifier(ref.ID) {
			return nil
		}
	case "dashboard":
		if store.ValidMetricBoardID(ref.ID) {
			return nil
		}
	}
	return errors.New("invalid recent item reference")
}

func (s service) recentSearchItems(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "recent items do not accept query parameters")
	}
	items, err := s.storage.RecentSearchItems(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.RecentSearchItem{}
	}
	return ctx.JSON(http.StatusOK, recentSearchItemsResult{Items: items})
}
