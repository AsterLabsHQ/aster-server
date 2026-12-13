package definition_test

import (
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestConfigurationEntityLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "Lifecycle timestamps")
	must(t, err)
	release := publishDefinitionTemplate(t, repo, actor, space.ID, projectfixture.NodeFlowDefinition())
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{
		Name: "Timestamp project", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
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
		view, err := repo.Views.CreateView(ctx, viewActor(actor), project.ID, configmodel.ViewInput{
			Name: "Project view", Mode: "list", TypeID: "delivery", Visibility: "shared",
		})
		must(t, err)
		checkLifecycle(t, `SELECT created_at,updated_at,revision FROM project_views WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			[]any{actor.TenantID, project.ID, view.ID},
			func() error {
				_, err := repo.Views.UpdateView(ctx, viewActor(actor), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: view.ViewInput, Revision: view.SettingsRevision})
				return err
			},
			func() error {
				return repo.Views.DeleteView(ctx, viewActor(actor), project.ID, view.ID, view.LifecycleRevision)
			},
			func() error {
				_, err := repo.Views.RestoreViewFromRecycleBin(ctx, viewActor(actor), project.ID, view.ID, projectViewTombstoneRevisionFixture(t, repo, actor, project.ID, view.ID))
				return err
			})
	})

	panorama, err := repo.Views.CreatePanoramaView(ctx, viewActor(actor), viewsmodel.PanoramaViewInput{
		Name: "Panorama view", Visibility: "shared", SpaceID: space.ID,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
	})
	must(t, err)
	t.Run("metric chart", func(t *testing.T) {
		input := viewsmodel.MetricChartInput{Display: configmodel.MetricChartDisplay{Type: "table"}, Name: "Chart", Query: configmodel.PanoramaMetricQueryInput{
			Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "total", Operation: "count"}},
		}}
		chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewActor(actor), panorama.ID, input)
		must(t, err)
		input.Revision = chart.Revision
		checkLifecycle(t, `SELECT created_at,updated_at,revision FROM metric_charts
			WHERE (tenant_id,panorama_view_id,id)=($1,$2,$3) AND owner_kind='panorama_view'`,
			[]any{actor.TenantID, panorama.ID, chart.ID},
			func() error {
				_, err := repo.Views.UpdatePanoramaMetricChart(ctx, viewActor(actor), panorama.ID, chart.ID, input)
				return err
			},
			func() error {
				return repo.Views.DeletePanoramaMetricChart(ctx, viewActor(actor), panorama.ID, chart.ID, chart.Revision)
			},
			func() error {
				_, err := repo.Views.RestorePanoramaMetricChartFromRecycleBin(ctx, viewActor(actor), panorama.ID, chart.ID, chart.Revision+1)
				return err
			})
	})
	t.Run("panorama view", func(t *testing.T) {
		checkLifecycle(t, `SELECT created_at,updated_at,revision FROM panorama_views WHERE (tenant_id,id)=($1,$2)`,
			[]any{actor.TenantID, panorama.ID},
			func() error {
				_, err := repo.Views.UpdatePanoramaView(ctx, viewActor(actor), panorama.ID, viewsmodel.PanoramaViewEditInput{Revision: panorama.Revision})
				return err
			},
			func() error {
				return repo.Views.DeletePanoramaView(ctx, viewActor(actor), panorama.ID, panorama.Revision)
			},
			func() error {
				recycle, err := repo.Views.PanoramaViewRecycleBin(ctx, viewActor(actor), space.ID, workitemmodel.RecordPageQuery{})
				if err != nil {
					return err
				}
				if len(recycle.Items) != 1 || recycle.Items[0].ID != panorama.ID ||
					!viewsmodel.ValidPanoramaRecycleRevision(recycle.Items[0].Revision) {
					t.Fatalf("deleted panorama is missing from recycle bin: %+v", recycle)
				}
				_, err = repo.Views.RestorePanoramaViewFromRecycleBin(ctx, viewActor(actor), space.ID, panorama.ID, recycle.Items[0].Revision)
				return err
			})
	})

	t.Run("template draft and publication", func(t *testing.T) {
		template, err := saveNamedTemplateFixture(ctx, repo, actor, configmodel.CreateTemplateInput{
			Name: "Draft template", SpaceID: space.ID,
		}, *release.Definition)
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
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(actor), template.ID, configmodel.SaveProjectTemplateDraftInput{
			Name: "Changed draft", DraftRevision: template.DraftRevision,
		})
		must(t, err)
		currentCreated, currentRoot, draftUpdated := read()
		if !currentCreated.Equal(created) || !currentRoot.Equal(rootUpdated) || !draftUpdated.After(initialDraft) {
			t.Fatal("saving a draft changed the template root or left the draft timestamp unchanged")
		}
		_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		currentCreated, publishedRoot, currentDraft := read()
		if !currentCreated.Equal(created) || !publishedRoot.After(rootUpdated) || !currentDraft.Equal(draftUpdated) {
			t.Fatal("publishing changed the draft timestamp or failed to advance the template root")
		}
		_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(actor), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		_, currentRoot, currentDraft = read()
		if !currentRoot.Equal(publishedRoot) || !currentDraft.Equal(draftUpdated) {
			t.Fatal("replaying publication changed timestamps")
		}
	})
}
