package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

func validateConfigurationJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("expected a configuration object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := readConfigurationValue(decoder, 0); err != nil {
		return err
	}
	return validateDefinitionProperties(raw)
}

func validateDefinitionProperties(raw []byte) error {
	if err := validateConfigurationFormulaRollups(raw); err != nil {
		return err
	}
	if err := validateConfigurationFieldHelpLinks(raw); err != nil {
		return err
	}
	if err := validateDefinitionRelatedViewsJSON(raw); err != nil {
		return err
	}
	if err := validateDefinitionReviewElementsJSON(raw); err != nil {
		return err
	}
	return validateDefinitionWorkPolicies(raw)
}

// Draft definitions have a fixed shape. Reject nested duplicates before the
// standard decoder can treat case variants as aliases for the same property.
func readConfigurationValue(decoder *json.Decoder, depth int) error {
	if depth > 32 {
		return errors.New("configuration exceeds the supported nesting depth")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch token {
	case nil:
		return errors.New("explicit null configuration property")
	case json.Delim('{'):
		names := make(map[string]struct{})
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			for _, character := range name {
				if character > 0x7f {
					return errors.New("configuration property names must be ASCII")
				}
			}
			name = strings.ToLower(name)
			if _, exists := names[name]; exists {
				return errors.New("duplicate configuration property")
			}
			names[name] = struct{}{}
			if err := readConfigurationValue(decoder, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for decoder.More() {
			if err := readConfigurationValue(decoder, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}

// Field assignments use null to clear optional fields.
func validateFieldAssignmentsJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected a field assignment object")
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		id, ok := token.(string)
		if err != nil || !ok || !validIdentifier(id) || seen[id] {
			return errors.New("invalid or duplicate field assignment identifier")
		}
		seen[id] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if bytes.Equal(value, []byte("null")) {
			continue
		}
		valueDecoder := json.NewDecoder(bytes.NewReader(value))
		valueDecoder.UseNumber()
		if err := readConfigurationValue(valueDecoder, 5); err != nil {
			return err
		}
	}
	return nil
}

func validateRoleAppearanceOverridesJSON(raw []byte, requireChange bool) error {
	count := 0
	err := validateObjectMembers(raw, false, func(roleID string, value json.RawMessage) error {
		count++
		if count > 80 || !validIdentifier(roleID) {
			return errors.New("invalid role appearance identifiers")
		}
		if string(value) != "true" && string(value) != "false" {
			return errors.New("role appearance overrides must be boolean")
		}
		return nil
	})
	if err == nil && requireChange && count == 0 {
		return errors.New("at least one role appearance change is required")
	}
	return err
}
