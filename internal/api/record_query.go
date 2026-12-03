package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listRecords(ctx kratoshttp.Context, actor store.Principal) error {
	params, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, values := range params {
		switch key {
		case "typeId", "statusId":
		case "search", "assigneeId", "businessLineId", "hasNewWorkflowVersion", "sort", "limit", "cursor":
			if len(values) > 1 {
				return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single value for "+key)
			}
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown record list query parameter")
		}
	}
	input := store.RecordQueryInput{TypeIDs: params["typeId"], StatusIDs: params["statusId"], Search: params.Get("search"),
		AssigneeID: params.Get("assigneeId"), BusinessLineID: params.Get("businessLineId"), Sort: params.Get("sort"), Cursor: params.Get("cursor")}
	if params.Has("businessLineId") && !validIdentifier(input.BusinessLineID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a valid business line identifier")
	}
	if params.Has("hasNewWorkflowVersion") {
		value := params.Get("hasNewWorkflowVersion")
		if value != "true" && value != "false" {
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "hasNewWorkflowVersion must be true or false")
		}
		hasNewVersion := value == "true"
		input.HasNewWorkflowVersion = &hasNewVersion
	}
	if params.Has("limit") {
		limit, err := strconv.Atoi(params.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
		input.Limit = limit
	}
	return s.respondRecordQuery(ctx, actor, input)
}

func (s service) queryRecords(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.RecordQueryInput](ctx, maxRecordValueJSONBody, validateRecordQueryJSON)
	if !ok {
		return nil
	}
	return s.respondRecordQuery(ctx, actor, input)
}

func validateRecordQueryJSON(raw []byte) error {
	if err := validateObject(raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields["sort"] != nil && fields["formulaSort"] != nil {
		return errors.New("choose either sort or formulaSort")
	}
	for key, value := range fields {
		switch key {
		case "typeIds", "statusIds", "search", "assigneeId", "viewId", "fieldIds", "sort", "cursor":
		case "formulaSort":
			if err := validateRecordFormulaSortJSON(value); err != nil {
				return err
			}
		case "displayCode":
			var code string
			if json.Unmarshal(value, &code) != nil || code == "" {
				return errors.New("invalid work item display code")
			}
		case "businessLineId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid business line identifier")
			}
		case "businessLineFilter":
			if err := validateBusinessLineFilterJSON(value); err != nil {
				return err
			}
		case "hasNewWorkflowVersion":
			if string(value) != "true" && string(value) != "false" {
				return errors.New("hasNewWorkflowVersion must be a boolean")
			}
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid record query page size")
			}
		case "filter":
			nodes := 32
			if err := validateRecordFilterJSON(value, 1, &nodes); err != nil {
				return err
			}
		default:
			return errors.New("unknown record query property")
		}
	}
	return nil
}

func validateRecordFormulaSortJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "fieldId", "direction"); err != nil {
		return err
	}
	var sort struct {
		FieldID   string `json:"fieldId"`
		Direction string `json:"direction"`
	}
	if json.Unmarshal(raw, &sort) != nil || !validIdentifier(sort.FieldID) || (sort.Direction != "asc" && sort.Direction != "desc") {
		return errors.New("formulaSort requires a valid fieldId and direction asc or desc")
	}
	return nil
}

func validateBusinessLineFilterJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "lineIds", "routingKeys", "includeDescendants", "includeUnassigned"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "lineIds", "routingKeys":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || len(ids) > 40 {
				return errors.New("invalid business line filter selectors")
			}
			for _, id := range ids {
				if !validIdentifier(id) {
					return errors.New("invalid business line filter identifier")
				}
			}
		case "includeDescendants", "includeUnassigned":
			var enabled bool
			if json.Unmarshal(value, &enabled) != nil {
				return errors.New("invalid business line filter option")
			}
		}
		return nil
	})
}

func validateRecordFilterJSON(raw []byte, depth int, nodes *int) error {
	return validateRecordFilterWithAnchorJSON(raw, depth, nodes, false)
}

func validateRecordFilterWithAnchorJSON(raw []byte, depth int, nodes *int, allowAnchor bool) error {
	if depth > 4 || *nodes == 0 {
		return errors.New("record filter exceeds its complexity limit")
	}
	*nodes = *nodes - 1
	if err := validateObject(raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key, value := range fields {
		switch key {
		case "fieldId", "operator", "value":
		case "anchorFieldId":
			var fieldID, anchorFieldID, operator string
			if !allowAnchor || len(fields) != 3 || json.Unmarshal(value, &anchorFieldID) != nil ||
				json.Unmarshal(fields["fieldId"], &fieldID) != nil || json.Unmarshal(fields["operator"], &operator) != nil ||
				!validIdentifier(fieldID) || !validIdentifier(anchorFieldID) || operator != "eq" {
				return errors.New("anchorFieldId requires fieldId and operator eq in a related view source")
			}
		case "all", "any":
			var children []json.RawMessage
			if len(fields) != 1 || json.Unmarshal(value, &children) != nil || len(children) == 0 || len(children) > *nodes {
				return errors.New("invalid record filter group")
			}
			for _, child := range children {
				if err := validateRecordFilterWithAnchorJSON(child, depth+1, nodes, allowAnchor); err != nil {
					return err
				}
			}
		default:
			return errors.New("unknown record filter property")
		}
	}
	return nil
}

func (s service) respondRecordQuery(ctx kratoshttp.Context, actor store.Principal, input store.RecordQueryInput) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	result, err := s.storage.QueryRecords(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	items := make([]store.WorkItemQuerySnapshot, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, store.WorkItemQuerySnapshot{RecordQueryItem: item, Revision: item.WorkItemRevision})
	}
	return ctx.JSON(http.StatusOK, store.WorkItemQueryPage{RecordQueryPage: result, Items: items})
}
