package views_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/viewscontract"
	domainviews "ones.local/backend/internal/domain/views"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	platformschema "ones.local/backend/internal/platform/schema"
)

func openViewsTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable Views PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	mustViews(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	mustViews(t, err)
	schema := pgx.Identifier{"ones_views_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execViews(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated Views schema: %v", err)
		}
	})

	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	mustViews(t, platformschema.Migrate(ctx, db))
	return db
}

func mustViews(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execViews(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustViews(t, err)
}

type viewsWorld struct {
	tenantID  string
	spaceID   string
	projectID string
	groupID   string
	recordA   string
	recordB   string
	admin     viewscontract.Actor
	member    viewscontract.Actor
	titles    []string
	audits    []string
	events    []string
	service   *domainviews.Service
}

func seedViewsWorld(t *testing.T, db *sql.DB, prefix string) *viewsWorld {
	t.Helper()
	w := &viewsWorld{
		tenantID:  prefix + "-tenant",
		spaceID:   prefix + "-space",
		projectID: prefix + "-project",
		groupID:   prefix + "-group",
	}
	execViews(t, db, `INSERT INTO tenants (id,name, slug) VALUES ($1, $1, $1)`, w.tenantID)

	seedMember := func(memberID string) viewscontract.Actor {
		userID, err := platformid.NewString()
		mustViews(t, err)
		execViews(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
		execViews(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, w.tenantID, memberID, userID)
		sub, err := authz.NewMemberSubject(w.tenantID, memberID)
		mustViews(t, err)
		return viewscontract.Actor{Subject: sub, RequestID: prefix + "-req"}
	}
	w.admin = seedMember(prefix + "-admin")
	w.member = seedMember(prefix + "-member")

	execViews(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, w.tenantID, w.spaceID)
	execViews(t, db, `INSERT INTO space_members (tenant_id,space_id,member_id,role) VALUES ($1,$2,$3,'admin'),($1,$2,$4,'member')`,
		w.tenantID, w.spaceID, w.admin.MemberID(), w.member.MemberID())
	execViews(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, w.tenantID, w.projectID, w.spaceID)
	execViews(t, db, `INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition) VALUES ($1,$2,1,'{}','{}')`,
		w.tenantID, w.projectID)
	execViews(t, db, `UPDATE projects SET current_config_revision=1 WHERE (tenant_id,id)=($1,$2)`, w.tenantID, w.projectID)
	execViews(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,$3,'admin'),($1,$2,$4,'editor')`,
		w.tenantID, w.projectID, w.admin.MemberID(), w.member.MemberID())
	execViews(t, db, `INSERT INTO entity_types (tenant_id,project_id,id,key,name) VALUES ($1,$2,'task','task','Task')`, w.tenantID, w.projectID)
	execViews(t, db, `INSERT INTO project_record_flows (tenant_id,project_id,config_revision,type_id,flow_key,snapshot) VALUES ($1,$2,1,'task','default','{}')`, w.tenantID, w.projectID)
	execViews(t, db, `INSERT INTO tenant_permission_groups (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, w.tenantID, w.groupID, w.spaceID)
	execViews(t, db, `INSERT INTO tenant_permission_group_members (tenant_id,group_id,member_id) VALUES ($1,$2,$3)`, w.tenantID, w.groupID, w.member.MemberID())

	var err error
	w.recordA, err = platformid.NewString()
	mustViews(t, err)
	w.recordB, err = platformid.NewString()
	mustViews(t, err)
	for _, rec := range []struct{ id, title string }{{w.recordA, "Item A"}, {w.recordB, "Item B"}} {
		execViews(t, db, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,config_revision,flow_key)
			VALUES ($1,$2,$3,'task',$4,'todo',1,'default')`, w.tenantID, w.projectID, rec.id, rec.title)
	}

	viewRev := func(seed string) viewscontract.ProjectViewSettingsRevision {
		sum := sha256.Sum256([]byte(seed))
		return viewscontract.ProjectViewSettingsRevision(hex.EncodeToString(sum[:]))
	}
	panoRev := func(seed string) viewscontract.PanoramaSettingsRevision {
		sum := sha256.Sum256([]byte(seed))
		return viewscontract.PanoramaSettingsRevision(hex.EncodeToString(sum[:]))
	}

	collaborators := viewscontract.Collaborators{
		SpaceAudit: func(_ context.Context, _ *sql.Tx, ev definitioncontract.SpaceEvent) error {
			w.audits = append(w.audits, ev.SpaceID+":"+ev.Type+":"+ev.Resource.Type+":"+ev.Resource.ID)
			return nil
		},
		CatalogSearchTitle: viewscontract.CatalogSearchTitleWriterFunc(func(_ context.Context, _ *sql.Tx, tenantID, projectID, kind, entityID, title string) error {
			w.titles = append(w.titles, tenantID+":"+projectID+":"+kind+":"+entityID+":"+title)
			return nil
		}),
		ProjectEvents: viewscontract.ProjectEventWriterFunc(func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, projectID, eventType, resourceType, resourceID string, _ int64, _ any) error {
			w.events = append(w.events, projectID+":"+eventType+":"+resourceType+":"+resourceID)
			return nil
		}),
		SnapshotCalculator: viewscontract.SnapshotCalculatorFunc(func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, in viewscontract.MetricChartSnapshotRefreshInput) (viewscontract.SnapshotCalculation, error) {
			count := "2"
			return viewscontract.SnapshotCalculation{
				Scope: viewscontract.SnapshotScope{
					Ref:       in.Chart,
					ProjectID: w.projectID,
					SpaceID:   w.spaceID,
				},
				ChartRevision: in.ChartRevision,
				SourceScope:   "domain-test",
				QueryScope:    "count",
				Result: viewscontract.MetricChartSnapshotResult{
					Buckets: []viewscontract.PanoramaMetricBucket{{RowCount: 2, Values: map[string]*string{"count": &count}}},
					Display: viewscontract.MetricChartDisplay{Type: "table"},
				},
				ProofJSON: json.RawMessage(`{"projectIds":["` + w.projectID + `"],"fields":[],"records":[],"nodes":[]}`),
			}, nil
		}),
		ProjectViews: viewscontract.ProjectViewCollaborators{
			NormalizeView: func(in *viewscontract.ViewInput) error {
				if in.Visibility == "shared" && in.CriteriaAudience == "" {
					in.CriteriaAudience = "view_readers"
				}
				return nil
			},
			NormalizeStoredView: func(v *viewscontract.SavedView) {},
			PrepareCreate: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, _ string, _ string, input viewscontract.ViewInput, view *viewscontract.SavedView) (string, error) {
				raw, err := json.Marshal(input)
				return string(raw), err
			},
			PrepareUpdate: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, _ string, _ string, item viewscontract.SavedView, edit viewscontract.ProjectViewEditInput) (viewscontract.ProjectViewUpdatePlan, error) {
				candidate := item
				candidate.ViewInput = edit.ViewInput
				raw, err := json.Marshal(edit.ViewInput)
				return viewscontract.ProjectViewUpdatePlan{Candidate: candidate, Visible: candidate, SettingsJSON: string(raw)}, err
			},
			ProjectCommandMetadata: func(_ context.Context, _ *sql.Tx, actor viewscontract.Actor, projectID string, _ string, view *viewscontract.SavedView) error {
				view.CanEdit = true
				view.CanDelete = true
				view.CanManageAccess = true
				view.SettingsRevision = viewRev(view.ID + ":settings:" + view.Name)
				view.MembershipRevision = viewscontract.ProjectViewMembershipRevision(viewRev(view.ID + ":membership"))
				scope := strings.Join([]string{"project-view-lifecycle:v1", actor.TenantID(), projectID, actor.MemberID(), view.ID,
					"false", strconv.FormatInt(view.Revision, 10)}, "\x00")
				sum := sha256.Sum256([]byte(scope))
				view.LifecycleRevision = viewscontract.ProjectViewLifecycleRevision(hex.EncodeToString(sum[:]))
				return nil
			},
			CheckMembershipRevision: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, _ string, _ string, view viewscontract.SavedView, expected viewscontract.ProjectViewMembershipRevision) error {
				if expected != viewscontract.ProjectViewMembershipRevision(viewRev(view.ID+":membership")) {
					return errs.Conflict("stale_view_revision", "stale")
				}
				return nil
			},
			CheckFixedViewRecords: func(context.Context, *sql.Tx, viewscontract.Actor, string, string, string, []string, bool) error {
				return nil
			},
			AuthorizeCompleteWrite: func(context.Context, *sql.Tx, viewscontract.Actor, string) error { return nil },
			ValidateSharedRestore:  func(context.Context, *sql.Tx, viewscontract.Actor, string, viewscontract.SavedView) error { return nil },
		},
		PanoramaViews: viewscontract.PanoramaViewCollaborators{
			NormalizeCreate: func(in viewscontract.PanoramaViewInput) (viewscontract.PanoramaViewInput, error) {
				if in.Scope == "" {
					in.Scope = "condition"
				}
				if in.Sort == "" {
					in.Sort = "created_desc"
				}
				return in, nil
			},
			NormalizeEdit: func(in viewscontract.PanoramaViewEditInput) (viewscontract.PanoramaViewEditInput, error) {
				return in, nil
			},
			NormalizeWorkloadDefault: func(in *viewscontract.PanoramaWorkloadTimelineDefaults) (*viewscontract.PanoramaWorkloadTimelineDefaults, error) {
				return in, nil
			},
			ProjectDetail: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, view viewscontract.PanoramaView) (viewscontract.PanoramaView, error) {
				view.Revision = panoRev(view.ID + ":" + view.Name)
				view.CanEdit = true
				view.CanDelete = true
				view.CanManageAccess = true
				return view, nil
			},
			Summarize: func(view viewscontract.PanoramaView) viewscontract.PanoramaView { return view },
			LockWorkloadDefaultTeams: func(context.Context, *sql.Tx, viewscontract.Actor, string, *viewscontract.PanoramaWorkloadTimelineDefaults) (bool, error) {
				return true, nil
			},
			LockProjectsForWrite: func(context.Context, *sql.Tx, viewscontract.Actor, []viewscontract.PanoramaViewSource, []viewscontract.PanoramaViewSource) error {
				return nil
			},
			LockSourceGroupsForWrite: func(context.Context, *sql.Tx, viewscontract.Actor, []viewscontract.PanoramaViewSource, []viewscontract.PanoramaViewSource) error {
				return nil
			},
			VisibleSourcesBeforeLock: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, view viewscontract.PanoramaView) ([]viewscontract.PanoramaViewSource, error) {
				return view.Sources, nil
			},
			BindDefaults: func(context.Context, *sql.Tx, viewscontract.Actor, *viewscontract.PanoramaView, bool) error {
				return nil
			},
			ValidateSourcesForWrite: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.PanoramaViewInput) (map[string]string, error) {
				return map[string]string{}, nil
			},
			ApplySourceAndColumnEdit: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, stored, _ viewscontract.PanoramaView, edit viewscontract.PanoramaViewEditInput) (viewscontract.PanoramaView, error) {
				if edit.Name != nil {
					stored.Name = *edit.Name
				}
				return stored, nil
			},
			ReadableWorkloadDefaults: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.PanoramaView) (bool, error) {
				return true, nil
			},
			CheckViewRecords: func(context.Context, *sql.Tx, viewscontract.Actor, []viewscontract.PanoramaViewSource, map[string]string, []viewscontract.PanoramaViewRecordRef, bool) error {
				return nil
			},
		},
		Metrics: viewscontract.MetricsCollaborators{
			NormalizeMetricChart: func(in viewscontract.MetricChartInput) (viewscontract.MetricChart, error) {
				mode := in.UpdateMode
				if mode == "" {
					mode = "live"
				}
				q := in.Query
				d := in.Display
				return viewscontract.MetricChart{Name: strings.TrimSpace(in.Name), Query: &q, Display: &d, Available: true, UpdateMode: mode}, nil
			},
			NormalizeMetricQuery: func(in viewscontract.PanoramaMetricQueryInput) (viewscontract.PanoramaMetricQueryInput, error) {
				return in, nil
			},
			NormalizeBoardChartSource: func(in viewscontract.MetricBoardChartSource) (viewscontract.MetricBoardChartSource, error) {
				return in, nil
			},
			ProjectPanoramaChart: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.PanoramaView, *viewscontract.MetricChart, bool) (bool, error) {
				return false, nil
			},
			CapturePanoramaPublication: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.PanoramaView) (*viewscontract.PanoramaMetricSourcePublication, error) {
				return nil, nil
			},
			ValidatePanoramaMetricQuery: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.PanoramaView, *viewscontract.PanoramaMetricQueryInput) error {
				return nil
			},
			ProjectProjectViewChart: func(context.Context, *sql.Tx, viewscontract.Actor, string, viewscontract.SavedView, *viewscontract.MetricChart) error {
				return nil
			},
			ValidateProjectViewMetricQuery: func(context.Context, *sql.Tx, viewscontract.Actor, string, viewscontract.SavedView, *viewscontract.PanoramaMetricQueryInput) error {
				return nil
			},
			ProjectMetricBoardChart: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, _ viewscontract.MetricBoard, chart viewscontract.MetricChart) (viewscontract.MetricBoardChart, error) {
				var src *viewscontract.MetricBoardChartSource
				var layout json.RawMessage
				if chart.BoardSettings != nil {
					s := chart.BoardSettings.Source
					src = &s
					layout = chart.BoardSettings.Layout
				}
				return viewscontract.MetricBoardChart{MetricChart: chart, Source: src, Layout: layout}, nil
			},
			LockMetricBoardChartSourceProjects: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.MetricBoard, viewscontract.MetricBoardChartSource) (*viewscontract.PanoramaMetricSourcePublication, error) {
				return nil, nil
			},
			ValidateMetricBoardChartPlan: func(context.Context, *sql.Tx, viewscontract.Actor, viewscontract.MetricBoard, viewscontract.MetricBoardChartSource, *viewscontract.PanoramaMetricSourcePublication, *viewscontract.PanoramaMetricQueryInput) error {
				return nil
			},
		},
		RelatedViewSettings: viewscontract.RelatedViewSettingsCollaborators{
			NormalizeOperations: func(ops viewscontract.RecordRelatedViewOperations) (viewscontract.RecordRelatedViewOperations, error) {
				return ops, nil
			},
			AuthorizeRead: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, _, _, viewID string) (viewscontract.RelatedViewSettingsContext, error) {
				return viewscontract.RelatedViewSettingsContext{
					ViewID: viewID, FormID: "task-detail", ConfigRevision: 1, HasCollaboratorsPolicy: true, CanEdit: true,
					ValidateOperations: func(context.Context, viewscontract.RecordRelatedViewOperations) error { return nil },
				}, nil
			},
			AuthorizeWrite: func(_ context.Context, _ *sql.Tx, _ viewscontract.Actor, _, _, viewID string, expectedConfig int64, expectedForm string) (viewscontract.RelatedViewSettingsContext, error) {
				return viewscontract.RelatedViewSettingsContext{
					ViewID: viewID, FormID: expectedForm, ConfigRevision: expectedConfig, HasCollaboratorsPolicy: true, CanEdit: true,
					ValidateOperations: func(context.Context, viewscontract.RecordRelatedViewOperations) error { return nil },
				}, nil
			},
		},
	}

	w.service = domainviews.NewService(platformdb.NewTxManager(db), collaborators)
	return w
}

func TestSharedProjectViewCatalogClockRollsBackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewsTestDB(t)
	world := seedViewsWorld(t, db, "catalog-clock")
	writer := domainviews.Writer()
	const viewID = "catalog-view"

	readClock := func(query interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}) sql.NullTime {
		t.Helper()
		var changedAt sql.NullTime
		mustViews(t, query.QueryRowContext(ctx, `SELECT search_metadata_changed_at FROM project_views
			WHERE (tenant_id, project_id, id)=($1,$2,$3)`, world.tenantID, world.projectID, viewID).Scan(&changedAt))
		return changedAt
	}
	const initial = `{"name":"Catalog original","mode":"list","visibility":"shared","criteriaAudience":"view_readers"}`
	const settingsOnly = `{"name":"Catalog original","mode":"board","visibility":"shared","criteriaAudience":"view_readers"}`
	const renamed = `{"name":"Catalog renamed","mode":"board","visibility":"shared","criteriaAudience":"view_readers"}`
	tx, err := db.BeginTx(ctx, nil)
	mustViews(t, err)
	defer tx.Rollback()
	mustViews(t, writer.InsertSharedProjectView(ctx, tx, world.tenantID, world.projectID, viewID, world.admin.MemberID(), initial))
	mustViews(t, writer.UpdateSharedProjectView(ctx, tx, world.tenantID, world.projectID, viewID, settingsOnly, 2))
	if clock := readClock(tx); clock.Valid {
		t.Fatalf("settings-only update changed catalog clock to %v", clock.Time)
	}
	mustViews(t, tx.Commit())

	rename, err := db.BeginTx(ctx, nil)
	mustViews(t, err)
	defer rename.Rollback()
	mustViews(t, writer.UpdateSharedProjectView(ctx, rename, world.tenantID, world.projectID, viewID, renamed, 3))
	if clock := readClock(rename); !clock.Valid {
		t.Fatal("rename did not advance catalog clock inside transaction")
	}
	mustViews(t, rename.Rollback())
	if clock := readClock(db); clock.Valid {
		t.Fatalf("rolled-back rename left catalog clock %v", clock.Time)
	}
}

func TestViewsDomainEndToEndAndTwoWorldNonInterferenceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewsTestDB(t)
	worldA := seedViewsWorld(t, db, "alpha")
	worldB := seedViewsWorld(t, db, "beta")

	// 1. Writer() publication seam: project_type_detail_chart_ids & project_views.
	writer := domainviews.Writer()
	tx, err := db.BeginTx(ctx, nil)
	mustViews(t, err)
	detailID, err := platformid.NewString()
	mustViews(t, err)
	mustViews(t, writer.PersistProjectDetailMetricChartIDs(ctx, tx, worldA.tenantID, worldA.projectID, []viewscontract.DetailMetricChartIDEntry{
		{ID: detailID, TypeID: "task", ChartKey: "summary-count"},
	}))
	mustViews(t, writer.InsertSharedProjectView(ctx, tx, worldA.tenantID, worldA.projectID, "pub-view", worldA.admin.MemberID(), `{"name":"Published","mode":"list","visibility":"shared","criteriaAudience":"view_readers"}`))
	mustViews(t, writer.UpdateSharedProjectView(ctx, tx, worldA.tenantID, worldA.projectID, "pub-view", `{"name":"Published v2","mode":"list","visibility":"shared","criteriaAudience":"view_readers"}`, 2))
	_, err = writer.MarkProjectViewDeleted(ctx, tx, worldA.tenantID, worldA.projectID, "pub-view", worldA.admin.MemberID(), 2)
	mustViews(t, err)
	mustViews(t, tx.Commit())

	var persistedDetailID string
	mustViews(t, db.QueryRowContext(ctx, `SELECT id FROM project_type_detail_chart_ids WHERE (tenant_id,project_id,type_id,chart_key)=($1,$2,'task','summary-count')`,
		worldA.tenantID, worldA.projectID).Scan(&persistedDetailID))
	if persistedDetailID != detailID {
		t.Fatalf("detail chart ID = %q, want %q", persistedDetailID, detailID)
	}

	// 2. Project views: fixed membership, member/group access, recycle bin & restore.
	seed := []string{worldA.recordA}
	view, err := worldA.service.CreateView(ctx, worldA.admin, worldA.projectID, viewscontract.ViewInput{
		Name: "Fixed Delivery", Visibility: "shared", TypeID: "task", Mode: "list", Scope: "fixed",
		RecordIDs: &seed,
		Access: &viewscontract.ViewAccessSettings{
			Mode:        "restricted",
			Grants:      []viewscontract.ViewAccessGrant{{MemberID: worldA.member.MemberID(), Role: "collaborator"}},
			GroupGrants: []viewscontract.ViewAccessGroupGrant{{GroupID: worldA.groupID, Role: "viewer"}},
		},
	})
	mustViews(t, err)
	access, err := worldA.service.ProjectViewAccess(ctx, worldA.admin, worldA.projectID, view.ID)
	mustViews(t, err)
	if access.Mode != "restricted" || len(access.Grants) != 1 || len(access.GroupGrants) != 1 {
		t.Fatalf("unexpected project view access: %+v", access)
	}
	updatedAccess, err := worldA.service.UpdateProjectViewAccess(ctx, worldA.admin, worldA.projectID, view.ID, viewscontract.ViewAccessInput{
		ViewAccessSettings: viewscontract.ViewAccessSettings{Mode: "project"},
		Revision:           access.Revision,
	})
	mustViews(t, err)
	if updatedAccess.Mode != "project" || updatedAccess.Revision != access.Revision+1 {
		t.Fatalf("access update did not advance revision: %+v", updatedAccess)
	}
	view, err = worldA.service.UpdateFixedViewMembership(ctx, worldA.admin, worldA.projectID, view.ID, viewscontract.FixedViewMembershipInput{
		Revision:        view.MembershipRevision,
		AddRecordIDs:    []string{worldA.recordB},
		RemoveRecordIDs: []string{worldA.recordA},
	})
	mustViews(t, err)
	var fixedCount int
	mustViews(t, db.QueryRowContext(ctx, `SELECT count(*) FROM project_view_records WHERE (tenant_id,project_id,view_id)=($1,$2,$3)`,
		worldA.tenantID, worldA.projectID, view.ID).Scan(&fixedCount))
	if fixedCount != 1 {
		t.Fatalf("fixed membership row count = %d, want 1", fixedCount)
	}
	mustViews(t, worldA.service.DeleteView(ctx, worldA.admin, worldA.projectID, view.ID, view.LifecycleRevision))
	viewBin, err := worldA.service.ViewRecycleBin(ctx, worldA.admin, worldA.projectID, viewscontract.RecordPageQuery{})
	mustViews(t, err)
	if len(viewBin.Items) == 0 {
		t.Fatal("expected deleted view in recycle bin")
	}
	var targetBin viewscontract.ViewRecycleBinEntry
	for _, item := range viewBin.Items {
		if item.ID == view.ID {
			targetBin = item
		}
	}
	if targetBin.ID != view.ID {
		t.Fatalf("deleted view %q missing from recycle bin: %+v", view.ID, viewBin.Items)
	}
	_, err = worldA.service.RestoreViewFromRecycleBin(ctx, worldA.admin, worldA.projectID, view.ID, targetBin.Revision)
	mustViews(t, err)

	// 3. Panorama views: fixed membership, access grants, pins, navigation, recycle bin & restore.
	panoSeed := []viewscontract.PanoramaViewRecordRef{{ProjectID: worldA.projectID, RecordID: worldA.recordA}}
	pano, err := worldA.service.CreatePanoramaView(ctx, worldA.admin, viewscontract.PanoramaViewInput{
		Name: "Space Portfolio", SpaceID: worldA.spaceID, Visibility: "shared", Scope: "fixed",
		Sources:                  []viewscontract.PanoramaViewSource{{ProjectID: worldA.projectID, TypeID: "task"}},
		Records:                  &panoSeed,
		WorkloadTimelineDefaults: &viewscontract.PanoramaWorkloadTimelineDefaults{},
		Access: &viewscontract.ViewAccessSettings{
			Mode:        "restricted",
			Grants:      []viewscontract.ViewAccessGrant{{MemberID: worldA.member.MemberID(), Role: "collaborator"}},
			GroupGrants: []viewscontract.ViewAccessGroupGrant{{GroupID: worldA.groupID, Role: "viewer"}},
		},
	})
	mustViews(t, err)
	pano, err = worldA.service.UpdatePanoramaViewMembership(ctx, worldA.admin, pano.ID, viewscontract.PanoramaViewMembershipInput{
		Revision:      pano.Revision,
		AddRecords:    []viewscontract.PanoramaViewRecordRef{{ProjectID: worldA.projectID, RecordID: worldA.recordB}},
		RemoveRecords: []viewscontract.PanoramaViewRecordRef{{ProjectID: worldA.projectID, RecordID: worldA.recordA}},
	})
	mustViews(t, err)
	pin, err := worldA.service.PinPanoramaWorkloadView(ctx, worldA.admin, pano.ID)
	mustViews(t, err)
	pins, err := worldA.service.PanoramaWorkloadViewPins(ctx, worldA.admin, worldA.spaceID)
	mustViews(t, err)
	if len(pins) != 1 || pins[0].ViewID != pin.ViewID {
		t.Fatalf("unexpected workload pins: %+v", pins)
	}
	mustViews(t, worldA.service.UnpinPanoramaWorkloadView(ctx, worldA.admin, pano.ID))
	panoAccess, err := worldA.service.PanoramaViewAccess(ctx, worldA.admin, pano.ID)
	mustViews(t, err)
	if panoAccess.Mode != "restricted" || len(panoAccess.Grants) != 1 || len(panoAccess.GroupGrants) != 1 {
		t.Fatalf("unexpected panorama access: %+v", panoAccess)
	}
	_, err = worldA.service.UpdatePanoramaViewAccess(ctx, worldA.admin, pano.ID, viewscontract.PanoramaViewAccessInput{
		ViewAccessSettings: viewscontract.ViewAccessSettings{Mode: "space"},
		Revision:           panoAccess.Revision,
	})
	mustViews(t, err)
	pano, err = worldA.service.PanoramaView(ctx, worldA.admin, pano.ID)
	mustViews(t, err)
	pub, err := worldA.service.SetPanoramaWorkloadNavigation(ctx, worldA.admin, pano.ID, viewscontract.PanoramaWorkloadNavigationPublication{
		Revision: pano.Revision, Published: true,
	})
	mustViews(t, err)
	if !pub.Published {
		t.Fatalf("expected published workload navigation: %+v", pub)
	}
	pano, err = worldA.service.PanoramaView(ctx, worldA.admin, pano.ID)
	mustViews(t, err)
	mustViews(t, worldA.service.DeletePanoramaView(ctx, worldA.admin, pano.ID, pano.Revision))
	panoBin, err := worldA.service.PanoramaViewRecycleBin(ctx, worldA.admin, worldA.spaceID, viewscontract.RecordPageQuery{})
	mustViews(t, err)
	if len(panoBin.Items) != 1 || panoBin.Items[0].ID != pano.ID {
		t.Fatalf("unexpected panorama recycle bin: %+v", panoBin)
	}
	_, err = worldA.service.RestorePanoramaViewFromRecycleBin(ctx, worldA.admin, worldA.spaceID, pano.ID, panoBin.Items[0].Revision)
	mustViews(t, err)

	// 4. Metric boards, board/view charts & snapshot refresh (12-snapshot retention).
	board, err := worldA.service.CreateMetricBoard(ctx, worldA.admin, viewscontract.MetricBoardScope{SpaceID: worldA.spaceID}, viewscontract.MetricBoardInput{
		Name: "Space KPI",
		Access: &viewscontract.ViewAccessSettings{
			Mode:        "restricted",
			Grants:      []viewscontract.ViewAccessGrant{{MemberID: worldA.member.MemberID(), Role: "collaborator"}},
			GroupGrants: []viewscontract.ViewAccessGroupGrant{{GroupID: worldA.groupID, Role: "viewer"}},
		},
	})
	mustViews(t, err)
	boardChart, err := worldA.service.CreateMetricBoardChart(ctx, worldA.admin, board.ID, viewscontract.MetricBoardChartInput{
		MetricChartInput: viewscontract.MetricChartInput{
			Name: "Task Count", UpdateMode: "snapshot",
			Query:   viewscontract.PanoramaMetricQueryInput{Measures: []viewscontract.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
			Display: viewscontract.MetricChartDisplay{Type: "table"},
		},
		Source: viewscontract.MetricBoardChartSource{Kind: "project", ProjectID: worldA.projectID},
	})
	mustViews(t, err)
	ref := viewscontract.MetricChartRef{Kind: "metric_board", ChartID: boardChart.ID, BoardID: board.ID}
	for range 13 {
		snap, err := worldA.service.RefreshMetricChartSnapshot(ctx, worldA.admin, viewscontract.MetricChartSnapshotRefreshInput{
			Chart: ref, ChartRevision: boardChart.Revision,
		})
		mustViews(t, err)
		if !snap.Available || snap.Result == nil {
			t.Fatalf("snapshot missing result: %+v", snap)
		}
	}
	var snapCount int
	mustViews(t, db.QueryRowContext(ctx, `SELECT count(*) FROM metric_chart_snapshots WHERE tenant_id=$1`, worldA.tenantID).Scan(&snapCount))
	if snapCount != 12 {
		t.Fatalf("snapshot retention count = %d, want 12", snapCount)
	}

	// 5. Record related view settings: save, stale revision, reset.
	savedRel, err := worldA.service.PutRecordRelatedViewSettings(ctx, worldA.admin, worldA.projectID, worldA.recordA, "deps", viewscontract.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: 1, ExpectedFormID: "task-detail", ExpectedRevision: 0,
		Operations: &viewscontract.RecordRelatedViewOperations{SortColumnID: "title", SortDirection: "desc"},
	})
	mustViews(t, err)
	if savedRel.Revision != 1 || savedRel.Operations == nil || savedRel.Operations.SortColumnID != "title" {
		t.Fatalf("unexpected saved related view settings: %+v", savedRel)
	}
	_, err = worldA.service.PutRecordRelatedViewSettings(ctx, worldA.admin, worldA.projectID, worldA.recordA, "deps", viewscontract.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: 1, ExpectedFormID: "task-detail", ExpectedRevision: 0, ResetToDefaults: true,
	})
	if !errs.HasCode(err, "stale_related_view_settings") {
		t.Fatalf("stale related view settings returned %v", err)
	}
	resetRel, err := worldA.service.PutRecordRelatedViewSettings(ctx, worldA.admin, worldA.projectID, worldA.recordA, "deps", viewscontract.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: 1, ExpectedFormID: "task-detail", ExpectedRevision: savedRel.Revision, ResetToDefaults: true,
	})
	mustViews(t, err)
	if resetRel.Revision != 2 || resetRel.Operations != nil {
		t.Fatalf("reset related view settings failed: %+v", resetRel)
	}

	// 6. Two-world non-interference: World B cannot see or mutate World A's views/boards/panoramas.
	if _, err := worldB.service.PanoramaView(ctx, worldB.admin, pano.ID); !errs.HasCode(err, "panorama_view_not_found") {
		t.Fatalf("world B accessed world A panorama: %v", err)
	}
	if _, err := worldB.service.MetricBoard(ctx, worldB.admin, board.ID); !errs.HasCode(err, "metric_board_not_found") {
		t.Fatalf("world B accessed world A metric board: %v", err)
	}
	if _, err := worldB.service.ProjectViewAccess(ctx, worldB.admin, worldA.projectID, view.ID); !errs.HasCode(err, "project_not_found") {
		t.Fatalf("world B accessed world A project view: %v", err)
	}
	boardsB, err := worldB.service.MetricBoards(ctx, worldB.admin, viewscontract.MetricBoardScope{SpaceID: worldB.spaceID})
	mustViews(t, err)
	if len(boardsB) != 0 {
		t.Fatalf("world B saw boards from world A: %+v", boardsB)
	}
	if len(worldA.titles) == 0 || len(worldA.audits) == 0 || len(worldA.events) == 0 {
		t.Fatalf("expected catalog titles (%d), space audits (%d), and project events (%d) to be recorded",
			len(worldA.titles), len(worldA.audits), len(worldA.events))
	}
}
