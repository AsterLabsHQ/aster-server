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
			case strings.EqualFold(name, "children"):
				if err := validateFieldDefinitionHelpLinks(value); err != nil {
					return err
				}
			}
		}
	}
	return nil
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
