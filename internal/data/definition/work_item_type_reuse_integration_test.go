package definition_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemTypeReuseProjectOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "type-reuse"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "Reusable Types")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Source", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Target", SpaceID: space.ID})
	must(t, err)
	sourceConfig, err := publishProjectDefinition(ctx, repo, actor, source.ID, projectfixture.SampleDefinition())
	must(t, err)
	input := configmodel.CreateWorkItemTypeReuseInput{SourceProjectID: source.ID, SourceTypeID: "bug"}
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, input)
	must(t, err)
	if link.State != "active" || link.TargetTypeID != "" {
		t.Fatalf("unexpected registration: %+v", link)
	}
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if link.State != "active" || link.SourceRevision != sourceConfig.Revision {
		t.Fatalf("initial sync failed: %+v", link)
	}
	typeID, err := uuid.Parse(link.TargetTypeID)
	must(t, err)
	if typeID.Version() != 7 {
		t.Fatalf("target type ID = %s", typeID)
	}
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	def := draft.Configuration
	if len(def.Types) != 1 || len(def.Fields) != 2 || len(def.Workflows) != 2 || len(def.Roles) != 2 || len(def.Forms) != 1 ||
		def.Types[0].ID != link.TargetTypeID || def.Forms[0].TypeID != link.TargetTypeID || len(def.Relations) != 0 {
		t.Fatalf("unexpected dependency closure: %+v", def)
	}
	_, err = repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, input)
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_exists")
	_, err = repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), source.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: target.ID, SourceTypeID: link.TargetTypeID})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_cycle")

	oldRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{TypeID: link.TargetTypeID, Title: "Old record"}, "")
	must(t, err)
	def.Fields[0].Name = "Rejected local change"
	_, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: def})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_read_only")
	draft, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	localFlow := projectfixture.SampleDefinition().Workflows[0]
	localFlow.ID, localFlow.Key = "local-flow", "local-flow"
	draft.Configuration.Workflows = append(draft.Configuration.Workflows, localFlow)
	draft.Configuration.Types = append(draft.Configuration.Types, configmodel.ProjectWorkItemType{
		ID: "local-change", Key: "local-change", Name: "Local change", WorkflowIDs: []string{localFlow.ID}, DefaultWorkflowID: localFlow.ID,
	})
	localDraft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration})
	must(t, err)

	sourceConfig, err = editProjectDefinition(ctx, repo, actor, source.ID, func(def *configmodel.ProjectDefinition) {
		for i := range def.Workflows {
			if def.Workflows[i].ID == "regular" {
				reviseWorkflow(&def.Workflows[i])
			}
		}
	})
	must(t, err)
	awaitingDraft := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if awaitingDraft.State != "blocked" || awaitingDraft.IssueCode != "work_item_type_reuse_local_draft" ||
		awaitingDraft.TargetProjectRevision != link.TargetProjectRevision {
		t.Fatalf("source synchronization did not preserve an unpublished draft: %+v", awaitingDraft)
	}
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: localDraft.Revision, BaseProjectRevision: localDraft.BaseProjectRevision})
	must(t, err)
	synced := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if synced.SourceRevision != sourceConfig.Revision || synced.TargetTypeID != link.TargetTypeID ||
		synced.TargetProjectRevision != link.TargetProjectRevision+2 {
		t.Fatalf("expected stable identity at new version: before=%+v after=%+v", link, synced)
	}
	updatedOld, err := repo.WorkItems.Record(ctx, workItemActor(actor), target.ID, oldRecord.ID)
	must(t, err)
	newRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{TypeID: link.TargetTypeID, Title: "New record"}, "")
	must(t, err)
	if updatedOld.Workflow.Statuses[0].Name != oldRecord.Workflow.Statuses[0].Name ||
		newRecord.Workflow.Statuses[0].Name == oldRecord.Workflow.Statuses[0].Name || newRecord.WorkflowID != oldRecord.WorkflowID {
		t.Fatalf("expected pinned old workflow and latest workflow for new work items: old=%+v new=%+v", updatedOld.Workflow, newRecord.Workflow)
	}
	noChange := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if noChange.TargetProjectRevision != synced.TargetProjectRevision {
		t.Fatalf("replay published an additional revision: %+v", noChange)
	}
	localRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "local-change", Title: "Local record"}, "")
	must(t, err)
	_, err = editProjectDefinition(ctx, repo, actor, target.ID, func(def *configmodel.ProjectDefinition) {
		for i := range def.Workflows {
			if def.Workflows[i].ID == localFlow.ID {
				reviseWorkflow(&def.Workflows[i])
			}
		}
	})
	must(t, err)
	sourceRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "Source record"}, "")
	must(t, err)
	sourceDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID)
	must(t, err)
	for i := range sourceDraft.Configuration.Workflows {
		if sourceDraft.Configuration.Workflows[i].ID == "regular" {
			reviseWorkflow(&sourceDraft.Configuration.Workflows[i])
		}
	}
	sourceDraft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: sourceDraft.Revision, BaseProjectRevision: sourceDraft.BaseProjectRevision, Configuration: sourceDraft.Configuration})
	must(t, err)
	sourcePreview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: sourceDraft.Revision, BaseProjectRevision: sourceDraft.BaseProjectRevision, AutoUpgradeUnfinished: true})
	must(t, err)
	automaticRelease, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: sourceDraft.Revision, BaseProjectRevision: sourceDraft.BaseProjectRevision,
		AutoUpgradeUnfinished: true, PreviewHash: sourcePreview.PreviewHash})
	must(t, err)
	automaticRelease, err = editProjectDefinition(ctx, repo, actor, source.ID, func(def *configmodel.ProjectDefinition) {
		def.Types[0].Name += " unrelated release"
	})
	must(t, err)
	automaticSync := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if automaticSync.State != "active" || automaticSync.SourceRevision != automaticRelease.Revision {
		t.Fatalf("automatic source release did not synchronize: %+v", automaticSync)
	}
	drainWorkItemTypeReuseUpgradeJobs(t, ctx, repo)
	upgradedSource, err := repo.WorkItems.Record(ctx, workItemActor(actor), source.ID, sourceRecord.ID)
	must(t, err)
	upgradedTarget, err := repo.WorkItems.Record(ctx, workItemActor(actor), target.ID, newRecord.ID)
	must(t, err)
	unrelated, err := repo.WorkItems.Record(ctx, workItemActor(actor), target.ID, localRecord.ID)
	must(t, err)
	if upgradedSource.Workflow.Statuses[0].Name == sourceRecord.Workflow.Statuses[0].Name ||
		upgradedTarget.Workflow.Statuses[0].Name != upgradedSource.Workflow.Statuses[0].Name ||
		unrelated.Workflow.Statuses[0].Name != localRecord.Workflow.Statuses[0].Name {
		t.Fatalf("expected source and reused target records to be upgraded, with unrelated record pinned: source=%+v target=%+v unrelated=%+v",
			upgradedSource.Workflow, upgradedTarget.Workflow, unrelated.Workflow)
	}
	targetUpgrade, err := repo.Definition.ProjectWorkflowUpgrade(ctx, definitionActorForTest(actor), target.ID, automaticSync.TargetProjectRevision, "", 10)
	must(t, err)
	if targetUpgrade.State != "finished" || targetUpgrade.Upgraded != 2 || len(targetUpgrade.Items) != 2 {
		t.Fatalf("expected only the two reused target records in the upgrade results: %+v", targetUpgrade)
	}
	_, err = repo.Definition.DeleteProject(ctx, definitionActorForTest(actor), source.ID, source.LifecycleRevision)
	must(t, err)
	blocked := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if blocked.State != "blocked" || blocked.IssueCode != "project_not_found" || blocked.TargetProjectRevision != automaticSync.TargetProjectRevision {
		t.Fatalf("source deletion must preserve the last published version: %+v", blocked)
	}
	detached, err := repo.Definition.DetachWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, link.ID)
	must(t, err)
	if detached.State != "detached" || detached.DetachedAt == nil || detached.TargetTypeID != link.TargetTypeID {
		t.Fatalf("detach lost the local definition identity: %+v", detached)
	}
	_, err = editProjectDefinition(ctx, repo, actor, target.ID, func(def *configmodel.ProjectDefinition) {
		for i := range def.Types {
			if def.Types[i].ID == link.TargetTypeID {
				def.Types[i].Name = "Local ownership"
			}
		}
	})
	must(t, err)
	audit, err := repo.Definition.ProjectConfigurationAudit(ctx, definitionActorForTest(actor), target.ID, definitionfixture.ProjectConfigurationAuditQuery{
		EventType: "project.type_reuse_synced",
	})
	must(t, err)
	if len(audit.Items) != 3 || audit.Items[0].Actor.Kind != "system" || audit.Items[0].Resource.ID != link.ID {
		t.Fatalf("type reuse audit did not identify the worker or configuration link: %+v", audit)
	}
}

func TestWorkItemTypeReuseCrossSpaceConsentAndTemplateOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	targetAdmin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "reuse-target"}
	sourceAdmin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "zhou", RequestID: "reuse-source"}
	source, err := createDefinitionProject(ctx, repo, sourceAdmin, configmodel.CreateProjectInput{Name: "Source"})
	must(t, err)
	target, err := createDefinitionProject(ctx, repo, targetAdmin, configmodel.CreateProjectInput{Name: "Target"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, sourceAdmin, source.ID, projectfixture.SampleDefinition())
	must(t, err)
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(sourceAdmin), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "Reusable template"})
	must(t, err)
	input := configmodel.CreateWorkItemTypeReuseInput{SourceTemplateID: template.ID, SourceTypeID: "bug"}
	_, err = repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(targetAdmin), target.ID, input)
	requireWorkItemTypeReuseError(t, err, "template_not_found")
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(sourceAdmin), source.SpaceID, targetAdmin.MemberID, "member")
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(targetAdmin), target.ID, input)
	must(t, err)
	if link.State != "pending" {
		t.Fatalf("cross-space request skipped source consent: %+v", link)
	}
	ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if ran {
		t.Fatal("worker applied an unapproved link")
	}
	incoming, err := repo.Definition.IncomingWorkItemTypeReuses(ctx, definitionActorForTest(sourceAdmin), source.SpaceID)
	must(t, err)
	if len(incoming) != 1 || incoming[0].ID != link.ID {
		t.Fatalf("source administrator could not find the pending request: %+v", incoming)
	}
	_, err = repo.Definition.ApproveWorkItemTypeReuse(ctx, definitionActorForTest(targetAdmin), target.ID, link.ID)
	requireWorkItemTypeReuseError(t, err, "space_admin_required")
	_, err = repo.Definition.ApproveWorkItemTypeReuse(ctx, definitionActorForTest(sourceAdmin), target.ID, link.ID)
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, targetAdmin, target.ID, link.ID)
	if link.State != "active" || link.SourceRevision != template.Revision || link.TargetTypeID == "" {
		t.Fatalf("approved template did not synchronize: %+v", link)
	}
	oldRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(targetAdmin), target.ID, workitemmodel.CreateWorkItemInput{TypeID: link.TargetTypeID, Title: "Template record"}, "")
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID)
	must(t, err)
	definition := projectfixture.SampleDefinition()
	reviseWorkflow(&definition.Workflows[0])
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name, Definition: &definition})
	must(t, err)
	publish := configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision, AutoUpgradeUnfinished: true}
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID, publish)
	must(t, err)
	fetched, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(sourceAdmin), template.ID, release.Revision)
	must(t, err)
	if !release.AutoUpgradeUnfinished || !fetched.AutoUpgradeUnfinished {
		t.Fatalf("automatic upgrade choice was lost from immutable template release: %+v", fetched)
	}
	publish.AutoUpgradeUnfinished = false
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID, publish)
	requireWorkItemTypeReuseError(t, err, "project_template_release_options_changed")
	draft, err = repo.Definition.TemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID)
	must(t, err)
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: template.Name + " unrelated release",
	})
	must(t, err)
	release, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(sourceAdmin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	synced := runWorkItemTypeReuse(t, ctx, db, repo, targetAdmin, target.ID, link.ID)
	if synced.SourceRevision != release.Revision || synced.TargetTypeID != link.TargetTypeID {
		t.Fatalf("template update did not keep its local identity: %+v", synced)
	}
	drainWorkItemTypeReuseUpgradeJobs(t, ctx, repo)
	upgraded, err := repo.WorkItems.Record(ctx, workItemActor(targetAdmin), target.ID, oldRecord.ID)
	must(t, err)
	if upgraded.Workflow.Statuses[0].Name == oldRecord.Workflow.Statuses[0].Name {
		t.Fatalf("template opt-in did not upgrade the reused target record: %+v", upgraded.Workflow)
	}
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(sourceAdmin), source.SpaceID, targetAdmin.MemberID))
	for attempt := 1; attempt <= 10; attempt++ {
		blocked := runWorkItemTypeReuse(t, ctx, db, repo, targetAdmin, target.ID, link.ID)
		if blocked.State != "blocked" || blocked.IssueCode != "template_not_found" ||
			blocked.TargetProjectRevision != synced.TargetProjectRevision || blocked.SyncStopped != (attempt == 10) {
			t.Fatalf("attempt %d after revoking source access: %+v", attempt, blocked)
		}
	}
	ran, err = repo.Definition.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if ran {
		t.Fatal("worker retried a stopped reuse link")
	}
}

func drainWorkItemTypeReuseUpgradeJobs(t *testing.T, ctx context.Context, repo *projectfixture.World) {
	t.Helper()
	for range 4 {
		ran, err := repo.Definition.RunNextProjectWorkflowUpgrade(ctx)
		must(t, err)
		if !ran {
			return
		}
	}
	t.Fatal("workflow upgrade worker did not become idle")
}

func TestWorkItemTypeReuseNewWorkflowCancelsEarlierAutoUpgradeOnPostgres(t *testing.T) {
	for _, templateSource := range []bool{false, true} {
		name := "project"
		if templateSource {
			name = "template"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := pgfixture.Open(t, ctx)
			repo := projectfixture.New(db)
			actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
			source, err := createDefinitionProject(ctx, repo, actor, configmodel.CreateProjectInput{Name: "Source"})
			must(t, err)
			target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Target", SpaceID: source.SpaceID})
			must(t, err)
			definition := projectfixture.SampleDefinition()
			_, err = publishProjectDefinition(ctx, repo, actor, source.ID, definition)
			must(t, err)
			input := configmodel.CreateWorkItemTypeReuseInput{SourceProjectID: source.ID, SourceTypeID: "bug"}
			templateID := ""
			if templateSource {
				template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(actor), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "Type source"})
				must(t, err)
				templateID = template.ID
				input.SourceProjectID, input.SourceTemplateID = "", templateID
			}
			link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, input)
			must(t, err)
			link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
			item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{TypeID: link.TargetTypeID, Title: "Pinned record"}, "")
			must(t, err)
			publish := func(automatic bool) {
				t.Helper()
				reviseWorkflow(&definition.Workflows[0])
				if templateSource {
					draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(actor), templateID)
					must(t, err)
					draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(actor), templateID, configmodel.SaveProjectTemplateDraftInput{
						DraftRevision: draft.DraftRevision, Name: "Type source", Definition: &definition})
					must(t, err)
					_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(actor), templateID, configmodel.PublishProjectTemplateDraftInput{
						DraftRevision: draft.DraftRevision, AutoUpgradeUnfinished: automatic})
					must(t, err)
					return
				}
				draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID)
				must(t, err)
				draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.SaveProjectDefinitionDraftInput{
					Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})
				must(t, err)
				preview, err := repo.Definition.PreviewProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.PreviewProjectDefinitionDraftInput{
					Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, AutoUpgradeUnfinished: automatic})
				must(t, err)
				_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(actor), source.ID, configmodel.PublishProjectDefinitionDraftInput{
					Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
					AutoUpgradeUnfinished: automatic, PreviewHash: preview.PreviewHash})
				must(t, err)
			}
			publish(true)
			publish(false)
			synced := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
			if synced.State != "active" || synced.SourceRevision <= link.SourceRevision {
				t.Fatalf("newest source flow was not synchronized: %+v", synced)
			}
			drainWorkItemTypeReuseUpgradeJobs(t, ctx, repo)
			after, err := repo.WorkItems.Record(ctx, workItemActor(actor), target.ID, item.ID)
			must(t, err)
			if after.Revision != item.Revision || !after.HasNewWorkflowVersion {
				t.Fatalf("earlier opt-in upgraded a different newer flow: %+v", after)
			}
			var queued int
			must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM project_workflow_upgrade_jobs WHERE tenant_id=$1 AND project_id=$2",
				actor.TenantID, target.ID).Scan(&queued))
			if queued != 0 {
				t.Fatalf("newest workflow opted out but queued %d target jobs", queued)
			}
		})
	}
}

func runWorkItemTypeReuse(t *testing.T, ctx context.Context, db *sql.DB, repo *projectfixture.World, actor testworld.Actor,
	projectID, linkID string) configmodel.WorkItemTypeReuse {
	t.Helper()
	_, err := db.ExecContext(ctx, `UPDATE work_item_type_reuses SET next_attempt_at=clock_timestamp()
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`, actor.TenantID, projectID, linkID)
	must(t, err)
	ran, err := repo.Definition.RunNextWorkItemTypeReuse(ctx)
	must(t, err)
	if !ran {
		t.Fatal("no due link processed")
	}
	links, err := repo.Definition.WorkItemTypeReuses(ctx, definitionActorForTest(actor), projectID)
	must(t, err)
	for _, link := range links {
		if link.ID == linkID {
			return link
		}
	}
	t.Fatalf("missing status for reuse link %s", linkID)
	return configmodel.WorkItemTypeReuse{}
}

func requireWorkItemTypeReuseError(t *testing.T, err error, code string) {
	t.Helper()
	var problem *errs.Error
	if !errors.As(err, &problem) || problem.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}
