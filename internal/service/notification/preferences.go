package notification

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
)

func (h *Handler) memberNotificationPreferences(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	preferences, err := h.service.MemberNotificationPreferences(ctx, subject)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, preferences)
}

func (h *Handler) updateMemberNotificationPreferences(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	input, ok := readJSON[notificationbiz.UpdateMemberNotificationPreferencesInput](h, ctx, func(raw []byte) error {
		var required struct {
			ExpectedRevision *int64 `json:"expectedRevision"`
		}
		if json.Unmarshal(raw, &required) != nil || required.ExpectedRevision == nil {
			return errors.New("missing expected revision")
		}
		return h.hooks.ValidateObjectProperties(raw, "expectedRevision", "mutedKinds", "mutedProjectIds")
	})
	if !ok {
		return nil
	}
	preferences, err := h.service.UpdateMemberNotificationPreferences(ctx, subject, input)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, preferences)
}
