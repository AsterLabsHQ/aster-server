package server

import (
	"encoding/json"
	"errors"
	"strings"
)

func validateDefinitionReviewElementsJSON(raw []byte) error {
	var definition struct {
		Types         []json.RawMessage `json:"types"`
		NodeResources []json.RawMessage `json:"nodeResources"`
		Workflows     []struct {
			NodeFlow struct {
				Nodes []json.RawMessage `json:"nodes"`
			} `json:"nodeFlow"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(raw, &definition); err != nil {
		return err
	}
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if !strings.EqualFold(name, "reviewElements") {
			return nil
		}
		if name != "reviewElements" {
			return errors.New("invalid reviewElements property")
		}
		var elements []json.RawMessage
		if err := json.Unmarshal(value, &elements); err != nil {
			return err
		}
		for _, element := range elements {
			if err := validateObjectProperties(element, "key", "targetTypeId", "workflowId", "title", "requireCompletion", "values",
				"conditions", "conclusionNodeId", "requireConclusion", "trimmable"); err != nil {
				return err
			}
			if err := validateObjectMembers(element, false, func(property string, raw json.RawMessage) error {
				if property == "conditions" {
					return validateReviewElementConditionsJSON(raw)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, kind := range definition.Types {
		if err := validateReviewElementBindingsJSON(kind, false, false); err != nil {
			return err
		}
	}
	for _, resource := range definition.NodeResources {
		if err := validateReviewElementBindingsJSON(resource, true, true); err != nil {
			return err
		}
		if err := validateNodeReviewSettingsJSON(resource); err != nil {
			return err
		}
	}
	for _, workflow := range definition.Workflows {
		for _, node := range workflow.NodeFlow.Nodes {
			if err := validateReviewElementBindingsJSON(node, true, false); err != nil {
				return err
			}
			if err := validateNodeReviewSettingsJSON(node); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateNodeReviewSettingsJSON(node json.RawMessage) error {
	return validateObjectMembers(node, false, func(name string, value json.RawMessage) error {
		switch strings.ToLower(name) {
		case "conclusion":
			if name != "conclusion" {
				return errors.New("invalid review conclusion property")
			}
			return validateProjectNodeConclusionRulesJSON(value)
		case "trimroleids":
			var ids []string
			if name != "trimRoleIds" || json.Unmarshal(value, &ids) != nil || !validUniqueIdentifiers(ids, 80) {
				return errors.New("invalid review element trim role identifiers")
			}
		case "issues":
			if name != "issues" {
				return errors.New("invalid review issues property")
			}
			if err := validateObjectProperties(value, "typeId", "relationId", "blockCompletion"); err != nil {
				return err
			}
			var settings struct {
				TypeID          string  `json:"typeId"`
				RelationID      string  `json:"relationId"`
				BlockCompletion *string `json:"blockCompletion"`
			}
			if err := json.Unmarshal(value, &settings); err != nil || !validIdentifier(settings.TypeID) || !validIdentifier(settings.RelationID) {
				return errors.New("review issues require typeId and relationId")
			}
			if settings.BlockCompletion != nil && (*settings.BlockCompletion != "none" && *settings.BlockCompletion != "open_issues") {
				return errors.New("invalid review issue completion policy")
			}
		}
		return nil
	})
}

func validUniqueIdentifiers(ids []string, limit int) bool {
	if len(ids) > limit || !validIdentifiers(ids) {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func validateReviewElementBindingsJSON(owner json.RawMessage, allowReferences, generationOnly bool) error {
	return validateObjectMembers(owner, false, func(name string, raw json.RawMessage) error {
		if !strings.EqualFold(name, "planDeliverables") {
			return nil
		}
		if name != "planDeliverables" {
			return errors.New("invalid planDeliverables property")
		}
		return validateObjectMembers(raw, false, func(property string, raw json.RawMessage) error {
			if property != "generate" {
				if generationOnly || strings.EqualFold(property, "generate") {
					return errors.New("invalid planDeliverables property")
				}
				return nil
			}
			var entries []json.RawMessage
			if err := json.Unmarshal(raw, &entries); err != nil {
				return err
			}
			for _, entry := range entries {
				if err := validateReviewElementBindingJSON(entry, allowReferences); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func validateReviewElementBindingJSON(raw json.RawMessage, allowReferences bool) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if _, reference := fields["elementKey"]; !reference {
		for name := range fields {
			switch strings.ToLower(name) {
			case "elementkey", "overrides":
				return errors.New("review element references require an elementKey property")
			case "trimmable":
				return errors.New("trimmable is a review element library property")
			}
		}
		return nil
	}
	if !allowReferences {
		return errors.New("review element references require a workflow node or node resource")
	}
	if err := validateObjectProperties(raw, "id", "elementKey", "overrides"); err != nil {
		return err
	}
	for _, property := range []string{"id", "elementKey"} {
		var identifier string
		if err := json.Unmarshal(fields[property], &identifier); err != nil || !validIdentifier(identifier) {
			return errors.New("review element bindings require an id and elementKey")
		}
	}
	if overrides := fields["overrides"]; overrides != nil {
		if err := validateObjectProperties(overrides, "conditions", "requireCompletion"); err != nil {
			return err
		}
		return validateObjectMembers(overrides, false, func(property string, raw json.RawMessage) error {
			if property == "conditions" {
				return validateReviewElementConditionsJSON(raw)
			}
			return nil
		})
	}
	return nil
}

func validateReviewElementConditionsJSON(raw json.RawMessage) error {
	var conditions []json.RawMessage
	if err := json.Unmarshal(raw, &conditions); err != nil {
		return err
	}
	for _, condition := range conditions {
		if err := validateObjectProperties(condition, "fieldId", "equals"); err != nil {
			return err
		}
	}
	return nil
}
