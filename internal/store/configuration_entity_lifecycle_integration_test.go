package store_test

import (
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestConfigurationEntityLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "Lifecycle timestamps")
	must(t, err)
	release := publishDefinitionFixture(t, repo, actor, space.ID, nodeFlowConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{
		Name: "Timestamp project", SpaceID: space.ID}, release.Revision)
	must(t, err)

	checkLifecycle := func(t *testing.T, query string, args []any, noop, remove, restore func() error) {
		t.Helper()
		read := func() (time.Time, time.Time, int64) {
			t.Helper()
			var created, updated time.Time
			var revision int64
			must(t, db.QueryRowContext(ctx, query, args...).Scan(&created, &updated, &revision))
			return created, updated, revision
		}
		created, updated, revision := read()
		if created.IsZero() || !updated.Equal(created) || revision != 1 {
			t.Fatalf("new entity lifecycle mismatch: %v %v %d", created, updated, revision)
		}
		must(t, noop())
		currentCreated, currentUpdated, currentRevision := read()
		if !currentCreated.Equal(created) || !currentUpdated.Equal(updated) || currentRevision != revision {
			t.Fatal("no-op command changed timestamps or revision")
		}
		for _, mutation := range []func() error{remove, restore} {
			must(t, mutation())
			currentCreated, currentUpdated, currentRevision = read()
			if !currentCreated.Equal(created) || !currentUpdated.After(updated) || currentRevision != revision+1 {
				t.Fatalf("revision change did not advance updated_at only: %v %v %d", currentCreated, currentUpdated, currentRevision)
			}
			updated, revision = currentUpdated, currentRevision
		}
	}

	t.Run("project view", func(t *testing.T) {
		view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(actor), project.ID, store.ViewInput{
			Name: "Project view", Mode: "list", TypeID: "delivery", Visibility: "shared",
		})
		must(t, err)
		checkLifecycle(t, `SELECT created_at,updated_at,revision FROM project_views WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			[]any{actor.TenantID, project.ID, view.ID},
			func() error {
				_, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(actor), project.ID, view.ID, store.ProjectViewEditInput{ViewInput: view.ViewInput, Revision: view.SettingsRevision})
				return err
			},
			func() error {
				return viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(actor), project.ID, view.ID, view.LifecycleRevision)
			},
			func() error {
				_, err := viewsServiceForTest(repo).RestoreViewFromRecycleBin(ctx, viewsActorForTest(actor), project.ID, view.ID, projectViewTombstoneRevisionFixture(t, repo, actor, project.ID, view.ID))
				return err
			})
	})

	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(actor), store.PanoramaViewInput{
		Name: "Panorama view", Visibility: "shared", SpaceID: space.ID,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
	})
	must(t, err)
	t.Run("metric chart", func(t *testing.T) {
		input := store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "Chart", Query: store.PanoramaMetricQueryInput{
			Measures: []store.PanoramaMetricMeasure{{ID: "total", Operation: "count"}},
		}}
		chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(actor), panorama.ID, input)
		must(t, err)
		input.Revision = chart.Revision
		checkLifecycle(t, `SELECT created_at,updated_at,revision FROM metric_charts
			WHERE (tenant_id,panorama_view_id,id)=($1,$2,$3) AND owner_kind='panorama_view'`,
			[]any{actor.TenantID, panorama.ID, chart.ID},
			func() error {
				_, err := viewsServiceForTest(repo).UpdatePanoramaMetricChart(ctx, viewsActorForTest(actor), panorama.ID, chart.ID, input)
				return err
			},
			func() error {
				return viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(actor), panorama.ID, chart.ID, chart.Revision)
			},
			func() error {
				_, err := viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(actor), panorama.ID, chart.ID, chart.Revision+1)
				return err
			})
	})
	t.Run("panorama view", func(t *testing.T) {
		checkLifecycle(t, `SELECT created_at,updated_at,revision FROM panorama_views WHERE (tenant_id,id)=($1,$2)`,
			[]any{actor.TenantID, panorama.ID},
			func() error {
				_, err := viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(actor), panorama.ID, store.PanoramaViewEditInput{Revision: panorama.Revision})
				return err
			},
			func() error {
				return viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(actor), panorama.ID, panorama.Revision)
			},
			func() error {
				recycle, err := viewsServiceForTest(repo).PanoramaViewRecycleBin(ctx, viewsActorForTest(actor), space.ID, store.RecordPageQuery{})
				if err != nil {
					return err
				}
				if len(recycle.Items) != 1 || recycle.Items[0].ID != panorama.ID ||
					!store.ValidPanoramaRecycleRevision(recycle.Items[0].Revision) {
					t.Fatalf("deleted panorama is missing from recycle bin: %+v", recycle)
				}
				_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(actor), space.ID, panorama.ID, recycle.Items[0].Revision)
				return err
			})
	})

	t.Run("template draft and publication", func(t *testing.T) {
		template, err := createTemplateFromDefinition(ctx, repo, actor, store.CreateTemplateInput{
			Name: "Draft template", SpaceID: space.ID, DraftOnly: true}, release.Revision)
		must(t, err)
		read := func() (time.Time, time.Time, time.Time) {
			t.Helper()
			var created, rootUpdated, draftUpdated time.Time
			must(t, db.QueryRowContext(ctx, `SELECT root.created_at,root.updated_at,draft.updated_at
				FROM project_templates root JOIN project_template_drafts draft ON (draft.tenant_id,draft.template_id)=(root.tenant_id,root.id)
				WHERE (root.tenant_id,root.id)=($1,$2)`, actor.TenantID, template.ID).Scan(&created, &rootUpdated, &draftUpdated))
			return created, rootUpdated, draftUpdated
		}
		created, rootUpdated, initialDraft := read()
		if created.IsZero() || !rootUpdated.Equal(created) || initialDraft.IsZero() {
			t.Fatalf("unexpected initial template and draft timestamps: %v %v %v", created, rootUpdated, initialDraft)
		}
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(actor), template.ID, store.SaveProjectTemplateDraftInput{
			Name: "Changed draft", DraftRevision: templateDraftRevision(t, repo, actor, template.ID),
		})
		must(t, err)
		currentCreated, currentRoot, draftUpdated := read()
		if !currentCreated.Equal(created) || !currentRoot.Equal(rootUpdated) || !draftUpdated.After(initialDraft) {
			t.Fatal("saving a draft changed the template root or left the draft timestamp unchanged")
		}
		_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		currentCreated, publishedRoot, currentDraft := read()
		if !currentCreated.Equal(created) || !publishedRoot.After(rootUpdated) || !currentDraft.Equal(draftUpdated) {
			t.Fatal("publishing changed the draft timestamp or failed to advance the template root")
		}
		_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		_, currentRoot, currentDraft = read()
		if !currentRoot.Equal(publishedRoot) || !currentDraft.Equal(draftUpdated) {
			t.Fatal("replaying publication changed timestamps")
		}
	})
}
