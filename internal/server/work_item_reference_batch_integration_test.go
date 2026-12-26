package server_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkItemReferenceListsBatchVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "Reference visibility")
	must(t, err)
	project, err := createDefinedProject(ctx, world.Definition, definitionActorForAPITest(t, admin),
		configmodel.CreateProjectInput{Name: "Reference visibility", SpaceID: space.ID}, configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{
				{ID: "open-parent", Key: "open-parent", Name: "Open parent", Visibility: "project"},
				{ID: "private-parent", Key: "private-parent", Name: "Private parent", Visibility: "participants"},
				{ID: "child", Key: "child", Name: "Child", Visibility: "project", IsTask: true},
			},
		})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	public := create(workitemmodel.CreateWorkItemInput{TypeID: "open-parent", Title: "Visible owner"})
	private := create(workitemmodel.CreateWorkItemInput{TypeID: "private-parent", Title: "Hidden owner"})
	owners := map[string]string{}
	children := make([]workitemmodel.Record, 0, 4)
	for _, parent := range []workitemmodel.Record{public, private} {
		for range 2 {
			child := create(workitemmodel.CreateWorkItemInput{
				TypeID: "child", Title: "Assigned child", OwnerID: parent.ID, AssigneeIDs: []string{viewer.MemberID},
			})
			children = append(children, child)
			if parent.ID == public.ID {
				owners[child.ID] = public.ID
			} else {
				owners[child.ID] = ""
			}
		}
	}
	actor := workItemActorForAPITest(t, viewer)
	assertPage := func(t *testing.T, load func() ([]workitemmodel.Record, error)) {
		t.Helper()
		var records []workitemmodel.Record
		statements, err := trace.Capture(func() error {
			var err error
			records, err = load()
			return err
		})
		must(t, err)
		found := 0
		for _, record := range records {
			if want, ok := owners[record.ID]; ok {
				found++
				if record.OwnerID != want {
					t.Fatalf("child %q owner=%q, want %q", record.ID, record.OwnerID, want)
				}
			}
		}
		if found != len(owners) {
			t.Fatalf("found %d of %d expected children", found, len(owners))
		}
		reads := 0
		for _, statement := range statements {
			if strings.HasPrefix(statement.SQL, "SELECT r.id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND ") &&
				slices.ContainsFunc(statement.Args, func(arg any) bool {
					id, ok := arg.(string)
					return ok && id == project.ID
				}) {
				reads++
			}
		}
		if reads != 1 {
			t.Fatalf("expected one reference query, got %d", reads)
		}
	}
	t.Run("my work", func(t *testing.T) {
		assertPage(t, func() ([]workitemmodel.Record, error) {
			result, err := world.WorkItemProjects.MyWork(ctx, actor, workitembiz.MyWorkQuery{Limit: 100})
			records := make([]workitemmodel.Record, 0, len(result.Items))
			for _, item := range result.Items {
				records = append(records, item.Record)
			}
			return records, err
		})
	})
	t.Run("archived", func(t *testing.T) {
		for _, child := range children {
			_, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, child.ID,
				lifecycleFixtureRevision(t, world, admin, project.ID, child.ID), true)
			must(t, err)
		}
		assertPage(t, func() ([]workitemmodel.Record, error) {
			result, err := world.WorkItems.ArchivedRecords(ctx, actor, project.ID, workitembiz.RecordPageQuery{})
			records := make([]workitemmodel.Record, 0, len(result.Items))
			for _, item := range result.Items {
				records = append(records, item.Record)
			}
			return records, err
		})
	})
}
