package workitem

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// RecordNodeFlow handles GET /open/v1/projects/{projectId}/records/{recordId}/node-flow.
func (h *Handler) RecordNodeFlow(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.RecordNodeSubmissionFlow(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// SetRecordNodeAssignees handles PUT /open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/assignees.
func (h *Handler) SetRecordNodeAssignees(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	roleSpecified := false
	input, ok := readJSON[workitembiz.SetRecordNodeAssigneesInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, true, func(name string, _ json.RawMessage) error {
			roleSpecified = roleSpecified || name == "roleid"
			return nil
		})
	})
	if !ok {
		return nil
	}
	if !input.Revision.Valid() || input.MemberIDs == nil || len(input.MemberIDs) > 50 || !h.hooks.ValidIdentifiers(input.MemberIDs) ||
		(roleSpecified && !h.hooks.ValidIdentifier(input.RoleID)) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_assignees", "supply the scoped node assignee revision, up to 50 member identifiers and a valid linked role identifier when specified")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	result, err := h.service.SetRecordNodeAssignees(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

// ActOnRecordNode handles POST /open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:act.
func (h *Handler) ActOnRecordNode(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.enqueueRecordNodeAction(ctx, actor, false)
}

// ActOnRecordNodeFromNotification handles POST /open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:actFromNotification.
func (h *Handler) ActOnRecordNodeFromNotification(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.enqueueRecordNodeAction(ctx, actor, true)
}

func (h *Handler) enqueueRecordNodeAction(ctx kratoshttp.Context, actor workitembiz.Actor, notification bool) error {
	input, ok, err := h.readRecordNodeActionInput(ctx)
	if err != nil || !ok {
		return err
	}
	key, ok := h.readNodeIntentKey(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	projectID, recordID, nodeID := vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId")
	var receipt workitembiz.RecordNodeIntentReceipt
	if notification {
		headers := ctx.Header().Values("Notification-Action-Token")
		if len(headers) != 1 || headers[0] == "" || len(headers[0]) > 4096 {
			return h.hooks.WriteError(ctx, http.StatusNotFound, "member_notification_not_found", "notification action is unavailable")
		}
		receipt, err = h.service.EnqueueRecordNodeNotificationIntent(ctx, actor, projectID, recordID, nodeID, key, headers[0], input)
	} else {
		receipt, err = h.service.EnqueueRecordNodeIntent(ctx, actor, projectID, recordID, nodeID, key, input)
	}
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusAccepted, receipt)
}

// WithdrawRecordNodeIntent handles POST /open/v1/projects/{projectId}/record-node-intents/{intentId}:withdraw.
func (h *Handler) WithdrawRecordNodeIntent(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	receipt, err := h.service.WithdrawRecordNodeIntent(ctx, actor, vars.Get("projectId"), vars.Get("intentId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusAccepted, receipt)
}

func (h *Handler) readNodeIntentKey(ctx kratoshttp.Context) (string, bool) {
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return "", false
	}
	if key == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply an Idempotency-Key for the node submission")
		return "", false
	}
	return key, true
}

func (h *Handler) readRecordNodeActionInput(ctx kratoshttp.Context) (workitembiz.RecordNodeActionInput, bool, error) {
	targetSpecified := false
	input, ok := readJSON[workitembiz.RecordNodeActionInput](h, ctx, h.hooks.RecordValueJSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectMembers(raw, true, func(name string, _ json.RawMessage) error {
			if name == "targetnodeid" {
				targetSpecified = true
			}
			return nil
		})
	})
	if !ok {
		return workitembiz.RecordNodeActionInput{}, false, nil
	}
	if !input.Revision.Valid() || input.Attempt < 1 {
		return workitembiz.RecordNodeActionInput{}, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_action", "supply the scoped node action revision and a positive attempt number")
	}
	switch input.Action {
	case "confirm", "return":
	case "override_confirm":
		reason := strings.TrimSpace(input.Reason)
		if targetSpecified || reason == "" || strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 1000 {
			return workitembiz.RecordNodeActionInput{}, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_action", "supply a reason of up to 1000 characters and omit the return target")
		}
	default:
		return workitembiz.RecordNodeActionInput{}, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_action", "select confirm, return, or override_confirm")
	}
	if input.TargetNodeID != "" && !h.hooks.ValidIdentifier(input.TargetNodeID) {
		return workitembiz.RecordNodeActionInput{}, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid target node identifier")
	}
	if !validNodeConclusionComment(input.Comment) {
		return workitembiz.RecordNodeActionInput{}, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_node_conclusion_comment", "supply a comment of up to 1000 characters without NUL characters")
	}
	for id := range input.Values {
		if !h.hooks.ValidIdentifier(id) {
			return workitembiz.RecordNodeActionInput{}, false, h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid node form field identifier")
		}
	}
	return input, true, nil
}

func validNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= 1000
}
