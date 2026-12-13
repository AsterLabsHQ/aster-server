package definition

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (h *Handler) SimulateTemplateDraft(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := readJSONWithValidator[definitionbiz.TemplateSimulationInput](h, ctx, h.hooks.ConfigJSONBodyLimit, h.validateTemplateSimulationJSON)
	if !ok {
		return nil
	}
	result, err := h.service.SimulateTemplateDraft(ctx, actor, ctx.Vars().Get("templateId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateTemplateSimulationJSON(raw []byte) error {
	return h.ValidateDefinitionSimulationJSON(raw, false)
}

func (h *Handler) validateProjectDefinitionSimulationJSON(raw []byte) error {
	return h.ValidateDefinitionSimulationJSON(raw, true)
}

func (h *Handler) ValidateDefinitionSimulationJSON(raw []byte, project bool) error {
	var hasBusinessLine, skipBusinessLineDefault bool
	err := h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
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
				return h.validateSimulationRoleDefaultBindingsJSON(value)
			}
			return errors.New("role default bindings require a project simulation")
		case "businessLineId":
			var id string
			if json.Unmarshal(value, &id) != nil || !h.hooks.ValidIdentifier(id) {
				return errors.New("invalid business line identifier")
			}
			hasBusinessLine = true
		case "skipBusinessLineDefault":
			return json.Unmarshal(value, &skipBusinessLineDefault)
		case "roleAppearanceOverrides":
			return h.hooks.ValidateRoleAppearanceOverrides(value, false)
		case "completedTaskDeliverableIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || !h.hooks.ValidIdentifiers(ids) {
				return errors.New("invalid sample deliverable identifiers")
			}
		case "nodeAssignees", "nodeAssigneeBindings", "completedNodeDeliverableIds":
			return h.hooks.ValidateObjectMembers(value, false, func(key string, members json.RawMessage) error {
				var ids []string
				if !h.hooks.ValidIdentifier(key) || json.Unmarshal(members, &ids) != nil || !h.hooks.ValidIdentifiers(ids) {
					return errors.New("invalid sample node, binding, deliverable or member identifiers")
				}
				return nil
			})
		case "taskDeliverableOutcomes":
			return h.validateSimulationDeliverableOutcomesJSON(value)
		case "trimmedNodeElementKeys":
			nodes, keys := 0, 0
			return h.hooks.ValidateObjectMembers(value, false, func(nodeID string, elements json.RawMessage) error {
				nodes++
				var ids []string
				if nodes > 50 || !h.hooks.ValidIdentifier(nodeID) || json.Unmarshal(elements, &ids) != nil ||
					!h.hooks.ValidUniqueIdentifiers(ids, 40) {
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
			return h.hooks.ValidateObjectMembers(value, false, func(nodeID string, outcomes json.RawMessage) error {
				nodes++
				if nodes > 50 || !h.hooks.ValidIdentifier(nodeID) {
					return errors.New("invalid sample deliverable outcome node")
				}
				return h.validateSimulationDeliverableOutcomesJSON(outcomes)
			})
		case "steps":
			var steps []json.RawMessage
			if err := json.Unmarshal(value, &steps); err != nil {
				return err
			}
			for _, step := range steps {
				if err := h.validateDefinitionSimulationStepJSON(step); err != nil {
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

func (h *Handler) validateSimulationDeliverableOutcomesJSON(raw []byte) error {
	bindings := 0
	return h.hooks.ValidateObjectMembers(raw, false, func(bindingID string, rawOutcome json.RawMessage) error {
		bindings++
		var outcome string
		if bindings > 40 || !h.hooks.ValidIdentifier(bindingID) || json.Unmarshal(rawOutcome, &outcome) != nil {
			return errors.New("invalid sample deliverable outcome")
		}
		switch outcome {
		case definitionbiz.NodeConclusionPassed, definitionbiz.NodeConclusionNeutral, definitionbiz.NodeConclusionFailed:
			return nil
		default:
			return errors.New("invalid sample deliverable outcome")
		}
	})
}

func (h *Handler) validateDefinitionSimulationStepJSON(raw []byte) error {
	var action string
	var hasConclusionInput bool
	err := h.hooks.ValidateObjectMembers(raw, false, func(key string, value json.RawMessage) error {
		switch key {
		case "actorId", "targetStatusId", "nodeId", "targetNodeId", "reason", "values", "workTimeRegistered":
			return nil
		case "action":
			return json.Unmarshal(value, &action)
		case "conclusionId", "overallConclusionId":
			hasConclusionInput = true
			var id string
			if json.Unmarshal(value, &id) != nil || !h.hooks.ValidIdentifier(id) {
				return errors.New("invalid simulation conclusion identifier")
			}
		case "comment":
			hasConclusionInput = true
			var comment string
			if json.Unmarshal(value, &comment) != nil || !h.hooks.ValidNodeConclusionComment(comment) {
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

func (h *Handler) validateSimulationRoleDefaultBindingsJSON(raw []byte) error {
	count := 0
	return h.hooks.ValidateObjectMembers(raw, false, func(key string, members json.RawMessage) error {
		count++
		var ids []string
		if count > 200 || !h.hooks.ValidIdentifier(key) || json.Unmarshal(members, &ids) != nil || len(ids) > 50 || !h.hooks.ValidIdentifiers(ids) {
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
