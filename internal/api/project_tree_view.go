package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) queryProjectViewTree(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply tree query options in the request body")
	}
	vars := ctx.Vars()
	projectID, viewID := vars.Get("projectId"), vars.Get("viewId")
	if !validIdentifier(projectID) || !validIdentifier(viewID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid projectId and viewId")
	}
	input, ok := readJSONWithValidator[store.RecordTreeQuery](ctx, maxJSONBody, validateRecordTreeQueryJSON)
	if !ok {
		return nil
	}
	page, err := s.storage.QueryProjectViewTree(ctx, actor, projectID, viewID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, recordTreeResponse(page))
}

type recordTreePageResponse struct {
	store.RecordTreePage
	Rows []recordTreeRowResponse `json:"rows"`
}

type recordTreeRowResponse struct {
	store.RecordTreeRow
	Record store.WorkItemQuerySnapshot `json:"record"`
}

func recordTreeResponse(page store.RecordTreePage) recordTreePageResponse {
	rows := make([]recordTreeRowResponse, 0, len(page.Rows))
	for _, row := range page.Rows {
		item := row.Record
		item.Parent, item.ChildCount = nil, nil
		rows = append(rows, recordTreeRowResponse{RecordTreeRow: row,
			Record: store.WorkItemQuerySnapshot{RecordQueryItem: item, Revision: item.WorkItemRevision}})
	}
	return recordTreePageResponse{RecordTreePage: page, Rows: rows}
}

func validateRecordTreeQueryJSON(raw []byte) error {
	return validateRecordTreeQueryOptions(raw, nil)
}

func validateRecordTreeQueryOptions(raw []byte, extra func(string, json.RawMessage) (bool, error)) error {
	var parent, level bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		parent = parent || name == "parentId"
		level = level || name == "parentLevel"
		known, err := validateRecordTreeQueryProperty(name, value)
		if !known && extra != nil {
			known, err = extra(name, value)
		}
		if !known {
			return errors.New("unknown tree query property")
		}
		return err
	})
	if err == nil && parent != level {
		return errors.New("parentId and parentLevel must be supplied together")
	}
	return err
}

func validateRecordTreeQueryProperty(name string, value json.RawMessage) (bool, error) {
	switch name {
	case "limit", "parentLevel", "expandDepth":
		maximum := 10
		switch name {
		case "limit":
			maximum = 100
		case "parentLevel":
			maximum = 9
		}
		var number int
		if json.Unmarshal(value, &number) != nil || number < 1 || number > maximum {
			return true, errors.New("invalid tree query " + name)
		}
	case "parentId":
		var id string
		if json.Unmarshal(value, &id) != nil || !store.ValidWorkItemID(id) {
			return true, errors.New("invalid tree parent work item id")
		}
	case "cursor":
		var cursor string
		if json.Unmarshal(value, &cursor) != nil || len(cursor) > 2048 {
			return true, errors.New("invalid tree cursor")
		}
	case "search":
		var search string
		if !utf8.Valid(value) || json.Unmarshal(value, &search) != nil || strings.ContainsRune(search, 0) || utf8.RuneCountInString(strings.TrimSpace(search)) > 200 {
			return true, errors.New("invalid tree search")
		}
	default:
		return false, nil
	}
	return true, nil
}

func validateProjectTreeViewSettingsJSON(raw json.RawMessage) error {
	var hasTreeID, hasDepth bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "treeId":
			hasTreeID = true
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid hierarchy tree identifier")
			}
		case "depth":
			hasDepth = true
			var depth int
			if json.Unmarshal(value, &depth) != nil || depth < 1 || depth > 10 {
				return errors.New("tree depth must be between 1 and 10")
			}
		case "rootSort":
			return validateTreeSortJSON(value)
		case "levels":
			var levels []json.RawMessage
			if json.Unmarshal(value, &levels) != nil || len(levels) > 9 {
				return errors.New("tree levels must be an array of at most nine overrides")
			}
			for _, level := range levels {
				if err := validateTreeLevelJSON(level); err != nil {
					return err
				}
			}
		case "hideEmptyAncestors":
			if string(value) != "true" && string(value) != "false" {
				return errors.New("hideEmptyAncestors must be a boolean")
			}
		default:
			return errors.New("unknown tree settings property")
		}
		return nil
	})
	if err == nil && (!hasTreeID || !hasDepth) {
		return errors.New("tree settings require treeId and depth")
	}
	return err
}

func validateTreeLevelJSON(raw json.RawMessage) error {
	var hasLevel, sort, formulaSort bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "level":
			hasLevel = true
			var level int
			if json.Unmarshal(value, &level) != nil || level < 2 || level > 10 {
				return errors.New("a tree level override must be between 2 and 10")
			}
		case "filter":
			nodes := 32
			return validateRecordFilterJSON(value, 1, &nodes)
		case "sort":
			sort = true
			return validateTreeSortJSON(value)
		case "formulaSort":
			formulaSort = true
			return validateRecordFormulaSortJSON(value)
		case "columns":
			var columns []string
			if json.Unmarshal(value, &columns) != nil || len(columns) > 84 {
				return errors.New("invalid tree level columns")
			}
			for _, id := range columns {
				if !validIdentifier(id) {
					return errors.New("invalid tree column identifier")
				}
			}
		default:
			return errors.New("unknown tree level property")
		}
		return nil
	})
	if err == nil && (!hasLevel || (sort && formulaSort)) {
		return errors.New("a tree level requires level and accepts one sort")
	}
	return err
}

func validateTreeSortJSON(value json.RawMessage) error {
	var sort string
	if json.Unmarshal(value, &sort) == nil {
		switch sort {
		case "created_asc", "created_desc", "title_asc", "title_desc":
			return nil
		}
	}
	return errors.New("invalid tree sort")
}
