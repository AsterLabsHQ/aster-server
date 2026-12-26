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
		var fields struct {
			ExpectedRevision *int64          `json:"expectedRevision"`
			Email            json.RawMessage `json:"email"`
		}
		if json.Unmarshal(raw, &fields) != nil || fields.ExpectedRevision == nil {
			return errors.New("missing expected revision")
		}
		if err := h.hooks.ValidateObjectProperties(raw, "expectedRevision", "mutedKinds", "mutedProjectIds", "email"); err != nil {
			return err
		}
		if len(fields.Email) > 0 {
			return h.hooks.ValidateObjectProperties(fields.Email, "mode", "kinds", "timeZone", "dailyHour")
		}
		return nil
	})
	if !ok {
		return nil
	}
	if err := input.ValidateLists(); err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	preferences, err := h.service.UpdateMemberNotificationPreferences(ctx, subject, input)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, preferences)
}
