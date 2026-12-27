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

	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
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
	admin     viewsmodel.Actor
	member    viewsmodel.Actor
	titles    []string
	audits    []string
	events    []string
	service   *viewsdata.Service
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

	seedMember := func(memberID string) viewsmodel.Actor {
		userID, err := platformid.NewString()
		mustViews(t, err)
		execViews(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
		execViews(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, w.tenantID, memberID, userID)
		sub, err := authz.NewMemberSubject(w.tenantID, memberID)
		mustViews(t, err)
		return viewsmodel.Actor{Subject: sub, RequestID: prefix + "-req"}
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
	execViews(t, db, `INSERT INTO project_record_flows (tenant_id,project_id,config_revision,type_id,flow_key,snapshot) VALUES ($1,$2,1,'task','','{}')`, w.tenantID, w.projectID)
	execViews(t, db, `INSERT INTO tenant_permission_groups (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, w.tenantID, w.groupID, w.spaceID)
	execViews(t, db, `INSERT INTO tenant_permission_group_members (tenant_id,group_id,member_id) VALUES ($1,$2,$3)`, w.tenantID, w.groupID, w.member.MemberID())

	var err error
	w.recordA, err = platformid.NewString()
	mustViews(t, err)
	w.recordB, err = platformid.NewString()
	mustViews(t, err)
	for _, rec := range []struct{ id, title string }{{w.recordA, "Item A"}, {w.recordB, "Item B"}} {
		execViews(t, db, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,config_revision,flow_key)
			VALUES ($1,$2,$3,'task',$4,'todo',1,'')`, w.tenantID, w.projectID, rec.id, rec.title)
	}

	viewRev := func(seed string) viewsmodel.ProjectViewSettingsRevision {
		sum := sha256.Sum256([]byte(seed))
		return viewsmodel.ProjectViewSettingsRevision(hex.EncodeToString(sum[:]))
	}
	panoRev := func(seed string) viewsmodel.PanoramaSettingsRevision {
		sum := sha256.Sum256([]byte(seed))
		return viewsmodel.PanoramaSettingsRevision(hex.EncodeToString(sum[:]))
	}

	collaborators := viewstx.Collaborators{
		SpaceAudit: func(_ context.Context, _ *sql.Tx, ev definitionmodel.SpaceEvent) error {
			w.audits = append(w.audits, ev.SpaceID+":"+ev.Type+":"+ev.Resource.Type+":"+ev.Resource.ID)
			return nil
		},
		CatalogSearchTitle: viewstx.CatalogSearchTitleWriterFunc(func(_ context.Context, _ *sql.Tx, tenantID, projectID, kind, entityID, title string) error {
			w.titles = append(w.titles, tenantID+":"+projectID+":"+kind+":"+entityID+":"+title)
			return nil
		}),
		ProjectEvents: viewstx.ProjectEventWriterFunc(func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, projectID, eventType, resourceType, resourceID string, _ int64, _ any) error {
			w.events = append(w.events, projectID+":"+eventType+":"+resourceType+":"+resourceID)
			return nil
		}),
		SnapshotCalculator: viewstx.SnapshotCalculatorFunc(func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, in viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.SnapshotCalculation, error) {
			count := "2"
			return viewsmodel.SnapshotCalculation{
				Scope: viewsmodel.SnapshotScope{
					Ref:       in.Chart,
					ProjectID: w.projectID,
					SpaceID:   w.spaceID,
				},
				ChartRevision: in.ChartRevision,
				SourceScope:   "domain-test",
				QueryScope:    "count",
				Result: viewsmodel.MetricChartSnapshotResult{
					Buckets: []viewsmodel.PanoramaMetricBucket{{Keys: []*string{}, RowCount: 2, Values: map[string]*string{"count": &count}}},
					Display: viewsmodel.MetricChartDisplay{Type: "table"},
				},
				ProofJSON: json.RawMessage(`{"projectIds":["` + w.projectID + `"],"fields":[],"keys":[],"records":[],"nodes":[]}`),
			}, nil
		}),
		ProjectViews: viewstx.ProjectViewCollaborators{
			NormalizeView: func(in *viewsmodel.ViewInput) error {
				if in.Scope == "" {
					in.Scope = "condition"
				}
				if in.Visibility == "shared" && in.CriteriaAudience == "" {
					in.CriteriaAudience = "view_readers"
				}
				return nil
			},
			NormalizeStoredView: func(v *viewsmodel.SavedView) {},
			PrepareCreate: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, _ string, _ string, input viewsmodel.ViewInput, view *viewsmodel.SavedView) (string, error) {
				raw, err := json.Marshal(input)
				return string(raw), err
			},
			PrepareUpdate: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, _ string, _ string, item viewsmodel.SavedView, edit viewsmodel.ProjectViewEditInput) (viewsmodel.ProjectViewUpdatePlan, error) {
				candidate := item
				candidate.ViewInput = edit.ViewInput
				raw, err := json.Marshal(edit.ViewInput)
				return viewsmodel.ProjectViewUpdatePlan{Candidate: candidate, Visible: candidate, SettingsJSON: string(raw)}, err
			},
			ProjectCommandMetadata: func(_ context.Context, _ *sql.Tx, actor viewsmodel.Actor, projectID string, _ string, view *viewsmodel.SavedView) error {
				view.CanEdit = true
				view.CanDelete = true
				view.CanManageAccess = true
				view.SettingsRevision = viewRev(view.ID + ":settings:" + view.Name)
				view.MembershipRevision = viewsmodel.ProjectViewMembershipRevision(viewRev(view.ID + ":membership"))
				scope := strings.Join([]string{"project-view-lifecycle:v1", actor.TenantID(), projectID, actor.MemberID(), view.ID,
					"false", strconv.FormatInt(view.Revision, 10)}, "\x00")
				sum := sha256.Sum256([]byte(scope))
				view.LifecycleRevision = viewsmodel.ProjectViewLifecycleRevision(hex.EncodeToString(sum[:]))
				return nil
			},
			CheckMembershipRevision: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, _ string, _ string, view viewsmodel.SavedView, expected viewsmodel.ProjectViewMembershipRevision) error {
				if expected != viewsmodel.ProjectViewMembershipRevision(viewRev(view.ID+":membership")) {
					return errs.Conflict("stale_view_revision", "stale")
				}
				return nil
			},
			CheckFixedViewRecords: func(context.Context, *sql.Tx, viewsmodel.Actor, string, string, string, []string, bool) error {
				return nil
			},
			AuthorizeCompleteWrite: func(context.Context, *sql.Tx, viewsmodel.Actor, string) error { return nil },
			ValidateSharedRestore:  func(context.Context, *sql.Tx, viewsmodel.Actor, string, viewsmodel.SavedView) error { return nil },
		},
		PanoramaViews: viewstx.PanoramaViewCollaborators{
			NormalizeCreate: func(in viewsmodel.PanoramaViewInput) (viewsmodel.PanoramaViewInput, error) {
				if in.Scope == "" {
					in.Scope = "condition"
				}
				if in.Sort == "" {
					in.Sort = "created_desc"
				}
				return in, nil
			},
			NormalizeEdit: func(in viewsmodel.PanoramaViewEditInput) (viewsmodel.PanoramaViewEditInput, error) { return in, nil },
			NormalizeWorkloadDefault: func(in *viewsmodel.PanoramaWorkloadTimelineDefaults) (*viewsmodel.PanoramaWorkloadTimelineDefaults, error) {
				return in, nil
			},
			ProjectDetail: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, view viewsmodel.PanoramaView) (viewsmodel.PanoramaView, error) {
				view.Revision = panoRev(view.ID + ":" + view.Name)
				view.CanEdit = true
				view.CanDelete = true
				view.CanManageAccess = true
				return view, nil
			},
			Summarize: func(view viewsmodel.PanoramaView) viewsmodel.PanoramaView { return view },
			LockWorkloadDefaultTeams: func(context.Context, *sql.Tx, viewsmodel.Actor, string, *viewsmodel.PanoramaWorkloadTimelineDefaults) (bool, error) {
				return true, nil
			},
			LockProjectsForWrite: func(context.Context, *sql.Tx, viewsmodel.Actor, []viewsmodel.PanoramaViewSource, []viewsmodel.PanoramaViewSource) error {
				return nil
			},
			LockSourceGroupsForWrite: func(context.Context, *sql.Tx, viewsmodel.Actor, []viewsmodel.PanoramaViewSource, []viewsmodel.PanoramaViewSource) error {
				return nil
			},
			VisibleSourcesBeforeLock: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, view viewsmodel.PanoramaView) ([]viewsmodel.PanoramaViewSource, error) {
				return view.Sources, nil
			},
			BindDefaults: func(context.Context, *sql.Tx, viewsmodel.Actor, *viewsmodel.PanoramaView, bool) error { return nil },
			ValidateSourcesForWrite: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.PanoramaViewInput) (map[string]string, error) {
				return map[string]string{}, nil
			},
			ApplySourceAndColumnEdit: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, stored, _ viewsmodel.PanoramaView, edit viewsmodel.PanoramaViewEditInput) (viewsmodel.PanoramaView, error) {
				if edit.Name != nil {
					stored.Name = *edit.Name
				}
				return stored, nil
			},
			ReadableWorkloadDefaults: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.PanoramaView) (bool, error) {
				return true, nil
			},
			CheckViewRecords: func(context.Context, *sql.Tx, viewsmodel.Actor, []viewsmodel.PanoramaViewSource, map[string]string, []viewsmodel.PanoramaViewRecordRef, bool) error {
				return nil
			},
		},
		Metrics: viewstx.MetricsCollaborators{
			NormalizeMetricChart: func(in viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error) {
				mode := in.UpdateMode
				if mode == "" {
					mode = "live"
				}
				q := in.Query
				d := in.Display
				return viewsmodel.MetricChart{Name: strings.TrimSpace(in.Name), Query: &q, Display: &d, Available: true, UpdateMode: mode}, nil
			},
			NormalizeMetricQuery: func(in viewsmodel.PanoramaMetricQueryInput) (viewsmodel.PanoramaMetricQueryInput, error) {
				return in, nil
			},
			NormalizeBoardChartSource: func(in viewsmodel.MetricBoardChartSource) (viewsmodel.MetricBoardChartSource, error) {
				return in, nil
			},
			ProjectPanoramaChart: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.PanoramaView, *viewsmodel.MetricChart, bool) (bool, error) {
				return false, nil
			},
			CapturePanoramaPublication: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.PanoramaView) (*viewsmodel.PanoramaMetricSourcePublication, error) {
				return nil, nil
			},
			ValidatePanoramaMetricQuery: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.PanoramaView, *viewsmodel.PanoramaMetricQueryInput) error {
				return nil
			},
			ProjectProjectViewChart: func(context.Context, *sql.Tx, viewsmodel.Actor, string, viewsmodel.SavedView, *viewsmodel.MetricChart) error {
				return nil
			},
			ValidateProjectViewMetricQuery: func(context.Context, *sql.Tx, viewsmodel.Actor, string, viewsmodel.SavedView, *viewsmodel.PanoramaMetricQueryInput) error {
				return nil
			},
			ProjectMetricBoardChart: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, _ viewsmodel.MetricBoard, chart viewsmodel.MetricChart) (viewsmodel.MetricBoardChart, error) {
				var src *viewsmodel.MetricBoardChartSource
				var layout json.RawMessage
				if chart.BoardSettings != nil {
					s := chart.BoardSettings.Source
					src = &s
					layout = chart.BoardSettings.Layout
				}
				return viewsmodel.MetricBoardChart{MetricChart: chart, Source: src, Layout: layout}, nil
			},
			LockMetricBoardChartSourceProjects: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.MetricBoard, viewsmodel.MetricBoardChartSource) (*viewsmodel.PanoramaMetricSourcePublication, error) {
				return nil, nil
			},
			ValidateMetricBoardChartPlan: func(context.Context, *sql.Tx, viewsmodel.Actor, viewsmodel.MetricBoard, viewsmodel.MetricBoardChartSource, *viewsmodel.PanoramaMetricSourcePublication, *viewsmodel.PanoramaMetricQueryInput) error {
				return nil
			},
		},
		RelatedViewSettings: viewstx.RelatedViewSettingsCollaborators{
			NormalizeOperations: func(ops viewsmodel.RecordRelatedViewOperations) (viewsmodel.RecordRelatedViewOperations, error) {
				return ops, nil
			},
			AuthorizeRead: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, _, _, viewID string) (viewsmodel.RelatedViewSettingsContext, error) {
				return viewsmodel.RelatedViewSettingsContext{
					ViewID: viewID, FormID: "task-detail", ConfigRevision: 1, HasCollaboratorsPolicy: true, CanEdit: true,
					ValidateOperations: func(context.Context, viewsmodel.RecordRelatedViewOperations) error { return nil },
				}, nil
			},
			AuthorizeWrite: func(_ context.Context, _ *sql.Tx, _ viewsmodel.Actor, _, _, viewID string, expectedConfig int64, expectedForm string) (viewsmodel.RelatedViewSettingsContext, error) {
				return viewsmodel.RelatedViewSettingsContext{
					ViewID: viewID, FormID: expectedForm, ConfigRevision: expectedConfig, HasCollaboratorsPolicy: true, CanEdit: true,
					ValidateOperations: func(context.Context, viewsmodel.RecordRelatedViewOperations) error { return nil },
				}, nil
			},
		},
	}

	w.service = viewsdata.NewService(platformdb.NewTxManager(db), collaborators)
	return w
}

func TestSharedProjectViewCatalogClockRollsBackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewsTestDB(t)
	world := seedViewsWorld(t, db, "catalog-clock")
	writer := viewsdata.Writer()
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
	const initial = `{"name":"Catalog original","mode":"list","visibility":"shared","scope":"condition","criteriaAudience":"view_readers"}`
	const settingsOnly = `{"name":"Catalog original","mode":"board","visibility":"shared","scope":"condition","criteriaAudience":"view_readers"}`
	const renamed = `{"name":"Catalog renamed","mode":"board","visibility":"shared","scope":"condition","criteriaAudience":"view_readers"}`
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
	writer := viewsdata.Writer()
	tx, err := db.BeginTx(ctx, nil)
	mustViews(t, err)
	detailID, err := platformid.NewString()
	mustViews(t, err)
	mustViews(t, writer.PersistProjectDetailMetricChartIDs(ctx, tx, worldA.tenantID, worldA.projectID, []viewsmodel.DetailMetricChartIDEntry{
		{ID: detailID, TypeID: "task", ChartKey: "summary-count"},
	}))
	mustViews(t, writer.InsertSharedProjectView(ctx, tx, worldA.tenantID, worldA.projectID, "pub-view", worldA.admin.MemberID(), `{"name":"Published","mode":"list","visibility":"shared","scope":"condition","criteriaAudience":"view_readers"}`))
	mustViews(t, writer.UpdateSharedProjectView(ctx, tx, worldA.tenantID, worldA.projectID, "pub-view", `{"name":"Published v2","mode":"list","visibility":"shared","scope":"condition","criteriaAudience":"view_readers"}`, 2))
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
	view, err := worldA.service.CreateView(ctx, worldA.admin, worldA.projectID, viewsmodel.ViewInput{
		Name: "Fixed Delivery", Visibility: "shared", TypeID: "task", Mode: "list", Scope: "fixed",
		RecordIDs: &seed,
		Access: &viewsmodel.ViewAccessSettings{
			Mode:        "restricted",
			Grants:      []viewsmodel.ViewAccessGrant{{MemberID: worldA.member.MemberID(), Role: "collaborator"}},
			GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: worldA.groupID, Role: "viewer"}},
		},
	})
	mustViews(t, err)
	access, err := worldA.service.ProjectViewAccess(ctx, worldA.admin, worldA.projectID, view.ID)
	mustViews(t, err)
	if access.Mode != "restricted" || len(access.Grants) != 1 || len(access.GroupGrants) != 1 {
		t.Fatalf("unexpected project view access: %+v", access)
	}
	updatedAccess, err := worldA.service.UpdateProjectViewAccess(ctx, worldA.admin, worldA.projectID, view.ID, viewsmodel.ViewAccessInput{
		ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "project"},
		Revision:           access.Revision,
	})
	mustViews(t, err)
	if updatedAccess.Mode != "project" || updatedAccess.Revision != access.Revision+1 {
		t.Fatalf("access update did not advance revision: %+v", updatedAccess)
	}
	view, err = worldA.service.UpdateFixedViewMembership(ctx, worldA.admin, worldA.projectID, view.ID, viewsmodel.FixedViewMembershipInput{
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
	viewBin, err := worldA.service.ViewRecycleBin(ctx, worldA.admin, worldA.projectID, viewsmodel.RecordPageQuery{})
	mustViews(t, err)
	if len(viewBin.Items) == 0 {
		t.Fatal("expected deleted view in recycle bin")
	}
	var targetBin viewsmodel.ViewRecycleBinEntry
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
	panoSeed := []viewsmodel.PanoramaViewRecordRef{{ProjectID: worldA.projectID, RecordID: worldA.recordA}}
	pano, err := worldA.service.CreatePanoramaView(ctx, worldA.admin, viewsmodel.PanoramaViewInput{
		Name: "Space Portfolio", SpaceID: worldA.spaceID, Visibility: "shared", Scope: "fixed",
		Sources:                  []viewsmodel.PanoramaViewSource{{ProjectID: worldA.projectID, TypeID: "task"}},
		Records:                  &panoSeed,
		WorkloadTimelineDefaults: &viewsmodel.PanoramaWorkloadTimelineDefaults{},
		Access: &viewsmodel.ViewAccessSettings{
			Mode:        "restricted",
			Grants:      []viewsmodel.ViewAccessGrant{{MemberID: worldA.member.MemberID(), Role: "collaborator"}},
			GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: worldA.groupID, Role: "viewer"}},
		},
	})
	mustViews(t, err)
	pano, err = worldA.service.UpdatePanoramaViewMembership(ctx, worldA.admin, pano.ID, viewsmodel.PanoramaViewMembershipInput{
		Revision:      pano.Revision,
		AddRecords:    []viewsmodel.PanoramaViewRecordRef{{ProjectID: worldA.projectID, RecordID: worldA.recordB}},
		RemoveRecords: []viewsmodel.PanoramaViewRecordRef{{ProjectID: worldA.projectID, RecordID: worldA.recordA}},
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
	_, err = worldA.service.UpdatePanoramaViewAccess(ctx, worldA.admin, pano.ID, viewsmodel.PanoramaViewAccessInput{
		ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "space"},
		Revision:           panoAccess.Revision,
	})
	mustViews(t, err)
	pano, err = worldA.service.PanoramaView(ctx, worldA.admin, pano.ID)
	mustViews(t, err)
	pub, err := worldA.service.SetPanoramaWorkloadNavigation(ctx, worldA.admin, pano.ID, viewsmodel.PanoramaWorkloadNavigationPublication{
		Revision: pano.Revision, Published: true,
	})
	mustViews(t, err)
	if !pub.Published {
		t.Fatalf("expected published workload navigation: %+v", pub)
	}
	pano, err = worldA.service.PanoramaView(ctx, worldA.admin, pano.ID)
	mustViews(t, err)
	mustViews(t, worldA.service.DeletePanoramaView(ctx, worldA.admin, pano.ID, pano.Revision))
	panoBin, err := worldA.service.PanoramaViewRecycleBin(ctx, worldA.admin, worldA.spaceID, viewsmodel.RecordPageQuery{})
	mustViews(t, err)
	if len(panoBin.Items) != 1 || panoBin.Items[0].ID != pano.ID {
		t.Fatalf("unexpected panorama recycle bin: %+v", panoBin)
	}
	_, err = worldA.service.RestorePanoramaViewFromRecycleBin(ctx, worldA.admin, worldA.spaceID, pano.ID, panoBin.Items[0].Revision)
	mustViews(t, err)

	// 4. Metric boards, board/view charts & snapshot refresh (12-snapshot retention).
	board, err := worldA.service.CreateMetricBoard(ctx, worldA.admin, viewsmodel.MetricBoardScope{SpaceID: worldA.spaceID}, viewsmodel.MetricBoardInput{
		Name: "Space KPI",
		Access: &viewsmodel.ViewAccessSettings{
			Mode:        "restricted",
			Grants:      []viewsmodel.ViewAccessGrant{{MemberID: worldA.member.MemberID(), Role: "collaborator"}},
			GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: worldA.groupID, Role: "viewer"}},
		},
	})
	mustViews(t, err)
	boardChart, err := worldA.service.CreateMetricBoardChart(ctx, worldA.admin, board.ID, viewsmodel.MetricBoardChartInput{
		MetricChartInput: viewsmodel.MetricChartInput{
			Name: "Task Count", UpdateMode: "snapshot",
			Query:   viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
			Display: viewsmodel.MetricChartDisplay{Type: "table"},
		},
		Source: viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: worldA.projectID},
	})
	mustViews(t, err)
	ref := viewsmodel.MetricChartRef{Kind: "metric_board", ChartID: boardChart.ID, BoardID: board.ID}
	for range 13 {
		snap, err := worldA.service.RefreshMetricChartSnapshot(ctx, worldA.admin, viewsmodel.MetricChartSnapshotRefreshInput{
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
	savedRel, err := worldA.service.PutRecordRelatedViewSettings(ctx, worldA.admin, worldA.projectID, worldA.recordA, "deps", viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: 1, ExpectedFormID: "task-detail", ExpectedRevision: 0,
		Operations: &viewsmodel.RecordRelatedViewOperations{SortColumnID: "title", SortDirection: "desc"},
	})
	mustViews(t, err)
	if savedRel.Revision != 1 || savedRel.Operations == nil || savedRel.Operations.SortColumnID != "title" {
		t.Fatalf("unexpected saved related view settings: %+v", savedRel)
	}
	_, err = worldA.service.PutRecordRelatedViewSettings(ctx, worldA.admin, worldA.projectID, worldA.recordA, "deps", viewsmodel.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: 1, ExpectedFormID: "task-detail", ExpectedRevision: 0, ResetToDefaults: true,
	})
	if !errs.HasCode(err, "stale_related_view_settings") {
		t.Fatalf("stale related view settings returned %v", err)
	}
	resetRel, err := worldA.service.PutRecordRelatedViewSettings(ctx, worldA.admin, worldA.projectID, worldA.recordA, "deps", viewsmodel.RecordRelatedViewSettingsInput{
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
	boardsB, err := worldB.service.MetricBoards(ctx, worldB.admin, viewsmodel.MetricBoardScope{SpaceID: worldB.spaceID})
	mustViews(t, err)
	if len(boardsB) != 0 {
		t.Fatalf("world B saw boards from world A: %+v", boardsB)
	}
	if len(worldA.titles) == 0 || len(worldA.audits) == 0 || len(worldA.events) == 0 {
		t.Fatalf("expected catalog titles (%d), space audits (%d), and project events (%d) to be recorded",
			len(worldA.titles), len(worldA.audits), len(worldA.events))
	}
}
