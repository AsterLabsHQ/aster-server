package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) recordNodeFlow(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.RecordNodeFlow(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) setRecordNodeAssignees(ctx kratoshttp.Context, actor store.Principal) error {
	roleSpecified := false
	input, ok := readJSONWithValidator[store.SetRecordNodeAssigneesInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectMembers(raw, true, func(name string, _ json.RawMessage) error {
			roleSpecified = roleSpecified || name == "roleid"
			return nil
		})
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.MemberIDs == nil || len(input.MemberIDs) > 50 || !validIdentifiers(input.MemberIDs) ||
		(roleSpecified && !validIdentifier(input.RoleID)) {
		return writeError(ctx, http.StatusBadRequest, "invalid_node_assignees", "supply a work item revision, up to 50 member identifiers and a valid linked role identifier when specified")
	}
	vars := ctx.Vars()
	result, err := s.storage.SetRecordNodeAssignees(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) actOnRecordNode(ctx kratoshttp.Context, actor store.Principal) error {
	targetSpecified := false
	input, ok := readJSONWithValidator[store.RecordNodeActionInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateObjectMembers(raw, true, func(name string, _ json.RawMessage) error {
			if name == "targetnodeid" {
				targetSpecified = true
			}
			return nil
		})
	})
	if !ok {
		return nil
	}
	if input.Revision < 1 || input.Attempt < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_node_action", "supply the work item revision and a positive attempt number")
	}
	switch input.Action {
	case "confirm", "return":
	case "override_confirm":
		reason := strings.TrimSpace(input.Reason)
		if targetSpecified || reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 1000 {
			return writeError(ctx, http.StatusBadRequest, "invalid_node_action", "supply a reason of up to 1000 characters and omit the return target")
		}
	default:
		return writeError(ctx, http.StatusBadRequest, "invalid_node_action", "select confirm, return, or override_confirm")
	}
	if input.TargetNodeID != "" && !validIdentifier(input.TargetNodeID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid target node identifier")
	}
	if !validNodeConclusionComment(input.Comment) {
		return writeError(ctx, http.StatusBadRequest, "invalid_node_conclusion_comment", "supply a comment of up to 1000 characters without NUL characters")
	}
	for id := range input.Values {
		if !validIdentifier(id) {
			return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid node form field identifier")
		}
	}
	vars := ctx.Vars()
	result, err := s.storage.ActOnRecordNode(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= 1000
}
