package definition_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTemplateRecycleBinOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "template-recycle"}
	member := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := foreignDefinitionAdmin(t, repo)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "Template recycle scope")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, member.MemberID, "member")
	must(t, err)
	tpl, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "Lifecycle template", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), tpl.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: tpl.Name, Definition: &definition,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), tpl.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	creation := configmodel.CreateProjectInput{Name: "Adopted template", SpaceID: space.ID, TemplateID: tpl.ID, TemplateRevision: release.Revision}
	project, err := createDefinitionProject(ctx, repo, owner, creation)
	must(t, err)
	if tpl.LifecycleRevision != 1 || draft.LifecycleRevision != 1 || release.LifecycleRevision != 1 {
		t.Fatalf("authoring changed lifecycle revision: %+v / %+v / %+v", tpl, draft.Template, release.Template)
	}
	_, err = repo.Definition.DeleteTemplate(ctx, definitionActorForTest(member), tpl.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.DeleteTemplate(ctx, definitionActorForTest(foreign), tpl.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.DeleteTemplate(ctx, definitionActorForTest(owner), tpl.ID, 2)
	requireDomainError(t, err, http.StatusConflict, "stale_template_lifecycle_revision")

	deleted, err := repo.Definition.DeleteTemplate(ctx, definitionActorForTest(owner), tpl.ID, tpl.LifecycleRevision)
	must(t, err)
	if deleted.ID != tpl.ID || deleted.Revision != 2 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != owner.MemberID {
		t.Fatalf("bad tombstone: %+v", deleted)
	}
	items, err := repo.Definition.Templates(ctx, definitionActorForTest(member))
	must(t, err)
	drafts, err := repo.Definition.TemplateDrafts(ctx, definitionActorForTest(owner))
	must(t, err)
	if slices.ContainsFunc(items, func(item configmodel.Template) bool { return item.ID == tpl.ID }) ||
		slices.ContainsFunc(drafts, func(item configmodel.ProjectTemplateDraftSummary) bool { return item.ID == tpl.ID }) {
		t.Fatal("active listings exposed a deleted template")
	}
	_, err = repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), tpl.ID)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), tpl.ID, release.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = createDefinitionProject(ctx, repo, owner, creation)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "Rejected derivation", SpaceID: space.ID, DraftOnly: true, SourceTemplateID: tpl.ID, SourceTemplateRevision: release.Revision,
	})
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(owner), project.ID)
	must(t, err)
	if len(workspace.Types) != len(definition.Types) {
		t.Fatalf("existing project lost its pinned definitions: %+v", workspace.Types)
	}

	second, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{Name: "Second template", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	_, err = repo.Definition.DeleteTemplate(ctx, definitionActorForTest(member), second.ID, second.LifecycleRevision)
	if err == nil {
		t.Fatal("a member without template management deleted a template")
	}
	_, err = repo.Definition.DeleteTemplate(ctx, definitionActorForTest(owner), second.ID, second.LifecycleRevision)
	must(t, err)
	bin, err := repo.Definition.TemplateRecycleBin(ctx, definitionActorForTest(owner), definitionfixture.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != second.ID || bin.NextCursor == "" {
		t.Fatalf("bad first bin page: %+v", bin)
	}
	bin, err = repo.Definition.TemplateRecycleBin(ctx, definitionActorForTest(owner), definitionfixture.RecordPageQuery{Limit: 1, Cursor: bin.NextCursor})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != tpl.ID || bin.NextCursor != "" {
		t.Fatalf("bad second bin page: %+v", bin)
	}
	for _, actor := range []testworld.Actor{member, foreign} {
		bin, err := repo.Definition.TemplateRecycleBin(ctx, definitionActorForTest(actor), definitionfixture.RecordPageQuery{})
		must(t, err)
		if len(bin.Items) != 0 {
			t.Fatalf("recycle bin leaked across access boundary: %+v", bin)
		}
	}
	_, err = repo.Definition.RestoreTemplateFromRecycleBin(ctx, definitionActorForTest(owner), tpl.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_template_lifecycle_revision")
	restored, err := repo.Definition.RestoreTemplateFromRecycleBin(ctx, definitionActorForTest(owner), tpl.ID, deleted.Revision)
	must(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("bad restored template: %+v", restored)
	}
	again, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), tpl.ID, release.Revision)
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
