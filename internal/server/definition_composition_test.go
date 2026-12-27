package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

type projectSettingsHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	projectID string
	input     definitionbiz.UpdateProjectSettingsInput
}

func (s *projectSettingsHTTPStore) ProjectSettings(_ context.Context, _ definitionbiz.Actor, projectID string) (definitionbiz.ProjectSettings, error) {
	s.projectID = projectID
	return definitionbiz.ProjectSettings{ProjectID: projectID, Name: "旧名称"}, nil
}

func (s *projectSettingsHTTPStore) UpdateProjectSettings(_ context.Context, _ definitionbiz.Actor, projectID string,
	input definitionbiz.UpdateProjectSettingsInput,
) (definitionbiz.ProjectSettings, error) {
	s.projectID, s.input = projectID, input
	return definitionbiz.ProjectSettings{ProjectID: projectID, Name: input.Name}, nil
}

func TestProjectSettingsRouteContract(t *testing.T) {
	data := &projectSettingsHTTPStore{}
	server := testServer(t, data)
	request := func(method, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/open/v1/projects/project-a/settings", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	if res := request(http.MethodGet, oauthTestAccessToken, ""); res.Code != http.StatusForbidden || data.projectID != "" {
		t.Fatalf("application read %d: %s", res.Code, res.Body)
	}
	for _, body := range []string{
		`{"name":"新名称","accessRequestsEnabled":true}`,
		`{"expectedName":"旧名称"}`,
		`{"name":"新名称","expectedName":null,"accessRequestsEnabled":true}`,
		`{"name":"新名称","expectedName":"旧名称","accessRequestsEnabled":null}`,
		`{"name":"新名称","expectedName":"旧名称","accessRequestsEnabled":"true"}`,
		`{"name":"新名称","expectedName":"旧名称","accessRequestsEnabled":true,"spaceId":"other"}`,
		`{"name":"新名称","name":"x","expectedName":"旧名称","accessRequestsEnabled":true}`,
	} {
		if res := request(http.MethodPut, testToken, body); res.Code != http.StatusBadRequest || data.projectID != "" {
			t.Errorf("%s returned %d: %s", body, res.Code, res.Body)
		}
	}
	if res := request(http.MethodGet, testToken, ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"name":"旧名称"`) || data.projectID != "project-a" {
		t.Fatalf("read %d: %s", res.Code, res.Body)
	}
	res := request(http.MethodPut, testToken, `{"name":"新名称","expectedName":"旧名称","accessRequestsEnabled":true}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"name":"新名称"`) ||
		data.input.Name != "新名称" || data.input.ExpectedName != "旧名称" ||
		data.input.AccessRequestsEnabled == nil || !*data.input.AccessRequestsEnabled {
		t.Fatalf("update %d: %s, input %+v", res.Code, res.Body, data.input)
	}
	res = request(http.MethodPut, testToken, `{"name":"旧名称","expectedName":"旧名称","accessRequestsEnabled":false}`)
	if res.Code != http.StatusOK || data.input.AccessRequestsEnabled == nil || *data.input.AccessRequestsEnabled {
		t.Fatalf("explicit false lost: %d %s, input %+v", res.Code, res.Body, data.input)
	}
	res = request(http.MethodPut, testToken, `{"name":"新名称","expectedName":"旧名称"}`)
	if res.Code != http.StatusOK || data.input != (definitionbiz.UpdateProjectSettingsInput{Name: "新名称", ExpectedName: "旧名称"}) {
		t.Fatalf("rename supplied an access policy: %d %s, input %+v", res.Code, res.Body, data.input)
	}
}

type notificationPreferencesHTTPStore struct {
	applicationHTTPTestStore
	notificationbiz.Repo
	actor  authz.Subject
	inputs []notificationbiz.UpdateMemberNotificationPreferencesInput
	err    error
}

func (s *notificationPreferencesHTTPStore) MemberNotificationPreferences(_ context.Context, actor authz.Subject) (notificationbiz.MemberNotificationPreferences, error) {
	s.actor = actor
	return notificationbiz.MemberNotificationPreferences{
		MutedKinds:      []string{},
		MutedProjectIDs: []string{},
		Email:           notificationmodel.DefaultEmailNotificationPreferences(),
	}, s.err
}

func (s *notificationPreferencesHTTPStore) UpdateMemberNotificationPreferences(_ context.Context, actor authz.Subject,
	input notificationbiz.UpdateMemberNotificationPreferencesInput,
) (notificationbiz.MemberNotificationPreferences, error) {
	s.actor, s.inputs = actor, append(s.inputs, input)
	email := notificationmodel.DefaultEmailNotificationPreferences()
	if input.Email != nil {
		email.Mode = input.Email.Mode
		if input.Email.Kinds != nil {
			email.Kinds = input.Email.Kinds
		}
		if input.Email.TimeZone != nil {
			email.TimeZone = *input.Email.TimeZone
		}
		if input.Email.DailyHour != nil {
			email.DailyHour = *input.Email.DailyHour
		}
	}
	return notificationbiz.MemberNotificationPreferences{
		Revision:        input.ExpectedRevision + 1,
		MutedKinds:      input.MutedKinds,
		MutedProjectIDs: input.MutedProjectIDs,
		Email:           email,
	}, s.err
}

func TestNotificationPreferencesTransport(t *testing.T) {
	const path = "/open/v1/me/notification-preferences"
	const body = `{"expectedRevision":2,"mutedKinds":["work_item_due"],"mutedProjectIds":["delivery"]}`
	const withEmail = `{"expectedRevision":3,"mutedKinds":["work_item_due"],"mutedProjectIds":["delivery"],"email":{"mode":"daily","kinds":["work_item_assigned"],"timeZone":"America/New_York","dailyHour":8}}`
	data := &notificationPreferencesHTTPStore{}
	server := testServer(t, data)
	for _, request := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPut, body}} {
		sendPanoramaMetricRequest(t, server, request.method, path, request.body, "", http.StatusUnauthorized)
		sendPanoramaMetricRequest(t, server, request.method, path, request.body, oauthTestAccessToken, http.StatusForbidden)
	}
	for _, invalid := range []string{
		`null`, `[]`, `{}`, `{"mutedKinds":[],"mutedProjectIds":[]}`, `{"expectedRevision":null,"mutedKinds":[],"mutedProjectIds":[]}`,
		strings.Replace(body, `{`, `{"muted":true,`, 1), strings.Replace(body, `2`, `"2"`, 1),
		`{"expectedRevision":0,"mutedKinds":[],"mutedProjectIds":[],"email":null}`,
		`{"expectedRevision":0,"mutedKinds":[],"mutedProjectIds":[],"email":{"mode":"instant","address":"a@b.test"}}`,
		`{"expectedRevision":0,"mutedKinds":[],"mutedProjectIds":[],"email":{"mode":"instant","unknown":true}}`,
	} {
		sendPanoramaMetricRequest(t, server, http.MethodPut, path, invalid, testToken, http.StatusBadRequest)
	}
	if data.actor != (authz.Subject{}) || len(data.inputs) != 0 {
		t.Fatalf("a rejected request reached the store: %+v", data.inputs)
	}
	read := sendPanoramaMetricRequest(t, server, http.MethodGet, path, "", testToken, http.StatusOK)
	wantDefault := `{"revision":0,"mutedKinds":[],"mutedProjectIds":[],"email":{"mode":"off","kinds":[],"timeZone":"Asia/Shanghai","dailyHour":9}}`
	if got := strings.TrimSpace(read.Body.String()); got != wantDefault || data.actor.MemberID() != "member" {
		t.Fatalf("preferences = %s for %s", got, data.actor.MemberID())
	}
	saved := sendPanoramaMetricRequest(t, server, http.MethodPut, path, body, testToken, http.StatusOK)
	tz, hour := "America/New_York", 8
	savedEmail := sendPanoramaMetricRequest(t, server, http.MethodPut, path, withEmail, testToken, http.StatusOK)
	want := []notificationbiz.UpdateMemberNotificationPreferencesInput{
		{ExpectedRevision: 2, MutedKinds: []string{"work_item_due"}, MutedProjectIDs: []string{"delivery"}},
		{
			ExpectedRevision: 3,
			MutedKinds:       []string{"work_item_due"},
			MutedProjectIDs:  []string{"delivery"},
			Email: &notificationbiz.EmailNotificationPreferencesInput{
				Mode:      "daily",
				Kinds:     []string{"work_item_assigned"},
				TimeZone:  &tz,
				DailyHour: &hour,
			},
		},
	}
	if !reflect.DeepEqual(data.inputs, want) || !strings.Contains(saved.Body.String(), `"revision":3`) ||
		!strings.Contains(savedEmail.Body.String(), `"mode":"daily"`) {
		t.Fatalf("saved %+v, answered %s / %s", data.inputs, saved.Body, savedEmail.Body)
	}
	data.err = errs.Conflict("stale_notification_preferences", "通知偏好已更新，请刷新后重试")
	sendPanoramaMetricRequest(t, server, http.MethodPut, path, body, testToken, http.StatusConflict)
}
