package bench

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

const (
	benchTreeID            = "bench-delivery-hierarchy"
	benchTreeRelationID    = "bench-iteration-children"
	benchTreeViewID        = "bench-tree-view"
	benchScheduleViewID    = "bench-timeline-view"
	benchScheduleStartDate = "2026-06-08"
	benchScheduleEndDate   = "2026-07-19"
)

type benchTreeShape struct {
	roots, normalChildren, wideChildren, rootPage, childPage int
}

func (shape benchTreeShape) childCount() int {
	return (shape.roots-1)*shape.normalChildren + shape.wideChildren
}

func (m Manifest) treeShape() benchTreeShape {
	switch m.ScaleName {
	case tinyTestScale.Name:
		return benchTreeShape{roots: 3, normalChildren: 2, wideChildren: 6, rootPage: 2, childPage: 4}
	case ScaleM10.Name:
		// Keep the wide-parent continuation in every tenant. The hot tenant
		// takes the seven remaining pairs of children from M's shared budget.
		shape := benchTreeShape{roots: 21, normalChildren: 2, wideChildren: 80, rootPage: 20, childPage: 50}
		if m.TenantSlug == tenantSlug(m.ScaleName, m.Seed, 0, ScaleM10.Tenants) {
			shape.roots += 7
		}
		return shape
	}
	return benchTreeShape{roots: 64, normalChildren: 18, wideChildren: 80, rootPage: 50, childPage: 50}
}

func addBenchTreeDefinition(definition *configmodel.ProjectDefinition) {
	definition.Relations = append(definition.Relations, configmodel.Relation{
		ID: benchTreeRelationID, Name: "Benchmark iteration children", ReverseName: "Benchmark iteration parent",
		SourceTypeID: "iteration", TargetTypeID: "requirement", Hierarchy: true,
	})
	definition.HierarchyTrees = append(definition.HierarchyTrees, configmodel.ProjectHierarchyTree{
		ID: benchTreeID, Name: "Benchmark delivery hierarchy", RootTypeID: "iteration",
		Levels: []configmodel.ProjectHierarchyTreeLevel{{Kind: "hierarchy", TypeID: "requirement", RelationID: benchTreeRelationID}},
	})
}

func buildBenchTreeViewSettings(ctx context.Context, db *sql.DB, admin authz.Subject, projectID string) (tree, schedule []byte, err error) {
	viewsService := insightsproviders.NewViewsService(platformdb.NewTxManager(db), planning.LoadRegionalHolidayLookupTx, providers.NewCrossSpaceService(db).Hooks())
	actor := viewsmodel.Actor{Subject: admin}
	rootColumns := []string{"__status", "__assignees"}
	childColumns := []string{"__status", "requirement_priority"}
	view := viewsmodel.ViewInput{Name: "Bench Delivery Tree", Visibility: "shared", TypeID: "iteration", Mode: "tree", Columns: &rootColumns,
		Tree: &viewsmodel.ProjectTreeViewSettings{TreeID: benchTreeID, Depth: 2, RootSort: "created_desc",
			Levels: []viewsmodel.ProjectTreeViewLevel{{Level: 2, Columns: &childColumns}}}}
	read := func(input viewsmodel.ViewInput) ([]byte, error) {
		saved, err := viewsService.CreateView(ctx, actor, projectID, input)
		if err != nil {
			return nil, err
		}
		var settings []byte
		err = db.QueryRowContext(ctx, `SELECT settings FROM project_views WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			admin.TenantID(), projectID, saved.ID).Scan(&settings)
		return settings, err
	}
	if tree, err = read(view); err != nil {
		return nil, nil, err
	}
	view.Name = "Bench Delivery Schedule"
	rootScheduleColumns := []string{"__status", "__schedule"}
	childScheduleColumns := []string{"__schedule", "requirement_priority"}
	scheduled := true
	view.Schedule = &viewsmodel.ProjectViewScheduleSettings{Columns: &rootScheduleColumns,
		Levels:     []viewsmodel.ProjectViewScheduleLevel{{Level: 2, Columns: &childScheduleColumns}},
		NodeFilter: &viewsmodel.ProjectViewScheduleNodeFilter{Scheduled: &scheduled}}
	schedule, err = read(view)
	return tree, schedule, err
}

func seedBenchTree(ctx context.Context, conn *pgx.Conn, proto prototypeProjectConfig, tenantID, projectID, adminID string, shape benchTreeShape,
	planRoot, detail uuid.UUID,
) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id FROM records
		WHERE (tenant_id,project_id,type_id)=($1,$2,'iteration') AND archived_at IS NULL AND deleted_at IS NULL
		ORDER BY created_at DESC,id DESC LIMIT $3`, tenantID, projectID, shape.roots)
	roots, err := collectBenchTreeIDs(rows, err, shape.roots, "iteration roots")
	if err != nil {
		return err
	}
	slices.Reverse(roots)
	childCount := shape.childCount()
	readChildren := func(nodeFlow bool) ([]uuid.UUID, error) {
		rows, err := tx.Query(ctx, `SELECT id FROM records
			WHERE (tenant_id,project_id,type_id)=($1,$2,'requirement') AND archived_at IS NULL AND deleted_at IS NULL
				AND (flow_key='requirement-node-flow')=$3 AND id NOT IN ($4,$5)
			ORDER BY id LIMIT $6`, tenantID, projectID, nodeFlow, planRoot, detail, childCount/2)
		return collectBenchTreeIDs(rows, err, childCount/2, fmt.Sprintf("requirement children (node flow=%t)", nodeFlow))
	}
	nodeChildren, err := readChildren(true)
	if err != nil {
		return err
	}
	statusChildren, err := readChildren(false)
	if err != nil {
		return err
	}
	var edges [][]any
	child := 0
	for i, root := range roots {
		width := shape.normalChildren
		if i == 0 {
			width = shape.wideChildren
		}
		for _, children := range [][]uuid.UUID{nodeChildren[child : child+width/2], statusChildren[child : child+width/2]} {
			for _, id := range children {
				edges = append(edges, []any{tenantID, projectID, benchTreeRelationID, "iteration", "requirement", root, id, true})
			}
		}
		child += width / 2
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"record_links"},
		[]string{"tenant_id", "project_id", "relation_id", "source_type_id", "target_type_id", "source_id", "target_id", "hierarchy"},
		pgx.CopyFromRows(edges)); err != nil {
		return err
	}
	// Build the automation projection from the bulk-inserted pinned revisions.
	if _, err := tx.Exec(ctx, `WITH seeded AS (
		INSERT INTO record_plan_revisions
		(tenant_id,project_id,record_id,revision,record_revision,flow_config_revision,flow_key,node_schedules,milestones)
		SELECT r.tenant_id,r.project_id,r.id,1,r.revision,r.flow_config_revision,r.flow_key,
			jsonb_build_array(jsonb_build_object('nodeId','plan','schedule',jsonb_build_object(
				'startDate',$4::text::date+(fixture.ordinal%30)::integer,'dueDate',$4::text::date+(fixture.ordinal%30)::integer+1)),
				jsonb_build_object('nodeId','implement','schedule',jsonb_build_object(
				'startDate',$4::text::date+(fixture.ordinal%30)::integer+2,'dueDate',$4::text::date+(fixture.ordinal%30)::integer+5))),
			'[]'::jsonb
		FROM unnest($3::uuid[]) WITH ORDINALITY fixture(id,ordinal)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,fixture.id)
		RETURNING tenant_id,project_id,record_id,revision,flow_config_revision,flow_key,node_schedules
	)
	INSERT INTO automation_record_node_dates
		(tenant_id,project_id,record_id,plan_revision,flow_config_revision,flow_key,node_id,start_date,due_date)
	SELECT p.tenant_id,p.project_id,p.record_id,p.revision,p.flow_config_revision,p.flow_key,
		d.node_id,d.start_date,d.due_date
	FROM seeded p CROSS JOIN LATERAL automation_extract_node_plan_dates(p.node_schedules) d
	WHERE p.flow_config_revision > 0 AND p.flow_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'`,
		tenantID, projectID, nodeChildren, benchScheduleStartDate); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO project_views
		(tenant_id,project_id,id,created_by_member_id,visibility,revision,settings,access_mode,created_at,updated_at)
		VALUES ($1,$2,$3,$4,'shared',1,$5::jsonb,'project',$8,$8),($1,$2,$6,$4,'shared',1,$7::jsonb,'project',$8,$8)`,
		tenantID, projectID, benchTreeViewID, adminID, string(proto.treeViewSettings), benchScheduleViewID, string(proto.scheduleViewSettings), benchBaseTime); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func collectBenchTreeIDs(rows pgx.Rows, err error, want int, label string) ([]uuid.UUID, error) {
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	if len(ids) != want {
		return nil, fmt.Errorf("benchmark tree needs %d %s, found %d", want, label, len(ids))
	}
	return ids, nil
}

func verifyBenchQueryTreePage(page viewsquery.TreePage, shape benchTreeShape) error {
	roots := 0
	for _, row := range page.Rows {
		if row.Level == 1 {
			roots++
			if row.ChildCount != int64(shape.normalChildren) {
				return fmt.Errorf("benchmark tree root has %d children, want %d", row.ChildCount, shape.normalChildren)
			}
		}
	}
	if roots != shape.rootPage || len(page.Rows) != shape.rootPage*(1+shape.normalChildren) || page.Truncated || page.NextCursor == "" {
		return fmt.Errorf("benchmark tree page has %d roots, %d rows, truncated=%v, continuation=%v", roots, len(page.Rows), page.Truncated, page.NextCursor != "")
	}
	return nil
}

func verifyBenchQueryTreeChildPage(page viewsquery.TreePage, parent string, shape benchTreeShape) error {
	if len(page.Rows) != shape.childPage || page.Truncated || page.NextCursor == "" ||
		slices.ContainsFunc(page.Rows, func(row viewsquery.TreeRow) bool { return row.Level != 2 || row.ParentID != parent }) {
		return fmt.Errorf("benchmark child page has %d rows, truncated=%v, continuation=%v", len(page.Rows), page.Truncated, page.NextCursor != "")
	}
	return nil
}

func verifyBenchSchedulePage(page schedulequery.Page, shape benchTreeShape) error {
	if err := verifyBenchQueryTreePage(page.TreePage, shape); err != nil {
		return err
	}
	if len(page.Bars) != shape.rootPage*shape.normalChildren ||
		slices.ContainsFunc(page.Bars, func(bar schedulequery.Bar) bool {
			return bar.Kind != "node" || !bar.Scheduled || bar.StartDate == "" || bar.EndDate == ""
		}) {
		return fmt.Errorf("benchmark schedule page has %d total bars, expected %d scheduled node bars", len(page.Bars), shape.rootPage*shape.normalChildren)
	}
	return nil
}
