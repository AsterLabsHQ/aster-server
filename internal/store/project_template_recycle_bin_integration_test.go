package store_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestProjectTemplateRecycleBinOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "template-recycle"}
	member := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := otherTenantAdmin(t, db)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "Template recycle scope")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID, "member")
	must(t, err)
	tpl, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "Lifecycle template", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := sampleProjectDefinition()
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), tpl.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: tpl.Name, Definition: &definition,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), tpl.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	creation := store.CreateProjectInput{Name: "Adopted template", SpaceID: space.ID, TemplateID: tpl.ID, TemplateRevision: release.Revision}
	project, err := createProjectInOwnSpace(repo, ctx, owner, creation)
	must(t, err)
	if tpl.LifecycleRevision != 1 || draft.LifecycleRevision != 1 || release.LifecycleRevision != 1 {
		t.Fatalf("authoring changed lifecycle revision: %+v / %+v / %+v", tpl, draft.Template, release.Template)
	}
	_, err = definitionServiceForTest(repo).DeleteTemplate(ctx, definitionActorForTest(member), tpl.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).DeleteTemplate(ctx, definitionActorForTest(foreign), tpl.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).DeleteTemplate(ctx, definitionActorForTest(owner), tpl.ID, 2)
	requireDomainError(t, err, http.StatusConflict, "stale_template_lifecycle_revision")

	otherSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "Linked template scope")
	must(t, err)
	definition.Revision = 1
	otherDraft, err := saveDefinitionFixtureDraft(ctx, repo, owner, otherSpace.ID, definition)
	must(t, err)
	_, err = publishDefinitionFixtureDraft(ctx, repo, owner, otherSpace.ID, otherDraft.Revision)
	must(t, err)

	deleted, err := definitionServiceForTest(repo).DeleteTemplate(ctx, definitionActorForTest(owner), tpl.ID, tpl.LifecycleRevision)
	must(t, err)
	if deleted.ID != tpl.ID || deleted.Revision != 2 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != owner.MemberID {
		t.Fatalf("bad tombstone: %+v", deleted)
	}
	items, err := definitionServiceForTest(repo).Templates(ctx, definitionActorForTest(member))
	must(t, err)
	drafts, err := definitionServiceForTest(repo).TemplateDrafts(ctx, definitionActorForTest(owner))
	must(t, err)
	if slices.ContainsFunc(items, func(item store.Template) bool { return item.ID == tpl.ID }) ||
		slices.ContainsFunc(drafts, func(item store.ProjectTemplateDraftSummary) bool { return item.ID == tpl.ID }) {
		t.Fatal("active listings exposed a deleted template")
	}
	_, err = definitionServiceForTest(repo).TemplateDraft(ctx, definitionActorForTest(owner), tpl.ID)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(owner), tpl.ID, release.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = createProjectInOwnSpace(repo, ctx, owner, creation)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "Rejected derivation", SpaceID: space.ID, DraftOnly: true, SourceTemplateID: tpl.ID, SourceTemplateRevision: release.Revision,
	})
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	workspace, err := readWorkItemWorkspace(repo, ctx, owner, project.ID)
	must(t, err)
	if len(workspace.Types) != len(definition.Types) {
		t.Fatalf("existing project lost its pinned definitions: %+v", workspace.Types)
	}

	second, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{Name: "Second template", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	_, err = definitionServiceForTest(repo).DeleteTemplate(ctx, definitionActorForTest(member), second.ID, second.LifecycleRevision)
	if err == nil {
		t.Fatal("a member without template management deleted a template")
	}
	_, err = definitionServiceForTest(repo).DeleteTemplate(ctx, definitionActorForTest(owner), second.ID, second.LifecycleRevision)
	must(t, err)
	bin, err := definitionServiceForTest(repo).TemplateRecycleBin(ctx, definitionActorForTest(owner), definitionfixture.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != second.ID || bin.NextCursor == "" {
		t.Fatalf("bad first bin page: %+v", bin)
	}
	bin, err = definitionServiceForTest(repo).TemplateRecycleBin(ctx, definitionActorForTest(owner), definitionfixture.RecordPageQuery{Limit: 1, Cursor: bin.NextCursor})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != tpl.ID || bin.NextCursor != "" {
		t.Fatalf("bad second bin page: %+v", bin)
	}
	for _, actor := range []store.Principal{member, foreign} {
		bin, err := definitionServiceForTest(repo).TemplateRecycleBin(ctx, definitionActorForTest(actor), definitionfixture.RecordPageQuery{})
		must(t, err)
		if len(bin.Items) != 0 {
			t.Fatalf("recycle bin leaked across access boundary: %+v", bin)
		}
	}
	_, err = definitionServiceForTest(repo).RestoreTemplateFromRecycleBin(ctx, definitionActorForTest(owner), tpl.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_template_lifecycle_revision")
	restored, err := definitionServiceForTest(repo).RestoreTemplateFromRecycleBin(ctx, definitionActorForTest(owner), tpl.ID, deleted.Revision)
	must(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("bad restored template: %+v", restored)
	}
	again, err := definitionServiceForTest(repo).TemplateRelease(ctx, definitionActorForTest(owner), tpl.ID, release.Revision)
	must(t, err)
	if again.Revision != release.Revision || again.LifecycleRevision != 3 || again.Name != release.Name {
		t.Fatalf("restore changed published release: %+v", again)
	}
	var audit, events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM project_template_lifecycle_audit WHERE (tenant_id, template_id, actor_member_id, request_id)=($1,$2,$3,$4)`,
		owner.TenantID, tpl.ID, owner.MemberID, owner.RequestID).Scan(&audit))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_event_outbox WHERE (tenant_id, space_id)=($1,$2)
		AND event_type IN ('space.project_template_deleted', 'space.project_template_restored')
		AND payload->'resource'->>'type'='project_template_lifecycle' AND payload->'resource'->>'id'=$3`, owner.TenantID, space.ID, tpl.ID).Scan(&events))
	if audit != 2 || events != 2 {
		t.Fatalf("missing lifecycle audit or events: %d / %d", audit, events)
	}
}
