package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) simulateTemplateDraft(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.TemplateSimulationInput](ctx, maxConfigJSONBody, validateTemplateSimulationJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.SimulateTemplateDraft(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateTemplateSimulationJSON(raw []byte) error {
	return validateDefinitionSimulationJSON(raw, false)
}

func validateProjectDefinitionSimulationJSON(raw []byte) error {
	return validateDefinitionSimulationJSON(raw, true)
}

func validateDefinitionSimulationJSON(raw []byte, project bool) error {
	var hasBusinessLine, skipBusinessLineDefault bool
	err := validateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
		switch key {
		case "draftRevision", "typeId", "workflowId", "values", "roleAssignments":
			return nil
		case "baseProjectRevision":
			if project {
				return nil
			}
			return errors.New("project revision requires a project simulation")
		case "roleDefaultBindings":
			if project {
				return validateSimulationRoleDefaultBindingsJSON(value)
			}
			return errors.New("role default bindings require a project simulation")
		case "businessLineId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid business line identifier")
			}
			hasBusinessLine = true
		case "skipBusinessLineDefault":
			return json.Unmarshal(value, &skipBusinessLineDefault)
		case "roleAppearanceOverrides":
			return validateRoleAppearanceOverridesJSON(value, false)
		case "completedTaskDeliverableIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || !validIdentifiers(ids) {
				return errors.New("invalid sample deliverable identifiers")
			}
		case "nodeAssignees", "nodeAssigneeBindings", "completedNodeDeliverableIds":
			return validateObjectMembers(value, false, func(key string, members json.RawMessage) error {
				var ids []string
				if !validIdentifier(key) || json.Unmarshal(members, &ids) != nil || !validIdentifiers(ids) {
					return errors.New("invalid sample node, binding, deliverable or member identifiers")
				}
				return nil
			})
		case "taskDeliverableOutcomes":
			return validateSimulationDeliverableOutcomesJSON(value)
		case "trimmedNodeElementKeys":
			nodes, keys := 0, 0
			return validateObjectMembers(value, false, func(nodeID string, elements json.RawMessage) error {
				nodes++
				var ids []string
				if nodes > 50 || !validIdentifier(nodeID) || json.Unmarshal(elements, &ids) != nil ||
					!validUniqueIdentifiers(ids, 40) {
					return errors.New("invalid sample trimmed review elements")
				}
				keys += len(ids)
				if keys > 40 {
					return errors.New("too many sample trimmed review elements")
				}
				return nil
			})
		case "nodeDeliverableOutcomes":
			nodes := 0
			return validateObjectMembers(value, false, func(nodeID string, outcomes json.RawMessage) error {
				nodes++
				if nodes > 50 || !validIdentifier(nodeID) {
					return errors.New("invalid sample deliverable outcome node")
				}
				return validateSimulationDeliverableOutcomesJSON(outcomes)
			})
		case "steps":
			var steps []json.RawMessage
			if err := json.Unmarshal(value, &steps); err != nil {
				return err
			}
			for _, step := range steps {
				if err := validateDefinitionSimulationStepJSON(step); err != nil {
					return err
				}
			}
		default:
			return errors.New("unknown workflow simulation property")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasBusinessLine && skipBusinessLineDefault {
		return errors.New("supply a business line identifier or skip the default")
	}
	return nil
}

func validateSimulationDeliverableOutcomesJSON(raw []byte) error {
	bindings := 0
	return validateObjectMembers(raw, false, func(bindingID string, rawOutcome json.RawMessage) error {
		bindings++
		var outcome string
		if bindings > 40 || !validIdentifier(bindingID) || json.Unmarshal(rawOutcome, &outcome) != nil {
			return errors.New("invalid sample deliverable outcome")
		}
		switch outcome {
		case store.NodeConclusionPassed, store.NodeConclusionNeutral, store.NodeConclusionFailed:
			return nil
		default:
			return errors.New("invalid sample deliverable outcome")
		}
	})
}

func validateDefinitionSimulationStepJSON(raw []byte) error {
	var action string
	var hasConclusionInput bool
	err := validateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
		switch key {
		case "actorId", "targetStatusId", "nodeId", "targetNodeId", "reason", "values", "workTimeRegistered":
			return nil
		case "action":
			return json.Unmarshal(value, &action)
		case "conclusionId", "overallConclusionId":
			hasConclusionInput = true
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid simulation conclusion identifier")
			}
		case "comment":
			hasConclusionInput = true
			var comment string
			if json.Unmarshal(value, &comment) != nil || !validNodeConclusionComment(comment) {
				return errors.New("invalid simulation conclusion comment")
			}
		default:
			return errors.New("unknown simulation step property")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasConclusionInput && action != "confirm" {
		return errors.New("simulation conclusion requires a confirmation step")
	}
	return nil
}

func validateSimulationRoleDefaultBindingsJSON(raw []byte) error {
	count := 0
	return validateObjectMembers(raw, false, func(key string, members json.RawMessage) error {
		count++
		var ids []string
		if count > 200 || !validIdentifier(key) || json.Unmarshal(members, &ids) != nil || len(ids) > 50 || !validIdentifiers(ids) {
			return errors.New("invalid simulation role default bindings")
		}
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			if seen[id] {
				return errors.New("repeated simulation role default member")
			}
			seen[id] = true
		}
		return nil
	})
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
