package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type spaceSettingsHTTPStore struct {
	applicationHTTPTestStore
	definitionTestService
	actor   definitionbiz.Actor
	spaceID string
	input   definitionbiz.UpdateSpaceSettingsInput
}

func (s *spaceSettingsHTTPStore) SpaceSettings(_ context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceSettings, error) {
	s.actor, s.spaceID = actor, spaceID
	return definitionbiz.SpaceSettings{SpaceID: spaceID, Name: "研发空间", BaseTimeZone: "UTC", Revision: 1}, nil
}

func (s *spaceSettingsHTTPStore) UpdateSpaceSettings(_ context.Context, actor definitionbiz.Actor, spaceID string, input definitionbiz.UpdateSpaceSettingsInput) (definitionbiz.SpaceSettings, error) {
	s.actor, s.spaceID, s.input = actor, spaceID, input
	if input.ExpectedRevision != 1 {
		return definitionbiz.SpaceSettings{}, &errs.Error{Status: http.StatusConflict, Code: "stale_space_settings_revision"}
	}
	return definitionbiz.SpaceSettings{
		SpaceID: spaceID, Name: input.Name, IconKey: input.IconKey, BaseTimeZone: input.BaseTimeZone,
		ShowLateNodes: input.ShowLateNodes, Revision: 2,
	}, nil
}

func TestSpaceSettingsRouteContract(t *testing.T) {
	const path = "/open/v1/spaces/space-a/settings"
	const fields = `"name":"制作空间","iconKey":"film","baseTimeZone":"Asia/Shanghai","showLateNodes":true`
	const valid = `{` + fields + `,"expectedRevision":1}`
	data := &spaceSettingsHTTPStore{}
	server := testServer(t, data)
	request := func(method, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", "outside")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	if res := request(http.MethodGet, "", ""); res.Code != http.StatusUnauthorized || data.spaceID != "" {
		t.Fatalf("unauthenticated read returned %d: %s", res.Code, res.Body)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		res := request(method, oauthTestAccessToken, "")
		if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), "application_operation_forbidden") || data.spaceID != "" {
			t.Fatalf("application %s reached storage or returned wrong error: %d %s", method, res.Code, res.Body)
		}
	}
	for _, body := range []string{
		`{` + fields + `}`,
		strings.Replace(valid, `,"iconKey":"film"`, "", 1),
		strings.Replace(valid, `,"showLateNodes":true`, "", 1),
		strings.Replace(valid, `"showLateNodes":true`, `"showLateNodes":null`, 1),
		strings.Replace(valid, `"showLateNodes":true`, `"showLateNodes":"true"`, 1),
		strings.Replace(valid, `"iconKey":"film"`, `"iconKey":"film","iconKey":""`, 1),
		strings.Replace(valid, `"iconKey"`, `"IconKey"`, 1),
		strings.Replace(valid, `"expectedRevision":1`, `"expectedRevision":1,"spaceId":"other"`, 1),
	} {
		res := request(http.MethodPut, testToken, body)
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_json") || data.spaceID != "" {
			t.Errorf("invalid input %s reached storage or returned wrong error: %d %s", body, res.Code, res.Body)
		}
	}
	res := request(http.MethodPut, testToken, `{`+fields+`,"expectedRevision":0}`)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "invalid_revision") || data.spaceID != "" {
		t.Fatalf("nonpositive revision reached storage or returned wrong error: %d %s", res.Code, res.Body)
	}

	assertSettings := func(res *httptest.ResponseRecorder, want definitionbiz.SpaceSettings) {
		t.Helper()
		var got definitionbiz.SpaceSettings
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &got) != nil || got != want {
			t.Fatalf("wanted %+v, response %d: %s", want, res.Code, res.Body)
		}
		if data.actor.TenantID() != "tenant" || data.actor.MemberID() != "member" || data.spaceID != "space-a" ||
			data.actor.RequestID == "" || data.actor.RequestID != res.Header().Get("X-Request-ID") {
			t.Fatalf("unexpected caller or resource: %+v / %q", data.actor, data.spaceID)
		}
	}
	assertSettings(request(http.MethodGet, testToken, ""), definitionbiz.SpaceSettings{
		SpaceID: "space-a", Name: "研发空间", BaseTimeZone: "UTC", Revision: 1,
	})
	assertSettings(request(http.MethodPut, testToken, valid), definitionbiz.SpaceSettings{
		SpaceID: "space-a", Name: "制作空间", IconKey: "film", BaseTimeZone: "Asia/Shanghai", ShowLateNodes: true, Revision: 2,
	})
	if data.input.ExpectedRevision != 1 {
		t.Fatalf("expected revision did not reach the store: %+v", data.input)
	}
	reset := strings.ReplaceAll(strings.Replace(valid, `"film"`, `""`, 1), `"showLateNodes":true`, `"showLateNodes":false`)
	assertSettings(request(http.MethodPut, testToken, reset), definitionbiz.SpaceSettings{
		SpaceID: "space-a", Name: "制作空间", BaseTimeZone: "Asia/Shanghai", Revision: 2,
	})
	res = request(http.MethodPut, testToken, `{`+fields+`,"expectedRevision":2}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "stale_space_settings_revision") || data.input.ExpectedRevision != 2 {
		t.Fatalf("stale update did not preserve the store outcome: %d %s", res.Code, res.Body)
	}
}
