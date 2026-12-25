package server

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

func validateConfigurationFieldHelpLinks(raw []byte) error {
	var configuration struct {
		Fields json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(raw, &configuration); err != nil {
		return err
	}
	return validateFieldDefinitionHelpLinks(configuration.Fields)
}

// The caller has already checked nested duplicate keys and nulls.
func validateFieldDefinitionHelpLinks(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var fields []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, field := range fields {
		for name, value := range field {
			switch {
			case strings.EqualFold(name, "helpLinks"):
				if name != "helpLinks" {
					return errors.New("use the helpLinks field property")
				}
				if err := validateFieldHelpLinkItems(value); err != nil {
					return err
				}
			case strings.EqualFold(name, "options"):
				if name != "options" {
					return errors.New("use the options field property")
				}
				if err := validateFieldOptionItems(value); err != nil {
					return err
				}
			case strings.EqualFold(name, "numberFormat"):
				if name != "numberFormat" {
					return errors.New("use the numberFormat field property")
				}
				if err := validateFieldNumberFormatJSON(value); err != nil {
					return err
				}
			case strings.EqualFold(name, "children"):
				if err := validateFieldDefinitionHelpLinks(value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateFieldOptionItems(raw json.RawMessage) error {
	var options []json.RawMessage
	if json.Unmarshal(raw, &options) != nil {
		return errors.New("options must be an array")
	}
	for _, option := range options {
		if err := validateObjectMembers(option, false, func(name string, value json.RawMessage) error {
			switch {
			case strings.EqualFold(name, "disabled"):
				var disabled *bool
				if name != "disabled" || json.Unmarshal(value, &disabled) != nil || disabled == nil {
					return errors.New("option disabled must be a boolean")
				}
			case strings.EqualFold(name, "parentId"):
				var parentID *string
				if name != "parentId" || json.Unmarshal(value, &parentID) != nil || parentID == nil {
					return errors.New("option parentId must be a string")
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func validateFieldNumberFormatJSON(raw json.RawMessage) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "decimals":
			var decimals *int
			if json.Unmarshal(value, &decimals) != nil || decimals == nil {
				return errors.New("numberFormat.decimals must be an integer")
			}
		case "grouping":
			var grouping *bool
			if json.Unmarshal(value, &grouping) != nil || grouping == nil {
				return errors.New("numberFormat.grouping must be a boolean")
			}
		case "style":
			var style *string
			if json.Unmarshal(value, &style) != nil || style == nil {
				return errors.New("numberFormat.style must be a string")
			}
		case "unit":
			var unit *string
			if json.Unmarshal(value, &unit) != nil || unit == nil {
				return errors.New("numberFormat.unit must be a string")
			}
		default:
			return errors.New("unknown numberFormat property")
		}
		return nil
	})
}

func validateFieldHelpLinkItems(raw json.RawMessage) error {
	var links []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &links) != nil || links == nil {
		return errors.New("helpLinks must be an array in valid UTF-8")
	}
	for _, link := range links {
		var label, url *string
		if err := validateObjectMembers(link, false, func(name string, value json.RawMessage) error {
			switch name {
			case "label":
				return json.Unmarshal(value, &label)
			case "url":
				return json.Unmarshal(value, &url)
			default:
				return errors.New("unknown help link property")
			}
		}); err != nil {
			return err
		}
		if label == nil || url == nil {
			return errors.New("each help link must have a label and URL")
		}
	}
	return nil
}
