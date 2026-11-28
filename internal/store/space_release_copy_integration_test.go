package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
)

func exerciseCopySpaceFromRelease(t *testing.T, db *sql.DB, repo *store.Store, owner, copier, member, outsider, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	copier.RequestID = "copy-space-published-config"
	source, err := repo.CreateSpace(ctx, owner, "共享研发配置")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, copier.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, member.MemberID, "member")
	must(t, err)
	must(t, repo.GrantTenantAdmin(ctx, outsider.TenantID, outsider.MemberID))
	base := sampleSpaceConfiguration()
	base.Revision = 1
	base.Types[0].FieldBindings[1] = store.SpaceFieldBinding{
		FieldID: "evidence", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}, DefaultValue: json.RawMessage(`"受限缺陷验证默认值"`),
	}
	saved, err := repo.SaveSpaceDraft(ctx, owner, source.ID, base)
	must(t, err)
	firstRelease, err := repo.PublishSpaceDraft(ctx, owner, source.ID, saved.Revision)
	must(t, err)
	sourceProject, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "仅源空间项目", SpaceID: source.ID, SpaceReleaseRevision: firstRelease.Revision})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, sourceProject.ID, member.MemberID, "editor")
	must(t, err)
	sourceRecord, err := repo.CreateRecord(ctx, owner, sourceProject.ID, store.CreateRecordInput{TypeID: "bug", Title: "仅源空间实际工作项"}, "")
	must(t, err)
	saved.Types[0].Name = "草稿中重新命名的缺陷"
	saved, err = repo.SaveSpaceDraft(ctx, owner, source.ID, saved)
	must(t, err)
	secondRelease, err := repo.PublishSpaceDraft(ctx, owner, source.ID, saved.Revision)
	must(t, err)
	saved.Types[0].Name = "仅源空间未发布的缺陷名称"
	saved, err = repo.SaveSpaceDraft(ctx, owner, source.ID, saved)
	must(t, err)

	request := store.CopySpaceFromReleaseInput{Name: "  研发空间分支  ", SourceSpaceID: source.ID, SourceReleaseRevision: firstRelease.Revision}
	const key = "stable-space-release-copy"
	_, err = repo.CopySpaceFromRelease(ctx, member, request, key)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CopySpaceFromRelease(ctx, outsider, request, key)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.CopySpaceFromRelease(ctx, foreign, request, key)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	unpublished := request
	unpublished.SourceReleaseRevision = secondRelease.Revision + 1
	_, err = repo.CopySpaceFromRelease(ctx, copier, unpublished, "")
	requireDomainError(t, err, http.StatusNotFound, "space_release_not_found")

	trimmedRequest := request
	trimmedRequest.Name = "研发空间分支"
	type copyResult struct {
		space store.Space
		err   error
	}
	start := make(chan struct{})
	results := make(chan copyResult, 4)
	for _, input := range []store.CopySpaceFromReleaseInput{request, trimmedRequest, request, trimmedRequest} {
		go func() {
			<-start
			space, err := repo.CopySpaceFromRelease(ctx, copier, input, key)
			results <- copyResult{space, err}
		}()
	}
	close(start)
	first := <-results
	must(t, first.err)
	target := first.space
	for range 3 {
		retry := <-results
		must(t, retry.err)
		if retry.space != target {
			t.Fatalf("concurrent copies created different spaces: %+v vs %+v", target, retry.space)
		}
	}
	if target.ID == "" || target.ID == source.ID || target.Name != trimmedRequest.Name || target.Role != "admin" {
		t.Fatalf("copied space did not get its own identity and creator membership: %+v", target)
	}
	replay, err := repo.CopySpaceFromRelease(ctx, copier, request, key)
	must(t, err)
	if replay != target {
		t.Fatalf("copy replay changed the destination: %+v vs %+v", replay, target)
	}
	conflicting := request
	conflicting.SourceReleaseRevision = secondRelease.Revision
	_, err = repo.CopySpaceFromRelease(ctx, copier, conflicting, key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	conflicting = request
	conflicting.Name = "幂等参数发生变化"
	_, err = repo.CopySpaceFromRelease(ctx, copier, conflicting, key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

	targetDraft, err := repo.SpaceDraft(ctx, copier, target.ID)
	must(t, err)
	expected := firstRelease.Configuration
	expected.Revision = 2
	if !reflect.DeepEqual(targetDraft, expected) {
		t.Fatalf("copy should reproduce the selected release including bindings, defaults, roles, forms, flows and relations: got %+v want %+v", targetDraft, expected)
	}
	targetMembers, err := repo.SpaceMembers(ctx, copier, target.ID)
	must(t, err)
	targetReleases, err := repo.SpaceReleases(ctx, copier, target.ID)
	must(t, err)
	var targetProjects int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND space_id = $2`, copier.TenantID, target.ID).Scan(&targetProjects))
	if len(targetMembers) != 1 || targetMembers[0].ID != copier.MemberID || targetMembers[0].Role != "admin" || len(targetReleases) != 0 || targetProjects != 0 {
		t.Fatalf("copy included source members, projects or existing releases: members=%+v releases=%+v projects=%d", targetMembers, targetReleases, targetProjects)
	}
	_, err = repo.SpaceDraft(ctx, owner, target.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.CreateProject(ctx, copier, store.CreateProjectInput{Name: "发布前不能引用版本", SpaceID: target.ID, SpaceReleaseRevision: firstRelease.Revision})
	requireDomainError(t, err, http.StatusNotFound, "space_release_not_found")

	assertSpaceCopyProvenance(t, db, copier, request, target, key)
	assertSpaceCopyRollback(t, db, repo, copier, request)

	targetDraft.Types[0].Name = "分支空间缺陷"
	targetDraft.Types[0].FieldBindings[1].DefaultValue = json.RawMessage(`"分支空间验证默认值"`)
	targetDraft, err = repo.SaveSpaceDraft(ctx, copier, target.ID, targetDraft)
	must(t, err)
	targetRelease, err := repo.PublishSpaceDraft(ctx, copier, target.ID, targetDraft.Revision)
	must(t, err)
	if targetRelease.Revision != 1 || targetRelease.DraftRevision != 3 {
		t.Fatalf("branch must publish its own first release: %+v", targetRelease)
	}
	branch, err := repo.CreateProject(ctx, copier, store.CreateProjectInput{Name: "仅分支空间项目", SpaceID: target.ID, SpaceReleaseRevision: targetRelease.Revision})
	must(t, err)
	workspace, err := repo.Workspace(ctx, copier, branch.ID)
	must(t, err)
	if workspace.Project.SpaceID != target.ID || len(workspace.Records) != 0 || len(workspace.Members) != 1 || workspace.Members[0].ID != copier.MemberID {
		t.Fatalf("project from copied release included source records or members: %+v", workspace)
	}
	bug, err := repo.CreateRecord(ctx, copier, branch.ID, store.CreateRecordInput{TypeID: "bug", Title: "分支中的缺陷", WorkflowID: "hotfix",
		RoleAssignments: map[string][]string{"qa": {copier.MemberID}},
	}, "")
	must(t, err)
	if bug.WorkflowID != "hotfix" || bug.Status != "open" || string(bug.Values["evidence"]) != `"分支空间验证默认值"` || len(bug.FlowTransitions) != 1 ||
		bug.FlowTransitions[0].Form == nil || bug.FlowTransitions[0].Form.ID != "verify" {
		t.Fatalf("branch's copied workflow, role, form or typed default is not runnable: %+v", bug)
	}
	requirement, err := repo.CreateRecord(ctx, copier, branch.ID, store.CreateRecordInput{TypeID: "requirement", Title: "分支中的紧急需求",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	link := store.Link{RelationID: "issue_requirement", SourceID: bug.ID, TargetID: requirement.ID}
	linked, err := repo.CreateLink(ctx, copier, branch.ID, link)
	must(t, err)
	if linked != link {
		t.Fatalf("copied relation did not materialize in the branch project: %+v", linked)
	}
	unchangedSource, err := repo.SpaceDraft(ctx, owner, source.ID)
	must(t, err)
	unchangedRelease, err := repo.SpaceRelease(ctx, owner, source.ID, firstRelease.Revision)
	must(t, err)
	if !reflect.DeepEqual(unchangedSource, saved) || !reflect.DeepEqual(unchangedRelease.Configuration, firstRelease.Configuration) {
		t.Fatal("editing the destination changed the source draft or release")
	}
	unchangedRecord, err := repo.Record(ctx, owner, sourceProject.ID, sourceRecord.ID)
	must(t, err)
	if unchangedRecord.Title != sourceRecord.Title || string(unchangedRecord.Values["evidence"]) != `"受限缺陷验证默认值"` {
		t.Fatalf("destination writes changed the source project data: %+v", unchangedRecord)
	}

	assertConflictingSpaceCopies(t, db, repo, copier, request, target, targetRelease.Revision)
	assertSpaceCopyRevocation(t, repo, owner, copier, member, request, target, key)
}

func assertSpaceCopyProvenance(t *testing.T, db *sql.DB, copier store.Principal, request store.CopySpaceFromReleaseInput, target store.Space, key string) {
	t.Helper()
	ctx := t.Context()
	var spaces, receipts, events, sourceEvents, publicEvents int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM spaces WHERE tenant_id=$1 AND name=$9),
		(SELECT count(*) FROM space_config_copies WHERE (tenant_id,target_space_id,source_space_id,source_release_revision,actor_member_id,idempotency_key,name) =
			($1,$2,$3,$4,$5,$8,$9)),
		(SELECT count(*) FROM space_config_audit_events a JOIN space_config_outbox e
			ON (e.tenant_id,e.space_id,e.event_id) = (a.tenant_id,a.space_id,a.id)
			WHERE (a.tenant_id,a.space_id,a.event_type,a.actor_member_id,a.request_id) = ($1,$2,'space.config_copied',$5,$6)
			AND a.release_revision IS NULL AND e.event_type='space.config_copied' AND e.schema_version=1
			AND e.payload->>'event_id'=a.id AND e.payload->>'type'=e.event_type AND e.payload->>'tenant_id'=$1 AND e.payload->>'space_id'=$2
			AND e.payload->'resource'=jsonb_build_object('type','space_configuration_draft','id',$2::text,'revision',$7::bigint)
			AND e.payload->'data'=a.details
			AND a.details=jsonb_build_object('sourceSpaceId',$3::text,'sourceReleaseRevision',$4::bigint,'draftRevision',$7::bigint)),
		(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1 AND space_id=$3 AND event_type='space.config_copied'),
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND event_type='space.config_copied')`,
		copier.TenantID, target.ID, request.SourceSpaceID, request.SourceReleaseRevision, copier.MemberID, copier.RequestID, 2, key, target.Name).
		Scan(&spaces, &receipts, &events, &sourceEvents, &publicEvents))
	if spaces != 1 || receipts != 1 || events != 1 || sourceEvents != 0 || publicEvents != 0 {
		t.Fatalf("copy must write one destination and internal provenance only: spaces=%d receipts=%d destination events=%d source events=%d public events=%d",
			spaces, receipts, events, sourceEvents, publicEvents)
	}
}

func assertSpaceCopyRollback(t *testing.T, db *sql.DB, repo *store.Store, copier store.Principal, request store.CopySpaceFromReleaseInput) {
	t.Helper()
	ctx := t.Context()
	counts := func() [7]int {
		t.Helper()
		var totals [7]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM spaces WHERE tenant_id=$1),
			(SELECT count(*) FROM space_members WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_drafts WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_releases WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_copies WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_audit_events WHERE tenant_id=$1),
			(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1)`, copier.TenantID).
			Scan(&totals[0], &totals[1], &totals[2], &totals[3], &totals[4], &totals[5], &totals[6]))
		return totals
	}
	before := counts()
	_, err := db.ExecContext(ctx, `ALTER TABLE space_config_outbox ADD CONSTRAINT reject_test_space_copy_event
		CHECK (event_type <> 'space.config_copied') NOT VALID`)
	must(t, err)
	request.Name = "故障后重试创建的空间"
	const key = "space-copy-atomic-rollback"
	_, copyErr := repo.CopySpaceFromRelease(ctx, copier, request, key)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_outbox DROP CONSTRAINT reject_test_space_copy_event`)
	must(t, err)
	var constraintError *pgconn.PgError
	if !errors.As(copyErr, &constraintError) || constraintError.ConstraintName != "reject_test_space_copy_event" {
		t.Fatalf("expected a late outbox constraint failure, got %v", copyErr)
	}
	if after := counts(); after != before {
		t.Fatalf("copy failure wrote partial membership, draft, provenance, audit or outbox: before=%v after=%v", before, after)
	}
	recovered, err := repo.CopySpaceFromRelease(ctx, copier, request, key)
	must(t, err)
	replay, err := repo.CopySpaceFromRelease(ctx, copier, request, key)
	must(t, err)
	if recovered.ID == "" || recovered != replay {
		t.Fatalf("failed transaction consumed the copy key: result=%+v replay=%+v", recovered, replay)
	}
}

func assertConflictingSpaceCopies(t *testing.T, db *sql.DB, repo *store.Store, copier store.Principal, request store.CopySpaceFromReleaseInput, alternateSource store.Space, alternateRevision int64) {
	t.Helper()
	ctx := t.Context()
	request.Name = "同键并发复制的空间"
	alternate := request
	alternate.SourceSpaceID = alternateSource.ID
	alternate.SourceReleaseRevision = alternateRevision
	const key = "different-source-copy-race"
	type outcome struct {
		space store.Space
		input store.CopySpaceFromReleaseInput
		err   error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, input := range []store.CopySpaceFromReleaseInput{request, alternate} {
		go func() {
			<-start
			space, err := repo.CopySpaceFromRelease(ctx, copier, input, key)
			results <- outcome{space, input, err}
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	must(t, winner.err)
	requireDomainError(t, loser.err, http.StatusConflict, "idempotency_conflict")
	var committed, receipts int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM spaces WHERE tenant_id=$1 AND name=$2),
		(SELECT count(*) FROM space_config_copies
			WHERE (tenant_id,target_space_id,source_space_id,source_release_revision,actor_member_id,idempotency_key)=($1,$3,$4,$5,$6,$7))`,
		copier.TenantID, request.Name, winner.space.ID, winner.input.SourceSpaceID, winner.input.SourceReleaseRevision, copier.MemberID, key).
		Scan(&committed, &receipts))
	if committed != 1 || receipts != 1 {
		t.Fatalf("conflicting concurrent sources selected more than one scope or wrong receipt: spaces=%d receipts=%d winner=%+v", committed, receipts, winner.input)
	}
}

func assertSpaceCopyRevocation(t *testing.T, repo *store.Store, owner, copier, member store.Principal, request store.CopySpaceFromReleaseInput, target store.Space, key string) {
	t.Helper()
	ctx := t.Context()
	_, err := repo.SetSpaceMember(ctx, owner, request.SourceSpaceID, copier.MemberID, "member")
	must(t, err)
	_, err = repo.CopySpaceFromRelease(ctx, copier, request, key)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	changed := request
	changed.Name = "不能借冲突错误探测旧请求"
	_, err = repo.CopySpaceFromRelease(ctx, copier, changed, key)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	must(t, repo.RemoveSpaceMember(ctx, owner, request.SourceSpaceID, copier.MemberID))
	_, err = repo.CopySpaceFromRelease(ctx, copier, request, key)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.SetSpaceMember(ctx, owner, request.SourceSpaceID, copier.MemberID, "admin")
	must(t, err)
	replay, err := repo.CopySpaceFromRelease(ctx, copier, request, key)
	must(t, err)
	if replay != target {
		t.Fatalf("restoring source authority should replay the original already-published destination: %+v", replay)
	}
	_, err = repo.SetSpaceMember(ctx, copier, target.ID, member.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, member, target.ID, copier.MemberID, "member")
	must(t, err)
	_, err = repo.CopySpaceFromRelease(ctx, copier, request, key)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	must(t, repo.RemoveSpaceMember(ctx, member, target.ID, copier.MemberID))
	_, err = repo.CopySpaceFromRelease(ctx, copier, request, key)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
}
