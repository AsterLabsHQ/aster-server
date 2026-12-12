package api_test

import (
	"bytes"
	"net/http"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/files"
	"ones.local/backend/internal/platform/media"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/attachmentfixture"
	"ones.local/backend/internal/testworld/mediafixture"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestRecordVersionReadAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := &mediafixture.Bucket{Store: attachmentfixture.Open(t, nil), Data: map[string][]byte{}}
	repo := projectfixture.New(db, domainworkitem.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := workItemActorForAPITest(t, admin)
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "镜头预览"})
	must(t, err)
	def := configmodel.ProjectDefinition{
		Roles: []configmodel.ProjectRoleDefinition{{ID: "artist", Key: "artist", Name: "美术"}},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "art", Key: "art", Name: "插画", VersionedMedia: true},
			{ID: "internal", Key: "internal", Name: "内部插画", VersionedMedia: true, RoleIDs: []string{"artist"},
				MediaFieldPolicy: &configmodel.MediaFieldPolicy{ReadRoleIDs: []string{"artist"}, WriteRoleIDs: []string{"artist"}}},
		},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, def)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, "zhou", "viewer")
	must(t, err)
	viewer := workItemActorForAPITest(t, testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"})
	credentials := installAutomationApp(t, repo, admin, project, "预览应用", "viewer", []string{
		"work_items:read", "work_items:write", "work_items:download_originals",
	})
	token := func(scopes ...string) domainworkitem.Actor {
		t.Helper()
		return workItemActorForAPITest(t, issueReviewSubscriber(t, repo.OpenPlatform, credentials, scopes))
	}
	read := token("work_items:read")
	download := token("work_items:read", "work_items:download_originals")
	original := []byte("image source")
	create := func(kind string) string {
		t.Helper()
		input := workitemkit.CreateWorkItemInput{TypeID: kind, Title: "插画"}
		if kind == "internal" {
			input.RoleAssignments = map[string][]string{"artist": {admin.MemberID}}
		}
		item, err := repo.WorkItems.CreateRecord(ctx, owner, project.ID, input, "")
		must(t, err)
		return item.ID
	}
	appendFile := func(recordID, key string, ready bool) domainworkitem.RecordVersion {
		t.Helper()
		file := uploadAPITestAttachment(t, db, store, repo, admin, project.ID, key+".png", original)
		version, err := repo.WorkItems.AppendRecordVersion(ctx, owner, project.ID, recordID, workitemkit.VersionInput{UploadID: file.ID, Description: key}, key)
		must(t, err)
		if version.Kind != "record_version" || version.RecordID != recordID || version.RunID == "" ||
			version.State != "queued" || version.SHA256 != file.SHA256 || version.FileName != file.FileName {
			t.Fatalf("unexpected version: %+v", version)
		}
		if ready {
			// Stand in for the isolated coordinator's committed result. The
			// integration test exercises the real media.Reader signing path.
			const attempt = "abcabcabcabcabcabcabcabcabcabcab"
			_, err = db.ExecContext(ctx, `UPDATE media_runs SET state='ready',finished_at=now(),attempt_id=$4,output_bytes=1,
                manifest='{"kind":"image","metadata":{"width":1,"height":1},"files":[{"name":"thumb.png","sizeBytes":1}]}'
                WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, version.RunID, attempt)
			must(t, err)
			store.Data[files.DerivedPrefix(admin.TenantID, project.ID, file.ID)+media.Recipe+"/1/"+attempt+"/thumb.png"] = []byte{1}
		}
		return version
	}
	public, private := create("art"), create("internal")
	v1 := appendFile(public, "first", true)
	v2 := appendFile(public, "second", false)
	hidden := appendFile(private, "hidden", true)
	for _, actor := range []domainworkitem.Actor{read, viewer} {
		result, err := repo.WorkItems.RecordVersionMedia(ctx, actor, project.ID, public, v1.VersionID, "")
		must(t, err)
		if result.State != "ready" || result.RunID != v1.RunID || result.Kind != "image" || result.Metadata == nil {
			t.Fatalf("unexpected media state: %+v", result)
		}
		link, err := repo.WorkItems.PreviewRecordVersion(ctx, actor, project.ID, public, v1.VersionID, v1.RunID, "thumb.png")
		must(t, err)
		if link.URL == "" {
			t.Fatal("authorized preview missing")
		}
		page, err := repo.WorkItems.RecordVersions(ctx, actor, project.ID, public, workitemkit.RecordPageQuery{Limit: 1})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0] != v2 || page.NextCursor == "" {
			t.Fatalf("unexpected latest page: %+v", page)
		}
		page, err = repo.WorkItems.RecordVersions(ctx, actor, project.ID, public, workitemkit.RecordPageQuery{Cursor: page.NextCursor, Limit: 1})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].VersionID != v1.VersionID || page.NextCursor != "" {
			t.Fatalf("unexpected previous page: %+v", page)
		}
		_, err = repo.WorkItems.PreviewRecordVersion(ctx, actor, project.ID, public, v1.VersionID, v1.RunID, "frames.bin")
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
		_, err = repo.WorkItems.RecordVersionMedia(ctx, actor, project.ID, public, v2.VersionID, v1.RunID)
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
		_, err = repo.WorkItems.RecordVersionFrames(ctx, actor, project.ID, public, v2.VersionID, v1.RunID, 1, 1)
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
		_, err = repo.WorkItems.RecordVersion(ctx, actor, project.ID, public, hidden.VersionID)
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
		_, err = repo.WorkItems.RecordVersions(ctx, actor, project.ID, private, workitemkit.RecordPageQuery{})
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
		_, err = repo.WorkItems.RecordVersion(ctx, actor, project.ID, private, hidden.VersionID)
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
		_, err = repo.WorkItems.PreviewRecordVersion(ctx, actor, project.ID, private, hidden.VersionID, hidden.RunID, "thumb.png")
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
	}
	for _, actor := range []domainworkitem.Actor{read, token("work_items:read", "work_items:write"), token("work_items:download_originals")} {
		signed, err := repo.WorkItems.DownloadRecordVersion(ctx, actor, project.ID, public, v1.VersionID)
		requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
		if signed.URL != "" {
			t.Fatal("unauthorized caller received an original URL")
		}
	}
	for _, actor := range []domainworkitem.Actor{download, viewer} {
		signed, err := repo.WorkItems.DownloadRecordVersion(ctx, actor, project.ID, public, v1.VersionID)
		must(t, err)
		if !bytes.Equal(attachmentfixture.Download(t, signed), original) {
			t.Fatal("downloaded original differs")
		}
		_, err = repo.WorkItems.DownloadRecordVersion(ctx, actor, project.ID, private, hidden.VersionID)
		requireDomainError(t, err, http.StatusNotFound, "record_version_not_found")
	}

	_, err = repo.WorkItems.RetryRecordVersion(ctx, owner, project.ID, public, v1.VersionID, v1.RunID)
	requireDomainError(t, err, http.StatusConflict, "run_not_failed")
	_, err = db.ExecContext(ctx, `UPDATE media_runs SET state='failed',failure_code='invalid_media',finished_at=now()
        WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, v2.RunID)
	must(t, err)
	current, err := repo.WorkItems.RecordVersionMedia(ctx, read, project.ID, public, v2.VersionID, "")
	must(t, err)
	if current.State != "failed" || current.RunID != v2.RunID || len(current.Outputs) > 0 {
		t.Fatalf("returned older preview for failed version: %+v", current)
	}
	if _, err = repo.WorkItems.RetryRecordVersion(ctx, viewer, project.ID, public, v2.VersionID, v2.RunID); err == nil {
		t.Fatal("viewer retried processing")
	}
	run, err := repo.WorkItems.RetryRecordVersion(ctx, owner, project.ID, public, v2.VersionID, v2.RunID)
	must(t, err)
	replay, err := repo.WorkItems.RetryRecordVersion(ctx, owner, project.ID, public, v2.VersionID, v2.RunID)
	must(t, err)
	if run == v2.RunID || replay != run || run == "" {
		t.Fatalf("retry replay created another generation: %s %s", run, replay)
	}

	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credentials.Installation.ID, project.ID))
	_, err = repo.WorkItems.PreviewRecordVersion(ctx, read, project.ID, public, v1.VersionID, v1.RunID, "thumb.png")
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.WorkItems.DownloadRecordVersion(ctx, download, project.ID, public, v1.VersionID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}
