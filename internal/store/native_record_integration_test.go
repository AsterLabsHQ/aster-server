package store_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestNativeRecordIdentityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}

	t.Run("schema", func(t *testing.T) {
		var uuidColumns, shadowColumns int
		var scopedPrimaryKey bool
		must(t, db.QueryRowContext(t.Context(), `WITH expected(table_name, column_name, required) AS (
			VALUES ('records','id',true), ('tasks','id',true), ('tasks','owner_id',false),
			       ('record_links','source_id',true), ('record_links','target_id',true)
		), columns AS (
			SELECT c.relname::text AS table_name, a.attname::text AS column_name, a.atttypid, a.attnotnull
			FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid=a.attrelid
			JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
			WHERE n.nspname=pg_catalog.current_schema() AND a.attnum>0 AND NOT a.attisdropped
			  AND c.relname IN ('records','tasks','record_links')
		)
		SELECT (SELECT count(*) FROM expected e JOIN columns c USING (table_name,column_name)
			WHERE c.atttypid='pg_catalog.uuid'::regtype AND (NOT e.required OR c.attnotnull)),
			(SELECT count(*) FROM columns WHERE column_name IN
				('system_id','record_system_id','owner_system_id','source_system_id','target_system_id')),
			EXISTS (SELECT FROM pg_catalog.pg_constraint c WHERE c.conrelid='records'::regclass AND c.contype='p'
				AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY AS key(attnum, position)
				JOIN pg_catalog.pg_attribute a ON (a.attrelid,a.attnum)=(c.conrelid,key.attnum)
				ORDER BY key.position)=ARRAY['tenant_id','project_id','id'])`).Scan(&uuidColumns, &shadowColumns, &scopedPrimaryKey))
		if uuidColumns != 5 || shadowColumns != 0 || !scopedPrimaryKey {
			t.Fatalf("native schema: uuid columns=%d, identifier shadow columns=%d, scoped primary key=%t",
				uuidColumns, shadowColumns, scopedPrimaryKey)
		}
	})

	t.Run("store", func(t *testing.T) {
		ctx := t.Context()
		project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "原生工作项标识", TemplateID: "software"})
		must(t, err)
		other, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "另一标识范围", TemplateID: "software"})
		must(t, err)
		credential := installLinkTestApplication(t, repo, admin, project, "原生工作项接收方", "viewer",
			[]string{store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage})
		app := issueEventTestPrincipal(t, repo, credential, nil)
		feed, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
			InstallationID: credential.Installation.ID, ProjectID: project.ID,
			EventTypes: []string{"work_item.created", "work_item.updated", "work_item.linked"},
		})
		must(t, err)

		const replayKey = "native-record-integration"
		initial := store.CreateRecordInput{TypeID: "requirement", Title: "Native identity initial"}
		malformed := initial
		malformed.CrossSpaceFieldValues = map[string][]store.CrossSpaceFieldValue{
			"delivery": {{ProjectID: other.ID, RecordID: "business-code"}},
		}
		_, err = createRecordForTest(repo, ctx, admin, project.ID, malformed, "")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_values")

		root, err := createRecordForTest(repo, ctx, admin, project.ID, initial, replayKey)
		must(t, err)
		replay, err := createRecordForTest(repo, ctx, admin, project.ID, initial, replayKey)
		must(t, err)
		if replay.ID != root.ID || replay.Revision != root.Revision {
			t.Fatalf("create replay changed work item identity or revision: %q revision %d", replay.ID, replay.Revision)
		}
		title := "Native identity updated"
		updated, err := updateRecordForTest(repo, ctx, admin, project.ID, root.ID,
			store.UpdateRecordInput{Revision: root.Revision, Title: &title})
		must(t, err)
		if updated.ID != root.ID || updated.Title != title || updated.Revision != root.Revision+1 {
			t.Fatalf("update replaced native identity or did not update the record: %+v", updated)
		}
		childInput := store.CreateRecordInput{TypeID: "task", Title: "Native identity child", OwnerID: root.ID}
		child, err := createRecordForTest(repo, ctx, admin, project.ID, childInput, "")
		must(t, err)
		bug, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "Native identity related"}, "")
		must(t, err)
		foreignRoot, err := createRecordForTest(repo, ctx, admin, other.ID, initial, "")
		must(t, err)
		for _, id := range []string{root.ID, child.ID, bug.ID, foreignRoot.ID} {
			parsed, err := uuid.Parse(id)
			if err != nil || parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 || parsed.String() != id {
				t.Fatalf("expected a canonical generated UUIDv7, got %q", id)
			}
		}
		childRead, err := readWorkItemRecord(repo, ctx, admin, project.ID, child.ID)
		must(t, err)
		if childRead.ID != child.ID || childRead.OwnerID != root.ID {
			t.Fatalf("native task identity or owner edge was lost: %+v", childRead)
		}
		_, err = readWorkItemRecord(repo, ctx, admin, other.ID, root.ID)
		requireStatus(t, err, http.StatusNotFound)
		_, err = readWorkItemRecord(repo, ctx, admin, project.ID, "business-code")
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = db.ExecContext(ctx, `UPDATE tasks SET owner_id=$4 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			admin.TenantID, project.ID, child.ID, foreignRoot.ID)
		var violation *pgconn.PgError
		if !errors.As(err, &violation) || violation.Code != "23503" || violation.TableName != "tasks" {
			t.Fatalf("expected the native task foreign key to reject an owner in a different project, got %v", err)
		}

		requestedLink := store.CreateLinkInput{RelationID: "requirement_bug", SourceID: root.ID, TargetID: bug.ID}
		link, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, requestedLink)
		must(t, err)
		links, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(admin), project.ID, root.ID, workitemfixture.RecordLinkQueryInput{})
		must(t, err)
		if link != requestedLink || len(links.Items) != 1 || links.Items[0].Link != link || links.Items[0].Record.ID != bug.ID {
			t.Fatalf("ordinary link did not persist native endpoints: %+v / %+v", link, links.Items)
		}
		query := store.RecordQueryInput{Search: "Native identity", Sort: "title_asc", Limit: 1}
		var ids []string
		for range 3 {
			page, err := queryRecords(repo, ctx, admin, project.ID, query)
			must(t, err)
			if len(page.Items) != 1 {
				t.Fatalf("unexpected work item page: %+v", page)
			}
			ids, query.Cursor = append(ids, page.Items[0].ID), page.NextCursor
		}
		if !slices.Equal(ids, []string{child.ID, bug.ID, root.ID}) || query.Cursor != "" {
			t.Fatalf("native cursor changed query membership or ordering: %v", ids)
		}
		exported, err := exportRecords(repo, ctx, admin, project.ID, recordExportInput{RecordIDs: ids, Columns: []string{"__id"}})
		must(t, err)
		if exported.Count != len(ids) {
			t.Fatalf("native UUID array export returned %d records, want %d", exported.Count, len(ids))
		}

		var createdEventID, storedID, publicID, storedOwnerID, publicOwnerID string
		must(t, db.QueryRowContext(ctx, `SELECT event_id,payload#>>'{resource,id}',customer_payload#>>'{resource,id}',
			payload#>>'{data,ownerId}',customer_payload#>>'{data,ownerId}' FROM event_outbox
			WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.created')
			  AND customer_visible AND payload#>>'{resource,id}'=$3`,
			admin.TenantID, project.ID, child.ID).Scan(&createdEventID, &storedID, &publicID, &storedOwnerID, &publicOwnerID))
		if storedID != child.ID || publicID != child.ID || storedOwnerID != root.ID || publicOwnerID != root.ID {
			t.Fatal("private and customer outbox snapshots did not carry the same work item UUIDs")
		}
		var updatedEventID string
		must(t, db.QueryRowContext(ctx, `SELECT event_id FROM event_outbox
			WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.updated')
			AND payload#>>'{resource,id}'=$3 AND (payload#>>'{resource,revision}')::bigint=$4`,
			admin.TenantID, project.ID, root.ID, updated.Revision).Scan(&updatedEventID))
		page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), feed.ID, openplatformfixture.EventFeedQuery{})
		must(t, err)
		var created, changed, linked bool
		for _, event := range page.Items {
			if event.ID == createdEventID {
				created = event.Type == "work_item.created" && event.Resource.Type == "work_item" &&
					event.Resource.ID == child.ID && string(event.Data["ownerId"]) == `"`+root.ID+`"`
			}
			changed = changed || event.Type == "work_item.updated" && event.ID == updatedEventID && event.Resource.ID == root.ID && event.Resource.Revision == 0
			if event.Type == "work_item.linked" {
				var sourceID, targetID string
				must(t, json.Unmarshal(event.Data["sourceId"], &sourceID))
				must(t, json.Unmarshal(event.Data["targetId"], &targetID))
				linked = sourceID == root.ID && targetID == bug.ID
			}
		}
		if !created || !changed || !linked {
			t.Fatalf("missing customer events carrying native IDs: create=%t update=%t link=%t", created, changed, linked)
		}
	})
}
