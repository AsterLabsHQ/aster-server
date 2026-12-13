package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpaceRecycleLifecycleHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	subject := identityTestSubject(t, owner)
	actor := configmodel.Actor{Subject: subject}
	workItemActor := workitemmodel.Actor{Subject: subject}
	space, err := repo.Definition.CreateSpace(ctx, actor, "精确确认的测试空间")
	must(t, err)
	child, err := repo.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{Name: "Preserved child", SpaceID: space.ID})
	must(t, err)
	parked, err := repo.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{Name: "Separately recycled child", SpaceID: space.ID})
	must(t, err)
	_, err = repo.Definition.DeleteProject(ctx, actor, parked.ID, parked.LifecycleRevision)
	must(t, err)

	server := memberTestHandler(t, repo, owner, api.Config{})
	send := func(method, path string, input, output any, wantStatus int) {
		t.Helper()
		var raw []byte
		if input != nil {
			var err error
			raw, err = json.Marshal(input)
			must(t, err)
		}
		request := httptest.NewRequest(method, "/open/v1"+path, bytes.NewReader(raw))
		if input != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != wantStatus {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, wantStatus, response.Body)
		}
		if output != nil {
			must(t, json.Unmarshal(response.Body.Bytes(), output))
		}
	}
	resource := "/spaces/" + space.ID
	var initial definitionfixture.SpaceRecycleBinEntry
	send(http.MethodGet, resource+"/lifecycle", nil, &initial, http.StatusOK)
	if initial.ID != space.ID || initial.Revision != space.LifecycleRevision || initial.Revision != 1 || initial.DeletedAt != nil {
		t.Fatalf("unexpected lifecycle metadata: %+v", initial)
	}
	bad := definitionfixture.DeleteSpaceInput{Revision: initial.Revision, ConfirmName: "another space"}
	send(http.MethodPost, resource+":recycle", bad, nil, http.StatusConflict)
	send(http.MethodPost, resource+":recycle", map[string]any{"revision": 1, "confirmName": nil}, nil, http.StatusBadRequest)
	send(http.MethodPost, resource+":recycle", map[string]any{"revision": 1}, nil, http.StatusBadRequest)
	for _, name := range []string{"", strings.Repeat("测", 121)} {
		send(http.MethodPost, resource+":recycle", definitionfixture.DeleteSpaceInput{Revision: initial.Revision, ConfirmName: name}, nil, http.StatusBadRequest)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor, child.ID)
	must(t, err)

	var deleted definitionfixture.SpaceRecycleBinEntry
	send(http.MethodPost, resource+":recycle", definitionfixture.DeleteSpaceInput{Revision: initial.Revision, ConfirmName: initial.Name}, &deleted, http.StatusOK)
	if deleted.ID != initial.ID || deleted.Revision != initial.Revision+1 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != owner.MemberID {
		t.Fatalf("invalid space tombstone: %+v", deleted)
	}
	send(http.MethodGet, resource+"/settings", nil, nil, http.StatusNotFound)
	_, err = repo.WorkItems.Workspace(ctx, workItemActor, child.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	var bin definitionfixture.SpaceRecycleBinPage
	send(http.MethodGet, "/spaces/recycle-bin?limit=1", nil, &bin, http.StatusOK)
	if len(bin.Items) != 1 || bin.Items[0].ID != space.ID || bin.Items[0].Revision != deleted.Revision {
		t.Fatalf("recycled space not found in management listing: %+v", bin)
	}
	restorePath := "/spaces/recycle-bin/" + space.ID + ":restore"
	send(http.MethodPost, restorePath, map[string]int64{"revision": initial.Revision}, nil, http.StatusConflict)
	var restored definitionfixture.SpaceRecycleBinEntry
	send(http.MethodPost, restorePath, map[string]int64{"revision": deleted.Revision}, &restored, http.StatusOK)
	if restored.ID != space.ID || restored.Revision != deleted.Revision+1 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("restore did not clear recycle metadata: %+v", restored)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActor, child.ID)
	must(t, err)
	_, err = repo.WorkItems.Workspace(ctx, workItemActor, parked.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	audit, err := repo.Definition.SpaceAudit(ctx, actor, space.ID, definitionfixture.SpaceAuditQuery{})
	must(t, err)
	for _, eventType := range []string{"space.deleted", "space.restored"} {
		if !slices.ContainsFunc(audit.Items, func(item definitionfixture.SpaceAuditEntry) bool {
			return item.Type == eventType && item.Actor.MemberID == owner.MemberID && item.Resource != nil &&
				item.Resource.Type == "space_lifecycle" && item.Resource.ID == space.ID
		}) {
			t.Fatalf("missing audited event %s after space restore: %+v", eventType, audit.Items)
		}
	}
}
