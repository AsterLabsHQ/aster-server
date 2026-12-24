package server

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
)

type notificationPreferencesHTTPStore struct {
	applicationHTTPTestStore
	notificationbiz.Repo
	actor  authz.Subject
	inputs []notificationbiz.UpdateMemberNotificationPreferencesInput
	err    error
}

func (s *notificationPreferencesHTTPStore) MemberNotificationPreferences(_ context.Context, actor authz.Subject) (notificationbiz.MemberNotificationPreferences, error) {
	s.actor = actor
	return notificationbiz.MemberNotificationPreferences{MutedKinds: []string{}, MutedProjectIDs: []string{}}, s.err
}

func (s *notificationPreferencesHTTPStore) UpdateMemberNotificationPreferences(_ context.Context, actor authz.Subject,
	input notificationbiz.UpdateMemberNotificationPreferencesInput,
) (notificationbiz.MemberNotificationPreferences, error) {
	s.actor, s.inputs = actor, append(s.inputs, input)
	return notificationbiz.MemberNotificationPreferences{Revision: input.ExpectedRevision + 1, MutedKinds: input.MutedKinds, MutedProjectIDs: input.MutedProjectIDs}, s.err
}

func TestNotificationPreferencesTransport(t *testing.T) {
	const path = "/open/v1/me/notification-preferences"
	const body = `{"expectedRevision":2,"mutedKinds":["work_item_due"],"mutedProjectIds":["delivery"]}`
	data := &notificationPreferencesHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPut, body}} {
		sendPanoramaMetricRequest(t, server, request.method, path, request.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, request.method, path, request.body, oauthTestAccessToken, http.StatusForbidden)
	}
	for _, invalid := range []string{
		`null`, `[]`, `{}`, `{"mutedKinds":[],"mutedProjectIds":[]}`, `{"expectedRevision":null,"mutedKinds":[],"mutedProjectIds":[]}`,
		strings.Replace(body, `{`, `{"muted":true,`, 1), strings.Replace(body, `2`, `"2"`, 1),
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPut, path, invalid, testToken, http.StatusBadRequest)
	}
	if data.actor != (authz.Subject{}) || len(data.inputs) != 0 {
		t.Fatalf("a rejected request reached the store: %+v", data.inputs)
	}
	read := sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
	if got := strings.TrimSpace(read.Body.String()); got != `{"revision":0,"mutedKinds":[],"mutedProjectIds":[]}` || data.actor.MemberID() != "member" {
		t.Fatalf("preferences = %s for %s", got, data.actor.MemberID())
	}
	saved := sendPanoramaMetricRequest(t, server, http.MethodPut, path, body, testToken, http.StatusOK)
	want := []notificationbiz.UpdateMemberNotificationPreferencesInput{{ExpectedRevision: 2, MutedKinds: []string{"work_item_due"}, MutedProjectIDs: []string{"delivery"}}}
	if !reflect.DeepEqual(data.inputs, want) || !strings.Contains(saved.Body.String(), `"revision":3`) {
		t.Fatalf("saved %+v, answered %s", data.inputs, saved.Body)
	}
	data.err = errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
	sendPanoramaMetricRequest(t, server, http.MethodPut, path, body, testToken, http.StatusConflict)
}
