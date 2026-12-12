package api

import (
	"encoding/json"
	"errors"
	"strings"

	"ones.local/backend/internal/contracts/workitemcontract"
)

func validateProjectNodeConclusionRulesJSON(raw []byte) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if !strings.EqualFold(name, "rules") {
			return nil
		}
		if name != "rules" {
			return errors.New("invalid review conclusion rules property")
		}
		var rules []json.RawMessage
		if err := json.Unmarshal(value, &rules); err != nil {
			return err
		}
		for _, rule := range rules {
			if err := validateProjectNodeConclusionRuleJSON(rule); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateProjectNodeConclusionRuleJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "optionId", "whenOptionIds", "comparison", "percent", "quorum", "source", "requiredElementsOnly"); err != nil {
		return err
	}
	var rule struct {
		OptionID             string   `json:"optionId"`
		WhenOptionIDs        []string `json:"whenOptionIds"`
		Comparison           string   `json:"comparison"`
		Percent              *int     `json:"percent"`
		Quorum               *int     `json:"quorum"`
		Source               *string  `json:"source"`
		RequiredElementsOnly *bool    `json:"requiredElementsOnly"`
	}
	if err := json.Unmarshal(raw, &rule); err != nil || !validIdentifier(rule.OptionID) ||
		len(rule.WhenOptionIDs) == 0 || !validUniqueIdentifiers(rule.WhenOptionIDs, 10) {
		return errors.New("review conclusion rule requires a result and distinct matching options")
	}
	switch rule.Comparison {
	case workitemcontract.NodeConclusionMoreThan, workitemcontract.NodeConclusionAtLeast:
		if rule.Percent == nil || *rule.Percent < 0 || *rule.Percent > 100 ||
			(rule.Comparison == workitemcontract.NodeConclusionMoreThan && *rule.Percent == 100) {
			return errors.New("review conclusion ratio requires a valid percent")
		}
	case workitemcontract.NodeConclusionVeto, workitemcontract.NodeConclusionUnanimous:
		if rule.Percent != nil {
			return errors.New("veto and unanimous rules do not take percent")
		}
	default:
		return errors.New("invalid review conclusion comparison")
	}
	if rule.Quorum != nil && *rule.Quorum < 1 {
		return errors.New("review conclusion quorum must be positive")
	}
	elements := rule.Source != nil && *rule.Source == workitemcontract.NodeConclusionRuleSourceElements
	if rule.Source != nil && !elements && *rule.Source != workitemcontract.NodeConclusionRuleSourcePersonal {
		return errors.New("invalid review conclusion rule source")
	}
	if !elements && rule.RequiredElementsOnly != nil {
		return errors.New("requiredElementsOnly applies to element rules")
	}
	if elements {
		for _, id := range rule.WhenOptionIDs {
			switch id {
			case workitemcontract.NodeConclusionPassed, workitemcontract.NodeConclusionFailed, workitemcontract.NodeConclusionNeutral:
			default:
				return errors.New("element rules require passed, failed, or neutral outcomes")
			}
		}
	}
	return nil
}
