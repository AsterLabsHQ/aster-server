package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) queryRecordsAcrossProjects(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossProjectRecordQueryInput](ctx, maxRecordValueJSONBody, validateCrossProjectRecordQueryJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.QueryRecordsAcrossProjects(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	items := make([]store.CrossProjectWorkItemSnapshot, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, store.CrossProjectWorkItemSnapshot{CrossProjectRecordQueryItem: item, Revision: item.WorkItemRevision})
	}
	return ctx.JSON(http.StatusOK, store.CrossProjectWorkItemQueryPage{CrossProjectRecordQueryPage: result, Items: items})
}

func validateCrossProjectRecordQueryJSON(raw []byte) error {
	var hasProjects bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projects":
			hasProjects = true
			var projects []json.RawMessage
			if json.Unmarshal(value, &projects) != nil || len(projects) < 1 || len(projects) > store.MaxCrossRecordProjects {
				return errors.New("supply between one and two hundred projects")
			}
			for _, project := range projects {
				if err := validateCrossRecordProjectJSON(project); err != nil {
					return err
				}
			}
		case "shared":
			return validateCrossProjectRecordSharedJSON(value)
		case "sort":
			return validateCrossProjectRecordSortJSON(value)
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid record query page size")
			}
		case "cursor":
		default:
			return errors.New("unknown cross-project record query property")
		}
		return nil
	})
	if err == nil && !hasProjects {
		return errors.New("projects is required")
	}
	return err
}

func validateCrossProjectRecordSortJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "fieldKey", "fieldKind", "direction"); err != nil {
		return err
	}
	var sort store.CrossProjectRecordSort
	if json.Unmarshal(raw, &sort) != nil || !sort.Valid() {
		return errors.New("sort requires a field key, a supported scalar field kind, and an asc or desc direction")
	}
	return nil
}

func validateCrossProjectRecordSharedJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("shared criteria must use valid UTF-8")
	}
	var hasCriterion bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		hasCriterion = true
		switch name {
		case "typeKeys":
			var keys []string
			if json.Unmarshal(value, &keys) != nil || len(keys) == 0 || len(keys) > 80 || !validIdentifiers(keys) {
				return errors.New("supply between one and eighty valid shared type keys")
			}
			seen := make(map[string]bool, len(keys))
			for _, key := range keys {
				if seen[key] {
					return errors.New("shared type keys must be distinct")
				}
				seen[key] = true
			}
		case "search":
			var search string
			if json.Unmarshal(value, &search) != nil {
				return errors.New("shared search must be a string")
			}
			if strings.TrimSpace(search) == "" || utf8.RuneCountInString(search) > 200 || strings.ContainsRune(search, 0) {
				return errors.New("shared search must have between one and two hundred characters")
			}
		case "filter":
			remaining := 32
			return validateCrossProjectPortableFilterJSON(value, 1, &remaining)
		default:
			return errors.New("unknown shared query property")
		}
		return nil
	})
	if err == nil && !hasCriterion {
		return errors.New("shared query requires at least one criterion")
	}
	return err
}

func validateCrossProjectPortableFilterJSON(raw []byte, depth int, remaining *int) error {
	return validatePortableFilterWithAnchorJSON(raw, depth, remaining, false)
}

func validatePortableFilterWithAnchorJSON(raw []byte, depth int, remaining *int, allowAnchor bool) error {
	if depth > 4 || *remaining == 0 {
		return errors.New("portable filter exceeds its complexity limit")
	}
	(*remaining)--
	var properties int
	var children []json.RawMessage
	var fieldKey, fieldKind, operator string
	var hasValue, hasAnchor bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		properties++
		switch name {
		case "all", "any":
			return json.Unmarshal(value, &children)
		case "fieldKey":
			return json.Unmarshal(value, &fieldKey)
		case "fieldKind":
			return json.Unmarshal(value, &fieldKind)
		case "operator":
			return json.Unmarshal(value, &operator)
		case "value":
			hasValue = true
			return validateCrossProjectPortableFilterValueJSON(value)
		case "anchorFieldId":
			var fieldID string
			if !allowAnchor || json.Unmarshal(value, &fieldID) != nil || !validIdentifier(fieldID) {
				return errors.New("anchorFieldId must identify a field in a related view source")
			}
			hasAnchor = true
			return nil
		default:
			return errors.New("unknown portable filter property")
		}
	})
	if err != nil {
		return err
	}
	if children != nil {
		if properties != 1 || len(children) == 0 || len(children) > *remaining {
			return errors.New("invalid portable filter group")
		}
		for _, child := range children {
			if err := validatePortableFilterWithAnchorJSON(child, depth+1, remaining, allowAnchor); err != nil {
				return err
			}
		}
		return nil
	}
	if !validIdentifier(fieldKey) || fieldKind == "" || operator == "" {
		return errors.New("portable filter requires a field key, kind, and operator")
	}
	if hasAnchor {
		if hasValue || operator != "eq" {
			return errors.New("anchorFieldId requires operator eq and excludes a literal value")
		}
		switch fieldKind {
		case "text", "number", "percentage", "boolean", "date", "url":
			return nil
		default:
			return errors.New("anchorFieldId requires a supported scalar kind")
		}
	}
	if requiresValue := operator != "is_empty" && operator != "is_set"; requiresValue != hasValue {
		return errors.New("invalid portable filter value presence")
	}
	return nil
}

func validateCrossProjectPortableFilterValueJSON(raw json.RawMessage) error {
	switch bytes.TrimSpace(raw)[0] {
	case '{':
		return validateFieldDateRangeJSON(raw)
	case '[':
		var values []*string
		if json.Unmarshal(raw, &values) != nil || len(values) > 100 {
			return errors.New("portable multi-value filter requires at most one hundred strings")
		}
		for _, value := range values {
			if value == nil || *value == "" || utf8.RuneCountInString(*value) > 120 {
				return errors.New("invalid portable multi-value filter entry")
			}
		}
	}
	return nil
}

func validateCrossRecordProjectJSON(raw []byte) error {
	var hasID, hasQuery, hasTypeQueries bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projectId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid project identifier")
			}
			hasID = true
		case "typeMappings":
			return validateCrossProjectRecordTypeMappingsJSON(value)
		case "fieldMappings":
			return validateCrossProjectRecordFieldMappingsJSON(value)
		case "query":
			hasQuery = true
			return validateCrossProjectRecordLocalQueryJSON(value, false)
		case "typeQueries":
			hasTypeQueries = true
			return validateCrossProjectRecordTypeQueriesJSON(value)
		default:
			return errors.New("unknown project query property")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !hasID {
		return errors.New("projectId is required")
	}
	if hasQuery && hasTypeQueries {
		return errors.New("use either the project query or typeQueries")
	}
	return nil
}

func validateCrossProjectRecordLocalQueryJSON(raw []byte, typeScoped bool) error {
	allowed := []string{"statusIds", "search", "displayCode", "assigneeId", "businessLineId", "businessLineFilter", "filter", "fieldIds"}
	if !typeScoped {
		allowed = append(allowed, "typeIds")
	}
	if err := validateObjectProperties(raw, allowed...); err != nil {
		return err
	}
	return validateRecordQueryJSON(raw)
}

func validateCrossProjectRecordTypeQueriesJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > store.MaxCrossProjectRecordSources {
		return errors.New("supply between one and two hundred project type queries")
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		var typeID string
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			switch name {
			case "typeId":
				if json.Unmarshal(value, &typeID) != nil || !validIdentifier(typeID) {
					return errors.New("invalid local work item type identifier")
				}
				return nil
			case "query":
				return validateCrossProjectRecordLocalQueryJSON(value, true)
			default:
				return errors.New("unknown project type query property")
			}
		})
		if err != nil {
			return err
		}
		if typeID == "" || seen[typeID] {
			return errors.New("project type queries require distinct typeId values")
		}
		seen[typeID] = true
	}
	return nil
}

func validateCrossProjectRecordTypeMappingsJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > store.MaxCrossProjectRecordTypeMappings {
		return errors.New("supply between one and eighty project type mappings")
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		var mapping store.CrossProjectRecordTypeMapping
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			var key string
			if json.Unmarshal(value, &key) != nil || !validIdentifier(key) {
				return errors.New("invalid project type mapping key")
			}
			switch name {
			case "typeKey":
				mapping.TypeKey = key
			case "projectTypeKey":
				mapping.ProjectTypeKey = key
			default:
				return errors.New("unknown project type mapping property")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if mapping.TypeKey == "" || mapping.ProjectTypeKey == "" || seen[mapping.TypeKey] {
			return errors.New("project type mapping requires a distinct typeKey and a projectTypeKey")
		}
		seen[mapping.TypeKey] = true
	}
	return nil
}

func validateCrossProjectRecordFieldMappingsJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > store.MaxCrossProjectRecordFieldMappings {
		return errors.New("supply between one and thirty-two project field mappings")
	}
	seen := make(map[[2]string]bool, len(entries))
	for _, entry := range entries {
		var mapping store.CrossProjectRecordFieldMapping
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			if name == "optionMappings" {
				return validateCrossProjectRecordOptionMappingsJSON(value)
			}
			var key string
			if json.Unmarshal(value, &key) != nil || !validIdentifier(key) {
				return errors.New("invalid project field mapping key")
			}
			switch name {
			case "fieldKey":
				mapping.FieldKey = key
			case "projectFieldKey":
				mapping.ProjectFieldKey = key
			case "typeKey":
				mapping.TypeKey = key
			default:
				return errors.New("unknown project field mapping property")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if mapping.FieldKey == "" || mapping.ProjectFieldKey == "" {
			return errors.New("project field mapping requires fieldKey and projectFieldKey")
		}
		pair := [2]string{mapping.FieldKey, mapping.TypeKey}
		if seen[pair] {
			return errors.New("project field mappings must have distinct fieldKey and typeKey pairs")
		}
		seen[pair] = true
	}
	return nil
}

func validateCrossProjectRecordOptionMappingsJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) == 0 || len(entries) > store.MaxCrossProjectRecordOptionMappings {
		return errors.New("supply between one and eighty project option mappings")
	}
	for _, entry := range entries {
		var properties int
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			if name != "label" && name != "projectLabel" {
				return errors.New("unknown project option mapping property")
			}
			var label string
			if !utf8.Valid(value) || json.Unmarshal(value, &label) != nil || label == "" || strings.TrimSpace(label) != label ||
				utf8.RuneCountInString(label) > 120 || strings.ContainsRune(label, 0) {
				return errors.New("project option mapping labels must contain one to one hundred twenty characters without surrounding whitespace")
			}
			properties++
			return nil
		})
		if err != nil {
			return err
		}
		if properties != 2 {
			return errors.New("project option mapping requires label and projectLabel")
		}
	}
	return nil
}
