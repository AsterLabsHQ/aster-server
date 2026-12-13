package planning

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// RecordNodeTaskRoutes returns the record node task listing and task-node
// binding routes in exact router registration order.
func (h *Handler) RecordNodeTaskRoutes() []ActorRoute {
	workItemsRead := []string{scopeWorkItemsRead}
	workItemsReadWrite := []string{scopeWorkItemsRead, scopeWorkItemsWrite}
	return []ActorRoute{
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/tasks",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.listRecordNodeTasks,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodGet,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsRead},
			},
			Handler: h.getRecordTaskNodeBinding,
		},
		{
			Entry: routeauth.HTTPEntry{
				Method:            http.MethodPut,
				Path:              "/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node",
				Credentials:       authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{workItemsReadWrite},
			},
			Handler: h.setRecordTaskNode,
		},
	}
}

func (h *Handler) listRecordNodeTasks(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	if h.nodeTasks == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("node tasks service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.nodeTasks.ListRecordNodeTasks(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("nodeId"))
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) getRecordTaskNodeBinding(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	if h.nodeTasks == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("node tasks service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.nodeTasks.GetRecordTaskNodeBinding(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("taskId"))
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

type setRecordTaskNodeBody struct {
	BindingRevision planningmodel.RecordTaskNodeBindingRevision `json:"bindingRevision"`
	NodeID          json.RawMessage                             `json:"nodeId"`
}

func (h *Handler) setRecordTaskNode(ctx kratoshttp.Context, actor planningmodel.Actor) error {
	var body setRecordTaskNodeBody
	if !h.readJSONWithValidator(ctx, maxPlanningJSONBody, validateSetRecordTaskNodeJSON, &body) {
		return nil
	}
	var nodeID string
	if err := json.Unmarshal(body.NodeID, &nodeID); err != nil {
		h.writeJSONError(ctx, err)
		return nil
	}
	if h.nodeTasks == nil {
		return h.handleError(ctx, actor.RequestID, errors.New("node tasks service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.nodeTasks.SetRecordTaskNode(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("taskId"), planningbiz.SetRecordTaskNodeInput{
		BindingRevision: body.BindingRevision,
		NodeID:          nodeID,
	})
	if err != nil {
		return h.handleError(ctx, actor.RequestID, err)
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
