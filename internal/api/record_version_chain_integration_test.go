package api_test

import (
	"fmt"
	"reflect"
	"sync"
	"testing"

	"ones.local/backend/internal/definitionkit/configmodel"
	domain "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/attachmentfixture"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestVersionChainOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	repo := projectfixture.New(db, domain.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := workItemActorForAPITest(t, admin)
	p, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "版本并发"})
	must(t, err)
	def := configmodel.ProjectDefinition{
		Roles: []configmodel.ProjectRoleDefinition{{ID: "artist", Key: "artist", Name: "美术"}},
		Types: []configmodel.ProjectWorkItemType{
			{ID: "art", Key: "art", Name: "美术", VersionedMedia: true},
			{ID: "private", Key: "private", Name: "私密", VersionedMedia: true, RoleIDs: []string{"artist"}, MediaFieldPolicy: &configmodel.MediaFieldPolicy{ReadRoleIDs: []string{"artist"}}},
		},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), p.ID, def)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), p.ID, "zhou", "viewer")
	must(t, err)
	upload := func(name string) workitemkit.VersionInput {
		file := uploadAPITestAttachment(t, db, store, repo, admin, p.ID, name+".png", []byte(name))
		return workitemkit.VersionInput{UploadID: file.ID, Description: name}
	}
	first := upload("first")
	create := workitemkit.CreateWorkItemInput{TypeID: "art", Title: "原画", FirstVersion: &first}
	record, err := repo.WorkItems.CreateWorkItem(ctx, actor, p.ID, create, "create")
	must(t, err)
	replay, err := repo.WorkItems.CreateWorkItem(ctx, actor, p.ID, create, "create")
	must(t, err)
	if replay.ID != record.ID || replay.WorkItemRevision != record.WorkItemRevision {
		t.Fatal("creation receipt changed")
	}
	inputs := []workitemkit.VersionInput{upload("a"), upload("b"), upload("c")}
	start := make(chan struct{})
	var group sync.WaitGroup
	versions := make([]domain.RecordVersion, 6)
	failures := make([]error, 6)
	for i := range versions {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			versions[i], failures[i] = repo.WorkItems.AppendRecordVersion(ctx, actor, p.ID, record.ID, inputs[i%3], fmt.Sprintf("append-%d", i%3))
		}()
	}
	close(start)
	group.Wait()
	seen := map[int64]bool{}
	for i, err := range failures {
		must(t, err)
		if versions[i].VersionID != versions[i%3].VersionID {
			t.Fatal("different version on replay")
		}
		seen[versions[i].VersionNo] = true
	}
	if len(seen) != 3 || !seen[2] || !seen[3] || !seen[4] {
		t.Fatalf("numbers %v", seen)
	}
	if _, err = repo.WorkItems.AppendRecordVersion(ctx, actor, p.ID, record.ID, first, "reused"); err == nil {
		t.Fatal("accepted duplicate upload")
	}
	if _, err = repo.WorkItems.AppendRecordVersion(ctx, actor, p.ID, record.ID, first, "append-0"); err == nil {
		t.Fatal("accepted changed input")
	}
	var number, generation, header, visible int
	err = db.QueryRowContext(ctx, `SELECT media_version_no,generation,record_header_generation FROM records r JOIN record_field_clocks c
 ON (r.tenant_id,r.project_id,r.id)=(c.tenant_id,c.project_id,c.record_id)
 WHERE r.id=$1 AND field_id='sys_media_versions'`, record.ID).Scan(&number, &generation, &header)
	must(t, err)
	if number != 4 || generation != 4 || header != 1 {
		t.Fatalf("number %d generation %d header %d", number, generation, header)
	}
	viewer := workItemActorForAPITest(t, testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"})
	hidden, err := repo.WorkItems.CreateWorkItem(ctx, actor, p.ID, workitemkit.CreateWorkItemInput{TypeID: "private", Title: "限制", RoleAssignments: map[string][]string{"artist": {admin.MemberID}}}, "private")
	must(t, err)
	previous, err := repo.WorkItems.RecordHistory(ctx, viewer, p.ID, hidden.ID, workitemkit.RecordPageQuery{Limit: 1})
	must(t, err)
	before, err := repo.WorkItems.Record(ctx, viewer, p.ID, hidden.ID)
	must(t, err)
	_, err = repo.WorkItems.AppendRecordVersion(ctx, actor, p.ID, hidden.ID, upload("hidden"), "hidden")
	must(t, err)
	after, err := repo.WorkItems.Record(ctx, viewer, p.ID, hidden.ID)
	must(t, err)
	if before.WorkItemRevision != after.WorkItemRevision {
		t.Fatal("private field advanced viewer revision")
	}
	page, err := repo.WorkItems.RecordHistory(ctx, viewer, p.ID, hidden.ID, workitemkit.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || !reflect.DeepEqual(page, previous) {
		t.Fatalf("private history exposed %+v", page)
	}
	var total, wrong int
	err = db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE customer_visible),
 count(*) FILTER(WHERE project_customer_event(tenant_id,project_id,event_type,jsonb_set(payload,'{data,versionNo}','9000')) IS NOT NULL)
 FROM event_outbox WHERE project_id=$1 AND event_type='asset.version.created'`, p.ID).Scan(&total, &visible, &wrong)
	must(t, err)
	if total != 5 || visible != 4 || wrong != 0 {
		t.Fatalf("events %d, public %d, wrong ownership %d", total, visible, wrong)
	}
}
