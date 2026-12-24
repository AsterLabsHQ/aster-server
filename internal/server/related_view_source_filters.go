package server

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func validateDefinitionRelatedViewsJSON(raw []byte) error {
	var definition struct {
		Forms []struct {
			DetailLayout struct {
				Tabs []struct {
					RelatedViews []json.RawMessage `json:"relatedViews"`
				} `json:"tabs"`
			} `json:"detailLayout"`
		} `json:"forms"`
	}
	if err := json.Unmarshal(raw, &definition); err != nil {
		return err
	}
	for _, form := range definition.Forms {
		for _, tab := range form.DetailLayout.Tabs {
			for _, view := range tab.RelatedViews {
				if err := validateDefinitionRelatedViewJSON(view); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateDefinitionRelatedViewJSON(raw json.RawMessage) error {
	var treeMode, treeSettings, listSettings bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch {
		case strings.EqualFold(name, "nameTemplate"):
			if name != "nameTemplate" {
				return errors.New("use the nameTemplate related view property")
			}
			return validateRelatedViewNameTemplateJSON(value)
		case strings.EqualFold(name, "defaultOperations"):
			listSettings = true
			var operations struct {
				Filter json.RawMessage `json:"filter"`
			}
			if err := json.Unmarshal(value, &operations); err != nil {
				return err
			}
			if operations.Filter != nil {
				nodes := viewsmodel.MaxRecordFilterNodes
				return validateRecordFilterJSON(operations.Filter, 1, &nodes)
			}
		case strings.EqualFold(name, "sources"):
			listSettings = true
			return validateDefinitionRelatedViewSourcesJSON(value)
		case strings.EqualFold(name, "columns"), strings.EqualFold(name, "collaborators"):
			listSettings = true
		case strings.EqualFold(name, "mode"):
			var mode string
			if name != "mode" || json.Unmarshal(value, &mode) != nil || mode != "tree" {
				return errors.New("use tree for a configured related view mode")
			}
			treeMode = true
		case strings.EqualFold(name, "tree"):
			if name != "tree" {
				return errors.New("use the tree related view property")
			}
			treeSettings = true
			return validateProjectTreeViewSettingsJSON(value)
		}
		return nil
	})
	if err == nil && (treeMode != treeSettings || (treeMode && listSettings)) {
		return errors.New("related tree mode requires tree settings and cannot include list settings")
	}
	return err
}

func validateDefinitionRelatedViewSourcesJSON(raw json.RawMessage) error {
	var sources []struct {
		Filter           json.RawMessage `json:"filter"`
		CrossSpaceFilter json.RawMessage `json:"crossSpaceFilter"`
	}
	if err := json.Unmarshal(raw, &sources); err != nil {
		return err
	}
	for _, source := range sources {
		if source.Filter != nil {
			nodes := viewsmodel.MaxRecordFilterNodes
			if err := validateRecordFilterWithAnchorJSON(source.Filter, 1, &nodes, true); err != nil {
				return err
			}
		}
		if source.CrossSpaceFilter != nil {
			nodes := 32
			if err := validatePortableFilterWithAnchorJSON(source.CrossSpaceFilter, 1, &nodes, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRelatedViewNameTemplateJSON(raw json.RawMessage) error {
	var parts []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &parts) != nil || len(parts) < 1 || len(parts) > 12 {
		return errors.New("nameTemplate requires an ordered array of one to twelve parts")
	}
	var hasReference bool
	for _, part := range parts {
		properties := 0
		if err := validateObjectMembers(part, false, func(name string, value json.RawMessage) error {
			properties++
			switch name {
			case "text":
				var literal string
				return json.Unmarshal(value, &literal)
			case "recordTitle":
				var title bool
				if json.Unmarshal(value, &title) != nil || !title {
					return errors.New("recordTitle must be true")
				}
				hasReference = true
			case "fieldId":
				var id string
				if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
					return errors.New("nameTemplate fieldId must be a valid field identifier")
				}
				hasReference = true
			default:
				return errors.New("unknown nameTemplate part property")
			}
			return nil
		}); err != nil {
			return err
		}
		if properties != 1 {
			return errors.New("a nameTemplate part requires exactly one value")
		}
	}
	if !hasReference {
		return errors.New("nameTemplate requires a title or field reference")
	}
	return nil
}
