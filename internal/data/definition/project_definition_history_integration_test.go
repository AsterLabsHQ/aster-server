package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectDefinitionHistoryAndRestoreOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "项目定义历史"})
	must(t, err)
	save := func(draft configmodel.ProjectDefinitionDraft, base int64) configmodel.ProjectDefinitionDraft {
		t.Helper()
		updated, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: base, Configuration: draft.Configuration,
		})
		must(t, err)
		return updated
	}
	publish := func(draft configmodel.ProjectDefinitionDraft, hash string) (configmodel.ProjectConfig, error) {
		t.Helper()
		return repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, PreviewHash: hash,
		})
	}
	preview := func(draft configmodel.ProjectDefinitionDraft) configmodel.ProjectDefinitionPublishPreview {
		t.Helper()
		result, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PreviewProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		return result
	}
	createBug := func(title, priority string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title,
			Values: map[string]json.RawMessage{"priority": json.RawMessage(`"` + priority + `"`)}}, "")
		must(t, err)
		return item
	}

	// A blank project starts with an empty definition at its first configuration revision.
	initial, err := repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(owner), project.ID, 0, 1)
	must(t, err)
	if len(initial.Items) != 1 || initial.Items[0].Revision != 1 || initial.Items[0].DraftRevision != 0 ||
		initial.Items[0].BaseProjectRevision != 0 || !initial.Items[0].IsCurrent || initial.NextBeforeRevision != 0 {
		t.Fatalf("blank project did not report its initial definition: %+v", initial)
	}
	initialRelease, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(owner), project.ID, 1)
	must(t, err)
	if initialRelease.Configuration.Revision != initialRelease.Revision {
		t.Fatalf("initial definition has a different version than its release: %+v", initialRelease)
	}
	summaryJSON, err := json.Marshal(initialRelease.ProjectDefinitionReleaseSummary)
	must(t, err)
	var summary map[string]json.RawMessage
	must(t, json.Unmarshal(summaryJSON, &summary))
	if summary["draftRevision"] != nil || summary["baseProjectRevision"] != nil {
		t.Fatalf("initial definition falsely claims a draft or base: %s", summaryJSON)
	}
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	draft.Configuration = projectfixture.SampleDefinition()
	draft.Configuration.Types[0].Name = "原始缺陷"
	firstDraft := save(draft, draft.BaseProjectRevision)
	firstConfig, err := publish(firstDraft, "")
	must(t, err)
	first := firstConfig.Revision
	firstRecord := createBug("第一版缺陷", "urgent")

	draft, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	draft.Configuration.Types[0].Name = "重命名的缺陷"
	retainedOption := configmodel.Option{ID: "triage", Label: "待分流"}
	draft.Configuration.Fields[0].Options = append(draft.Configuration.Fields[0].Options, retainedOption)
	draft.Configuration.Fields = append(draft.Configuration.Fields, configmodel.ProjectField{ID: "triage-note", Key: "triage-note", Name: "分流附注", Kind: "text"})
	secondDraft := save(draft, draft.BaseProjectRevision)
	secondConfig, err := publish(secondDraft, "")
	must(t, err)
	second := secondConfig.Revision
	secondRecord := createBug("使用新版选项的缺陷", retainedOption.ID)
	secondConfig.Modules = []configmodel.Module{{ID: "issues", TypeID: "bug", Name: "缺陷工作台"}}
	overlay, err := repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(secondConfig))
	must(t, err)
	if overlay.Revision <= second {
		t.Fatalf("config-only publication changed the active definition: %+v", overlay)
	}

	head, err := repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(owner), project.ID, 0, 1)
	must(t, err)
	if len(head.Items) != 1 || head.Items[0].Revision != second || !head.Items[0].IsCurrent || head.NextBeforeRevision != second ||
		head.Items[0].DraftRevision != secondDraft.Revision || head.Items[0].BaseProjectRevision != secondDraft.BaseProjectRevision ||
		head.Items[0].PublishedAt.IsZero() || head.Items[0].RestoredFromRevision != 0 {
		t.Fatalf("latest history page lost the release, draft, or active pin: %+v", head)
	}
	tail, err := repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(owner), project.ID, head.NextBeforeRevision, 1)
	must(t, err)
	if len(tail.Items) != 1 || tail.Items[0].Revision != first || tail.Items[0].IsCurrent || tail.NextBeforeRevision != first {
		t.Fatalf("history cursor repeated or skipped a release: %+v", tail)
	}
	oldDefinition, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(owner), project.ID, first)
	must(t, err)
	newDefinition, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(owner), project.ID, second)
	must(t, err)
	if oldDefinition.Configuration.Types[0].Name != "原始缺陷" || newDefinition.Configuration.Types[0].Name != "重命名的缺陷" ||
		len(oldDefinition.Configuration.Fields[0].Options) != 2 || len(newDefinition.Configuration.Fields[0].Options) != 3 {
		t.Fatalf("published history did not store separate immutable definitions: first=%+v second=%+v", oldDefinition, newDefinition)
	}
	_, err = repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(owner), project.ID, overlay.Revision)
	requireDomainError(t, err, http.StatusNotFound, "project_definition_release_not_found")
	comparison, err := repo.Definition.CompareProjectDefinitionReleases(ctx, definitionActorForTest(owner), project.ID, first, second)
	must(t, err)
	seen := make(map[string]bool)
	for _, change := range comparison.Changes {
		seen[change.Kind+"/"+change.ID] = true
		switch change.Kind + "/" + change.ID {
		case "type/bug":
			var before, after configmodel.ProjectWorkItemType
			must(t, json.Unmarshal(change.Before, &before))
			must(t, json.Unmarshal(change.After, &after))
			if change.Action != "updated" || before.Name != "原始缺陷" || after.Name != "重命名的缺陷" {
				t.Fatalf("type diff lost the before/after definitions: %+v", change)
			}
		case "field/priority":
			var before, after configmodel.ProjectField
			must(t, json.Unmarshal(change.Before, &before))
			must(t, json.Unmarshal(change.After, &after))
			if change.Action != "updated" || slices.Contains(before.Options, retainedOption) || !slices.Contains(after.Options, retainedOption) {
				t.Fatalf("field diff lost an option change: %+v", change)
			}
		case "field/triage-note":
			var after configmodel.ProjectField
			must(t, json.Unmarshal(change.After, &after))
			if change.Action != "added" || after.Kind != "text" || (len(change.Before) > 0 && string(change.Before) != "null") {
				t.Fatalf("added field diff included the wrong snapshots: %+v", change)
			}
		default:
			t.Fatalf("definition diff included an unrelated change: %+v", change)
		}
	}
	if len(seen) != 3 || len(comparison.Changes) != len(seen) {
		t.Fatalf("definition diff lost or repeated changes: %+v", comparison)
	}
	reverse, err := repo.Definition.CompareProjectDefinitionReleases(ctx, definitionActorForTest(owner), project.ID, second, first)
	must(t, err)
	removed := false
	for _, change := range reverse.Changes {
		if change.Kind == "field" && change.ID == "triage-note" {
			removed = change.Action == "removed" && len(change.Before) > 0 && (len(change.After) == 0 || string(change.After) == "null")
		}
	}
	if !removed {
		t.Fatalf("reverse comparison lost the removed item: %+v", reverse)
	}

	currentDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	restoreInput := configmodel.RestoreProjectDefinitionDraftInput{Revision: currentDraft.Revision, BaseProjectRevision: overlay.Revision}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	siblingAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	sibling, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "同空间的独立项目", SpaceID: project.SpaceID})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), sibling.ID, siblingAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(editor), project.ID, 0, 1)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(editor), project.ID, first, restoreInput)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Definition.CompareProjectDefinitionReleases(ctx, definitionActorForTest(siblingAdmin), project.ID, first, second)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(testworld.Actor{TenantID: "other-tenant", MemberID: owner.MemberID}), project.ID, first)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, overlay.Revision, restoreInput)
	requireDomainError(t, err, http.StatusNotFound, "project_definition_release_not_found")
	stale := restoreInput
	stale.BaseProjectRevision = second
	_, err = repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, first, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")

	countEvents := func(eventType string) int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,$3)`,
			owner.TenantID, project.ID, eventType).Scan(&count))
		return count
	}
	const restoreEvent = "project.definition_draft_restored"
	const publishedEvent = "project.config_published"
	publishesBefore := countEvents(publishedEvent)
	restored, err := repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, first, restoreInput)
	must(t, err)
	if restored.Revision != restoreInput.Revision+1 || restored.BaseProjectRevision != overlay.Revision || restored.RestoredFromRevision != first ||
		restored.Configuration.Types[0].Name != "原始缺陷" || countEvents(publishedEvent) != publishesBefore {
		t.Fatalf("restore did not create an isolated draft: %+v", restored)
	}
	_, err = repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, second, restoreInput)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
	stored, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if !reflect.DeepEqual(restored, stored) {
		t.Fatalf("rejected stale restore replaced the current draft: after=%+v want=%+v", stored, restored)
	}
	live, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if live.Revision != overlay.Revision || live.Types[0].Name != "重命名的缺陷" {
		t.Fatalf("restored draft changed running configuration: %+v", live)
	}
	var privateRestoreCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE (tenant_id,project_id,event_type)=($1,$2,$3)
		AND payload->'resource' @> jsonb_build_object('type','project_definition_draft','id',$2::text,'revision',$4::bigint)
		AND payload->'data' = jsonb_build_object('sourceDefinitionRevision',$5::bigint,'draftRevision',$4::bigint,'baseProjectRevision',$6::bigint)
		AND customer_payload IS NULL`, owner.TenantID, project.ID, restoreEvent, restored.Revision, first, overlay.Revision).Scan(&privateRestoreCount))
	if privateRestoreCount != 1 || countEvents(restoreEvent) != 1 {
		t.Fatalf("restore event was missing, duplicated, or projected to customers: private=%d", privateRestoreCount)
	}

	blocked := preview(restored)
	if blocked.CanPublish || blocked.PreviewHash != "" || !slices.ContainsFunc(blocked.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
		return issue.Code == "option_in_use"
	}) {
		t.Fatalf("restored definition bypassed compatibility with live records: %+v", blocked)
	}
	_, err = publish(restored, "")
	requireDomainError(t, err, http.StatusConflict, "option_in_use")
	restored.Configuration.Fields[0].Options = append(restored.Configuration.Fields[0].Options, retainedOption)
	edited := save(restored, overlay.Revision)
	if edited.RestoredFromRevision != first {
		t.Fatalf("saving edits lost restoration lineage: %+v", edited)
	}
	approved := preview(edited)
	if !approved.CanPublish || approved.PreviewHash == "" {
		t.Fatalf("restored definition still failed after preserving the used option: %+v", approved)
	}
	thirdConfig, err := publish(edited, approved.PreviewHash)
	must(t, err)
	replayed, err := publish(edited, approved.PreviewHash)
	must(t, err)
	third := thirdConfig.Revision
	if third != overlay.Revision+1 || replayed.Revision != third || countEvents(publishedEvent) != publishesBefore+1 || len(thirdConfig.Modules) != 1 {
		t.Fatalf("restored publication lost current overlays or repeated its mutation: %+v", thirdConfig)
	}
	history, err := repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(owner), project.ID, 0, 10)
	must(t, err)
	if len(history.Items) != 4 || history.Items[0].Revision != third || !history.Items[0].IsCurrent || history.Items[0].RestoredFromRevision != first ||
		history.Items[1].Revision != second || history.Items[1].IsCurrent || history.Items[2].Revision != first || history.Items[2].IsCurrent ||
		history.Items[3].Revision != 1 || history.NextBeforeRevision != 0 {
		t.Fatalf("restoration rewrote history or lost its lineage: %+v", history)
	}
	savedThird, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(owner), project.ID, third)
	must(t, err)
	if savedThird.RestoredFromRevision != first || savedThird.Configuration.Types[0].Name != "原始缺陷" || len(savedThird.Configuration.Fields[0].Options) != 3 {
		t.Fatalf("new published snapshot lost the chosen draft or lineage: %+v", savedThird)
	}
	var projectedPublicationCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE (tenant_id,project_id,event_type)=($1,$2,$3)
		AND payload->'data' @> jsonb_build_object('restoredFromRevision',$4::bigint,'revision',$5::bigint)
		AND customer_payload->'data'=jsonb_build_object('revision',$5::bigint)`,
		owner.TenantID, project.ID, publishedEvent, first, third).Scan(&projectedPublicationCount))
	if projectedPublicationCount != 1 {
		t.Fatalf("publication event lost lineage or changed customer contract: %d", projectedPublicationCount)
	}
	for _, previous := range []struct {
		item       workitemmodel.Record
		revision   int64
		definition configmodel.ProjectDefinition
	}{{firstRecord, first, oldDefinition.Configuration}, {secondRecord, second, newDefinition.Configuration}} {
		item, err := repo.WorkItems.Record(ctx, workItemActor(owner), project.ID, previous.item.ID)
		must(t, err)
		version, err := repo.Definition.ProjectDefinitionRelease(ctx, definitionActorForTest(owner), project.ID, previous.revision)
		must(t, err)
		if !reflect.DeepEqual(item.Values, previous.item.Values) || !reflect.DeepEqual(version.Configuration, previous.definition) {
			t.Fatalf("restoration changed a historical record or its snapshot: item=%+v release=%+v", item, version)
		}
	}
	_ = createBug("最新版缺陷", retainedOption.ID)
	postPublish, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	newDraft := save(postPublish, third)
	if newDraft.RestoredFromRevision != 0 {
		t.Fatalf("a new draft incorrectly inherited an already published restore source: %+v", newDraft)
	}
}
