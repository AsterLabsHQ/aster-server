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
	result, err := s.storage.RecordNodeSubmissionFlow(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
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
	if !input.Revision.Valid() || input.MemberIDs == nil || len(input.MemberIDs) > 50 || !validIdentifiers(input.MemberIDs) ||
		(roleSpecified && !validIdentifier(input.RoleID)) {
		return writeError(ctx, http.StatusBadRequest, "invalid_node_assignees", "supply the scoped node assignee revision, up to 50 member identifiers and a valid linked role identifier when specified")
	}
	vars := ctx.Vars()
	result, err := s.storage.SetRecordNodeAssignees(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) actOnRecordNode(ctx kratoshttp.Context, actor store.Principal) error {
	return s.enqueueRecordNodeAction(ctx, actor, false)
}

func (s service) actOnRecordNodeFromNotification(ctx kratoshttp.Context, actor store.Principal) error {
	return s.enqueueRecordNodeAction(ctx, actor, true)
}

func (s service) enqueueRecordNodeAction(ctx kratoshttp.Context, actor store.Principal, notification bool) error {
	input, ok, err := readRecordNodeActionInput(ctx)
	if err != nil || !ok {
		return err
	}
	key, ok := readNodeIntentKey(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	projectID, recordID, nodeID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId")
	var receipt store.RecordNodeIntentReceipt
	if notification {
		headers := ctx.Header().Values("Notification-Action-Token")
		if len(headers) != 1 || headers[0] == "" || len(headers[0]) > 4096 {
			return writeError(ctx, http.StatusNotFound, "member_notification_not_found", "notification action is unavailable")
		}
		receipt, err = s.storage.EnqueueRecordNodeNotificationIntent(ctx, actor, projectID, recordID, nodeID, key, headers[0], input)
	} else {
		receipt, err = s.storage.EnqueueRecordNodeIntent(ctx, actor, projectID, recordID, nodeID, key, input)
	}
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusAccepted, receipt)
}

func (s service) withdrawRecordNodeIntent(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	receipt, err := s.storage.WithdrawRecordNodeIntent(ctx, actor, vars.Get("projectId"), vars.Get("intentId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusAccepted, receipt)
}

func readNodeIntentKey(ctx kratoshttp.Context) (string, bool) {
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return "", false
	}
	if key == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key for the node submission")
		return "", false
	}
	return key, true
}

func readRecordNodeActionInput(ctx kratoshttp.Context) (store.RecordNodeActionInput, bool, error) {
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
		return store.RecordNodeActionInput{}, false, nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return store.RecordNodeActionInput{}, false, writeError(ctx, http.StatusBadRequest, "invalid_node_action", "supply the scoped node action revision and a positive attempt number")
	}
	switch input.Action {
	case "confirm", "return":
	case "override_confirm":
		reason := strings.TrimSpace(input.Reason)
		if targetSpecified || reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 1000 {
			return store.RecordNodeActionInput{}, false, writeError(ctx, http.StatusBadRequest, "invalid_node_action", "supply a reason of up to 1000 characters and omit the return target")
		}
	default:
		return store.RecordNodeActionInput{}, false, writeError(ctx, http.StatusBadRequest, "invalid_node_action", "select confirm, return, or override_confirm")
	}
	if input.TargetNodeID != "" && !validIdentifier(input.TargetNodeID) {
		return store.RecordNodeActionInput{}, false, writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid target node identifier")
	}
	if !validNodeConclusionComment(input.Comment) {
		return store.RecordNodeActionInput{}, false, writeError(ctx, http.StatusBadRequest, "invalid_node_conclusion_comment", "supply a comment of up to 1000 characters without NUL characters")
	}
	for id := range input.Values {
		if !validIdentifier(id) {
			return store.RecordNodeActionInput{}, false, writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid node form field identifier")
		}
	}
	return input, true, nil
}

func validNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= 1000
}
