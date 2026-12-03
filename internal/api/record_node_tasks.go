package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listRecordNodeTasks(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.ListRecordNodeTasks(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) getRecordTaskNodeBinding(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	result, err := s.storage.GetRecordTaskNodeBinding(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("taskId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

type setRecordTaskNodeBody struct {
	BindingRevision store.RecordTaskNodeBindingRevision `json:"bindingRevision"`
	NodeID          json.RawMessage                     `json:"nodeId"`
}

func (s service) setRecordTaskNode(ctx kratoshttp.Context, actor store.Principal) error {
	body, ok := readJSONWithValidator[setRecordTaskNodeBody](ctx, maxJSONBody, validateSetRecordTaskNodeJSON)
	if !ok {
		return nil
	}
	var nodeID string
	if err := json.Unmarshal(body.NodeID, &nodeID); err != nil {
		writeJSONError(ctx, err)
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.SetRecordTaskNode(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("taskId"), store.SetRecordTaskNodeInput{
		BindingRevision: body.BindingRevision, NodeID: nodeID,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateSetRecordTaskNodeJSON(raw []byte) error {
	if err := validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		switch name {
		case "bindingRevision", "nodeId":
			return nil
		default:
			return errors.New("unknown object property")
		}
	}, "bindingRevision", "nodeId"); err != nil {
		return err
	}
	var body setRecordTaskNodeBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	if !body.BindingRevision.Valid() || body.NodeID == nil {
		return errors.New("valid bindingRevision and nodeId are required")
	}
	if string(body.NodeID) != "null" {
		var nodeID string
		if err := json.Unmarshal(body.NodeID, &nodeID); err != nil || !validIdentifier(nodeID) {
			return errors.New("invalid node identifier")
		}
	}
	return nil
}
