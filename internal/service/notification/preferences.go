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
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "notification preferences reads do not accept query parameters")
	}
	prefs, err := h.service.MemberNotificationPreferences(ctx, subject)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	if prefs.MutedProjectIDs == nil {
		prefs.MutedProjectIDs = []string{}
	}
	return ctx.JSON(http.StatusOK, prefs)
}

func (h *Handler) updateMemberNotificationPreferences(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "updating notification preferences takes no query parameters")
	}
	input, ok := readJSON[notificationbiz.UpdateMemberNotificationPreferencesInput](h, ctx, h.validateMemberNotificationPreferencesJSON)
	if !ok {
		return nil
	}
	if input.ExpectedRevision < 0 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a valid notification preferences revision")
	}
	prefs, err := h.service.UpdateMemberNotificationPreferences(ctx, subject, input)
	if err != nil {
		return h.hooks.HandleError(ctx, requestID, err)
	}
	if prefs.MutedProjectIDs == nil {
		prefs.MutedProjectIDs = []string{}
	}
	return ctx.JSON(http.StatusOK, prefs)
}

func (h *Handler) validateMemberNotificationPreferencesJSON(raw []byte) error {
	if err := h.hooks.ValidateObjectProperties(raw, "expectedRevision", "categories", "mutedProjectIds"); err != nil {
		return err
	}
	var body struct {
		ExpectedRevision *int64          `json:"expectedRevision"`
		Categories       json.RawMessage `json:"categories"`
		MutedProjectIDs  json.RawMessage `json:"mutedProjectIds"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	if body.ExpectedRevision == nil || len(body.Categories) == 0 || string(body.Categories) == "null" ||
		len(body.MutedProjectIDs) == 0 || string(body.MutedProjectIDs) == "null" {
		return errors.New("supply expectedRevision, categories, and mutedProjectIds")
	}
	if err := h.hooks.ValidateObjectProperties(body.Categories,
		"assigned", "node", "due", "mention", "followed",
		"automation", "reviewIssue", "metricDigest", "recordImport", "spaceAccess", "agent"); err != nil {
		return err
	}
	var categories map[string]*bool
	if err := json.Unmarshal(body.Categories, &categories); err != nil {
		return err
	}
	if len(categories) != 11 {
		return errors.New("supply all notification preference categories")
	}
	for _, enabled := range categories {
		if enabled == nil {
			return errors.New("notification preference categories must be booleans")
		}
	}
	return nil
}
