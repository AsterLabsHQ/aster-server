package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
)

func (h *Handler) ProjectAccessAvailability(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "项目访问申请入口不接受查询参数")
	}
	availability, err := h.service.ProjectAccessAvailability(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, availability)
}

func (h *Handler) ProjectAccessRequests(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	values, paging, ok := h.readAccessRequestPage(ctx)
	if !ok {
		return nil
	}
	query := definitionquery.ProjectAccessRequestQuery{
		View: values.Get("view"), Status: values.Get("status"), Limit: paging.Limit, Cursor: paging.Cursor,
	}
	if !values.Has("view") {
		query.View = "mine"
	}
	if query.View != "mine" && query.View != "review" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_access_request_filter", "请选择我的申请或审批视图")
	}
	if values.Has("status") {
		switch query.Status {
		case "pending", "approved", "rejected", "withdrawn", "closed":
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_access_request_filter", "请选择有效的项目访问申请状态")
		}
	} else if query.View == "review" {
		query.Status = "pending"
	}
	page, err := h.service.ProjectAccessRequests(ctx, actor, ctx.Vars().Get("projectId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.ProjectAccessRequest{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) ProjectAccessRequestDetail(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "项目访问申请详情不接受查询参数")
	}
	vars := ctx.Vars()
	request, err := h.service.ProjectAccessRequestDetail(ctx, actor, vars.Get("projectId"), vars.Get("requestId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, request)
}

func (h *Handler) SubmitProjectAccessRequest(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "提交项目访问申请不接受查询参数")
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if key == "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "请在 Idempotency-Key 请求头中提供幂等键")
	}
	input, ok := readJSONWithValidator[definitionbiz.SubmitProjectAccessRequestInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateAccessProperties(raw, []string{"requestedRole"}, "reason")
	})
	if !ok {
		return nil
	}
	input, err := input.Normalize(key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	result, err := h.service.SubmitProjectAccessRequest(ctx, actor, ctx.Vars().Get("projectId"), key, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) DecideProjectAccessRequest(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "审批项目访问申请不接受查询参数")
	}
	input, ok := readJSONWithValidator[struct {
		ExpectedRevision int64   `json:"expectedRevision"`
		Decision         string  `json:"decision"`
		GrantedRole      *string `json:"grantedRole"`
	}](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateAccessProperties(raw, []string{"expectedRevision", "decision"}, "grantedRole")
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "请提供当前项目访问申请的修订号")
	}
	if input.Decision != "approve" && input.Decision != "reject" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_access_request_decision", "请选择批准或拒绝")
	}
	decision := definitionbiz.DecideProjectAccessRequestInput{ExpectedRevision: input.ExpectedRevision, Decision: input.Decision}
	if input.GrantedRole != nil {
		if input.Decision != "approve" || (*input.GrantedRole != "viewer" && *input.GrantedRole != "editor") {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_project_access_request_decision", "仅批准时可授予观察者或编辑者角色")
		}
		decision.GrantedRole = *input.GrantedRole
	}
	vars := ctx.Vars()
	result, err := h.service.DecideProjectAccessRequest(ctx, actor, vars.Get("projectId"), vars.Get("requestId"), decision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) WithdrawProjectAccessRequest(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "撤回项目访问申请不接受查询参数")
	}
	input, ok := readJSONWithValidator[definitionbiz.WithdrawProjectAccessRequestInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateAccessProperties(raw, []string{"expectedRevision"})
	})
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "请提供当前项目访问申请的修订号")
	}
	vars := ctx.Vars()
	result, err := h.service.WithdrawProjectAccessRequest(ctx, actor, vars.Get("projectId"), vars.Get("requestId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
