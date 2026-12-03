package store

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
)

const (
	SearchWorkItems = "work_items"
	SearchViews     = "views"
	SearchCharts    = "charts"
	SearchProjects  = "projects"

	searchMaxQueryRunes = 200
	searchMaxPageSize   = 100
	searchTotalCap      = 1000
	searchSuggestLimit  = 5
)

var searchCategories = []string{SearchWorkItems, SearchViews, SearchCharts, SearchProjects}
var searchMatchScopes = []string{"title", "description", "comment"}

type GlobalSearchInput struct {
	Query            string            `json:"query"`
	Categories       []string          `json:"categories,omitempty"`
	SpaceIDs         []string          `json:"spaceIds,omitempty"`
	ProjectIDs       []string          `json:"projectIds,omitempty"`
	TypeIDs          []string          `json:"typeIds,omitempty"`
	CreatorIDs       []string          `json:"creatorIds,omitempty"`
	ParticipantIDs   []string          `json:"participantIds,omitempty"`
	CreatedFrom      *time.Time        `json:"createdFrom,omitempty"`
	CreatedTo        *time.Time        `json:"createdTo,omitempty"`
	UpdatedFrom      *time.Time        `json:"updatedFrom,omitempty"`
	UpdatedTo        *time.Time        `json:"updatedTo,omitempty"`
	MatchScopes      []string          `json:"matchScopes,omitempty"`
	IncludeCompleted bool              `json:"includeCompleted,omitempty"`
	IncludeArchived  bool              `json:"includeArchived,omitempty"`
	Limit            int               `json:"limit,omitempty"`
	Cursors          map[string]string `json:"cursors,omitempty"`
}

type GlobalSearchResult struct {
	Groups      []SearchGroup       `json:"groups"`
	RecentItems *[]RecentSearchItem `json:"recentItems,omitempty"`
}

type SearchGroup struct {
	Category          string       `json:"category"`
	Items             []SearchItem `json:"items"`
	Total             *int         `json:"total,omitempty"`
	TotalIsLowerBound bool         `json:"totalIsLowerBound,omitempty"`
	NextCursor        string       `json:"nextCursor,omitempty"`
}

type SearchItem struct {
	Kind           string        `json:"kind"`
	ID             string        `json:"id"`
	ProjectID      string        `json:"projectId,omitempty"`
	SpaceID        string        `json:"spaceId"`
	OwnerKind      string        `json:"ownerKind,omitempty"`
	OwnerID        string        `json:"ownerId,omitempty"`
	APIPath        string        `json:"apiPath"`
	Title          string        `json:"title"`
	TypeID         string        `json:"typeId,omitempty"`
	Status         string        `json:"status,omitempty"`
	StatusCategory string        `json:"statusCategory,omitempty"`
	Archived       bool          `json:"archived,omitempty"`
	CreatedAt      time.Time     `json:"createdAt"`
	UpdatedAt      time.Time     `json:"updatedAt"`
	MatchedScopes  []string      `json:"matchedScopes"`
	Snippet        SearchSnippet `json:"snippet"`
}

type SearchSnippet struct {
	Text       string            `json:"text"`
	Highlights []SearchHighlight `json:"highlights"`
}

type SearchHighlight struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

func (item SearchItem) resourceAPIPath(application bool) string {
	id := url.PathEscape(item.ID)
	project := "/open/v1/projects/" + url.PathEscape(item.ProjectID)
	owner := url.PathEscape(item.OwnerID)
	switch item.Kind {
	case "work_item":
		if item.Archived {
			return project + "/records/archived"
		}
		return project + "/records/" + id
	case "project":
		if application {
			return "/open/v1/projects"
		}
		return project + "/workspace"
	case "view":
		if item.ProjectID != "" {
			return project + "/views/" + id
		}
		return "/open/v1/panorama-views/" + id
	case "dashboard":
		return "/open/v1/metric-boards/" + id
	case "chart":
		switch item.OwnerKind {
		case "project_view":
			return project + "/views/" + owner + "/charts/" + id
		case "panorama_view":
			return "/open/v1/panorama-views/" + owner + "/charts/" + id
		case "metric_board":
			return "/open/v1/metric-boards/" + owner + "/charts/" + id
		}
	}
	return ""
}

func normalizeGlobalSearchInput(input *GlobalSearchInput, suggest bool) error {
	if !utf8.ValidString(input.Query) || strings.ContainsRune(input.Query, 0) || utf8.RuneCountInString(input.Query) > searchMaxQueryRunes {
		return invalid("invalid_search_query", "搜索词最多 200 个字符")
	}
	input.Query = normalizeSearchText(input.Query)
	if utf8.RuneCountInString(input.Query) > searchMaxQueryRunes || (input.Query == "" && !suggest) {
		return invalid("invalid_search_query", "请输入 1 至 200 个字符作为搜索词")
	}
	var err error
	input.Categories, err = normalizeSearchChoices(input.Categories, searchCategories)
	if err != nil {
		return err
	}
	input.MatchScopes, err = normalizeSearchChoices(input.MatchScopes, searchMatchScopes)
	if err != nil {
		return err
	}
	for _, ids := range []*[]string{&input.SpaceIDs, &input.ProjectIDs, &input.TypeIDs, &input.CreatorIDs, &input.ParticipantIDs} {
		if !validDefinitionIDs(*ids, 200) {
			return invalid("invalid_search_filter", "每组筛选最多提供 200 个有效且不重复的标识")
		}
		*ids = slices.Sorted(slices.Values(*ids))
	}
	for _, pair := range [][2]**time.Time{{&input.CreatedFrom, &input.CreatedTo}, {&input.UpdatedFrom, &input.UpdatedTo}} {
		for _, boundary := range pair {
			if *boundary != nil {
				utc := (*boundary).UTC()
				if utc.IsZero() || utc.Year() < 1 || utc.Year() > 9999 {
					return invalid("invalid_search_range", "时间范围须使用有效的日期时间")
				}
				*boundary = &utc
			}
		}
		if *pair[0] != nil && *pair[1] != nil && (*pair[0]).After(**pair[1]) {
			return invalid("invalid_search_range", "时间范围的起点须早于或等于终点")
		}
	}
	for category, cursor := range input.Cursors {
		if !slices.Contains(input.Categories, category) || cursor == "" || len(cursor) > 1024 {
			return invalidSearchCursor()
		}
	}
	if input.Limit == 0 {
		input.Limit = 20
	}
	if input.Limit < 1 || input.Limit > searchMaxPageSize {
		return invalid("invalid_search_limit", "每个分类须返回 1 至 100 个结果")
	}
	return nil
}

func normalizeSearchChoices(values, allowed []string) ([]string, error) {
	if len(values) == 0 {
		return slices.Clone(allowed), nil
	}
	matched := make([]string, 0, len(allowed))
	for _, value := range allowed {
		if slices.Contains(values, value) {
			matched = append(matched, value)
		}
	}
	if len(matched) != len(values) {
		return nil, invalid("invalid_search_filter", "请选择有效且不重复的分类与匹配范围")
	}
	return matched, nil
}

type searchPosition struct {
	Scope     string    `json:"s"`
	Score     int       `json:"r"`
	UpdatedAt time.Time `json:"u"`
	Kind      string    `json:"k"`
	ProjectID string    `json:"p"`
	ID        string    `json:"i"`
}

func searchCursorScope(subject authz.Subject, input GlobalSearchInput, category string) (string, error) {
	input.Categories, input.Cursors, input.Limit = nil, nil, 0
	value := struct {
		Tenant, Member, Installation, Category string
		Input                                  GlobalSearchInput
	}{subject.TenantID(), subject.MemberID(), subject.InstallationID(), category, input}
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func decodeSearchPosition(raw, scope string) (searchPosition, error) {
	var position searchPosition
	if raw == "" {
		return position, nil
	}
	body, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(body, &position) != nil || position.Scope != scope ||
		position.Score < 1 || position.Score > 5 || position.UpdatedAt.IsZero() ||
		!configIdentifier.MatchString(position.Kind) || !configIdentifier.MatchString(position.ID) ||
		(position.ProjectID != "" && !configIdentifier.MatchString(position.ProjectID)) {
		return searchPosition{}, invalidSearchCursor()
	}
	return position, nil
}

func encodeSearchPosition(position searchPosition) (string, error) {
	body, err := json.Marshal(position)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

func invalidSearchCursor() error {
	return invalid("invalid_search_cursor", "搜索条件或游标无效，请重新搜索")
}
