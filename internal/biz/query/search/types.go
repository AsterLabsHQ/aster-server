package search

import (
	"net/url"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Caller identifies the authenticated principal executing a search query.
// For application installations, InstallationTokenDigest holds the SHA-256
// digest of the presented bearer token so the query re-verifies live token,
// installation, application, and scope grants inside its read snapshot.
type Caller struct {
	Subject                 authz.Subject
	InstallationTokenDigest [32]byte
}

// MemberCaller wraps a member subject for search queries.
func MemberCaller(subject authz.Subject) Caller {
	return Caller{Subject: subject}
}

// InstallationCaller wraps an application installation subject and the SHA-256
// digest of its presented bearer credential.
func InstallationCaller(subject authz.Subject, tokenDigest [32]byte) Caller {
	return Caller{Subject: subject, InstallationTokenDigest: tokenDigest}
}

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
	DisplayCode    string        `json:"displayCode,omitempty"`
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

type RecentSearchItem struct {
	SearchItem
	AccessedAt time.Time `json:"accessedAt"`
}

func (item SearchItem) ResourceAPIPath(application bool) string {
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
