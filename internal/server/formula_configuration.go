package server

import (
	"encoding/json"
	"errors"
)

func validateConfigurationFormulaRollups(raw []byte) error {
	var configuration struct {
		Fields json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(raw, &configuration); err != nil {
		return err
	}
	return validateFieldFormulaRollups(configuration.Fields)
}

func validateFieldFormulaRollups(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var fields []struct {
		Formula struct {
			Expression json.RawMessage `json:"expression"`
		} `json:"formula"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, field := range fields {
		if err := validateFormulaRollupLeaves(field.Formula.Expression, 0); err != nil {
			return err
		}
	}
	return nil
}

func validateFormulaRollupLeaves(raw json.RawMessage, depth int) error {
	// Formula depth is checked again by the definition validator. Limit the
	// structural scan even on older configuration endpoints before that check.
	if len(raw) == 0 || depth > 32 {
		return nil
	}
	var node struct {
		Op             string            `json:"op"`
		RollupID       json.RawMessage   `json:"rollupId"`
		StatusCategory json.RawMessage   `json:"statusCategory"`
		Args           []json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(raw, &node); err != nil {
		return err
	}
	if node.Op == "rollup" {
		var id string
		if json.Unmarshal(node.RollupID, &id) != nil || !validIdentifier(id) {
			return errors.New("a rollup expression requires a valid rollupId")
		}
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			switch name {
			case "op", "rollupId":
				return nil
			case "statusCategory":
				var category string
				if json.Unmarshal(value, &category) == nil && (category == "todo" || category == "in_progress" || category == "done") {
					return nil
				}
				return errors.New("invalid rollup formula status category")
			default:
				return errors.New("a rollup expression only accepts op, rollupId and statusCategory")
			}
		})
	}
	if node.RollupID != nil || node.StatusCategory != nil {
		return errors.New("rollupId and statusCategory require a rollup expression")
	}
	for _, arg := range node.Args {
		if err := validateFormulaRollupLeaves(arg, depth+1); err != nil {
			return err
		}
	}
	return nil
}
