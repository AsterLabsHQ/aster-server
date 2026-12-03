package bench

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"ones.local/backend/internal/store"
)

func benchTreeReadScenarios(m Manifest) []readScenarioDef {
	shape := benchTreeShapeFor(m.ScaleName)
	return []readScenarioDef{
		{
			name: "project_tree_page1", label: fmt.Sprintf("树形首屏（%d 个根，显示 2 层）", shape.rootPage),
			transport: "store", targetP95Ms: 300, explainHierarchy: true,
			run: func(ctx context.Context, repo *store.Store, _ *http.Client, _ string, id benchIdentity) ([]time.Duration, int, error) {
				started := time.Now()
				page, err := repo.QueryProjectViewTree(ctx, id.principal, m.LargestProjectID, m.TreeViewID, shape.treePageQuery())
				elapsed := time.Since(started)
				if err == nil {
					err = verifyBenchTreePage(page, shape)
				}
				return []time.Duration{elapsed}, len(page.Rows), err
			},
		},
		{
			name: "project_tree_expand_parent", label: fmt.Sprintf("展开父项（%d 个子项的第一页）", shape.wideChildren),
			transport: "store", targetP95Ms: 150, explainHierarchy: true,
			run: func(ctx context.Context, repo *store.Store, _ *http.Client, _ string, id benchIdentity) ([]time.Duration, int, error) {
				started := time.Now()
				page, err := repo.QueryProjectViewTree(ctx, id.principal, m.LargestProjectID, m.TreeViewID, shape.treeChildQuery(m.TreeWideParentID))
				elapsed := time.Since(started)
				if err == nil {
					err = verifyBenchTreeChildPage(page, m.TreeWideParentID, shape)
				}
				return []time.Duration{elapsed}, len(page.Rows), err
			},
		},
		{
			name: "project_schedule_window", label: "排期窗口（工作项行和节点条合计）",
			transport: "store", targetP95Ms: 500, explainHierarchy: true,
			run: func(ctx context.Context, repo *store.Store, _ *http.Client, _ string, id benchIdentity) ([]time.Duration, int, error) {
				started := time.Now()
				page, err := repo.QueryProjectViewSchedule(ctx, id.principal, m.LargestProjectID, m.ScheduleViewID, shape.scheduleQuery())
				elapsed := time.Since(started)
				if err == nil {
					err = verifyBenchSchedulePage(page, shape)
				}
				return []time.Duration{elapsed}, len(page.Rows) + len(page.Bars), err
			},
		},
	}
}

func (shape benchTreeShape) treePageQuery() store.RecordTreeQuery {
	return store.RecordTreeQuery{Limit: shape.rootPage, ExpandDepth: 2}
}

func (shape benchTreeShape) treeChildQuery(parentID string) store.RecordTreeQuery {
	return store.RecordTreeQuery{Limit: shape.childPage, ParentID: parentID, ParentLevel: 1, ExpandDepth: 1}
}

func (shape benchTreeShape) scheduleQuery() store.RecordScheduleQuery {
	return store.RecordScheduleQuery{RecordTreeQuery: shape.treePageQuery(), StartDate: benchScheduleStartDate, EndDate: benchScheduleEndDate}
}

func verifyBenchTreeViews(ctx context.Context, repo *store.Store, m Manifest) error {
	identities := []benchIdentity{{name: "admin", principal: m.Admin}, {name: "restricted_member", principal: m.RestrictedMember}, {name: "app", principal: m.App}}
	scenarios := benchTreeReadScenarios(m)
	shape := benchTreeShapeFor(m.ScaleName)
	for _, identity := range identities {
		for _, scenario := range scenarios {
			if _, _, err := scenario.run(ctx, repo, nil, "", identity); err != nil {
				return fmt.Errorf("verify %s as %s: %w", scenario.name, identity.name, err)
			}
		}
		query := shape.treeChildQuery(m.TreeWideParentID)
		first, err := repo.QueryProjectViewTree(ctx, identity.principal, m.LargestProjectID, m.TreeViewID, query)
		if err != nil {
			return err
		}
		query.Cursor = first.NextCursor
		next, err := repo.QueryProjectViewTree(ctx, identity.principal, m.LargestProjectID, m.TreeViewID, query)
		if err != nil {
			return fmt.Errorf("verify wide-parent continuation as %s: %w", identity.name, err)
		}
		if len(next.Rows) != shape.wideChildren-shape.childPage || next.NextCursor != "" || next.Truncated ||
			slices.ContainsFunc(next.Rows, func(row store.RecordTreeRow) bool {
				return row.Level != 2 || row.ParentID != m.TreeWideParentID || slices.ContainsFunc(first.Rows, func(previous store.RecordTreeRow) bool {
					return row.Record.ID == previous.Record.ID
				})
			}) {
			return fmt.Errorf("invalid wide-parent continuation as %s: %d rows, continuation=%v", identity.name, len(next.Rows), next.NextCursor != "")
		}
	}
	return nil
}
