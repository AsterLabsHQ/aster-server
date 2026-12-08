package bench

import (
	"context"
	"fmt"
	"slices"
	"time"

	queryschedule "ones.local/backend/internal/query/schedule"
	queryviews "ones.local/backend/internal/query/views"
	"ones.local/backend/internal/store"
)

func benchTreeReadScenarios(m Manifest) []readScenarioDef {
	shape := benchTreeShapeFor(m.ScaleName)
	return []readScenarioDef{
		{
			name: "project_tree_page1", label: fmt.Sprintf("树形首屏（%d 个根，显示 2 层）", shape.rootPage),
			transport: "store", targetP95Ms: 300, explainHierarchy: true,
			runViews: func(ctx context.Context, views *queryviews.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.viewsCaller()
				if err != nil {
					return nil, 0, err
				}
				started := time.Now()
				page, err := views.QueryProjectViewTree(ctx, caller, m.LargestProjectID, m.TreeViewID, shape.viewsTreePageQuery())
				elapsed := time.Since(started)
				if err == nil {
					err = verifyBenchQueryTreePage(page, shape)
				}
				return []time.Duration{elapsed}, len(page.Rows), err
			},
		},
		{
			name: "project_tree_expand_parent", label: fmt.Sprintf("展开父项（%d 个子项的第一页）", shape.wideChildren),
			transport: "store", targetP95Ms: 150, explainHierarchy: true,
			runViews: func(ctx context.Context, views *queryviews.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.viewsCaller()
				if err != nil {
					return nil, 0, err
				}
				started := time.Now()
				page, err := views.QueryProjectViewTree(ctx, caller, m.LargestProjectID, m.TreeViewID, shape.viewsTreeChildQuery(m.TreeWideParentID))
				elapsed := time.Since(started)
				if err == nil {
					err = verifyBenchQueryTreeChildPage(page, m.TreeWideParentID, shape)
				}
				return []time.Duration{elapsed}, len(page.Rows), err
			},
		},
		{
			name: "project_schedule_window", label: "排期窗口（工作项行和节点条合计）",
			transport: "store", targetP95Ms: 500, explainHierarchy: true,
			runSchedule: func(ctx context.Context, schedule *queryschedule.Service, id benchIdentity) ([]time.Duration, int, error) {
				caller, err := id.viewsCaller()
				if err != nil {
					return nil, 0, err
				}
				started := time.Now()
				page, err := schedule.QueryProjectViewSchedule(ctx, caller, m.LargestProjectID, m.ScheduleViewID, shape.scheduleQuery())
				elapsed := time.Since(started)
				if err == nil {
					err = verifyBenchSchedulePage(page, shape)
				}
				return []time.Duration{elapsed}, len(page.Rows) + len(page.Bars), err
			},
		},
	}
}

func (shape benchTreeShape) viewsTreePageQuery() queryviews.TreeQuery {
	return queryviews.TreeQuery{Limit: shape.rootPage, ExpandDepth: 2}
}

func (shape benchTreeShape) viewsTreeChildQuery(parentID string) queryviews.TreeQuery {
	return queryviews.TreeQuery{Limit: shape.childPage, ParentID: parentID, ParentLevel: 1, ExpandDepth: 1}
}

func (shape benchTreeShape) scheduleQuery() queryschedule.Query {
	return queryschedule.Query{TreeQuery: shape.viewsTreePageQuery(), StartDate: benchScheduleStartDate, EndDate: benchScheduleEndDate}
}

func verifyBenchTreeViews(ctx context.Context, repo *store.Store, views *queryviews.Service, schedule *queryschedule.Service, m Manifest) error {
	identities := []benchIdentity{
		{name: "admin", principal: m.Admin, token: BenchAdminToken},
		{name: "restricted_member", principal: m.RestrictedMember, token: BenchRestrictedMemberToken},
		{name: "app", principal: m.App, token: BenchAppAccessToken, isApp: true},
	}
	scenarios := benchTreeReadScenarios(m)
	shape := benchTreeShapeFor(m.ScaleName)
	for _, identity := range identities {
		for _, scenario := range scenarios {
			if _, _, err := scenario.execute(ctx, repo, nil, nil, nil, views, schedule, nil, nil, nil, nil, "", identity); err != nil {
				return fmt.Errorf("verify %s as %s: %w", scenario.name, identity.name, err)
			}
		}
		caller, err := identity.viewsCaller()
		if err != nil {
			return err
		}
		query := shape.viewsTreeChildQuery(m.TreeWideParentID)
		first, err := views.QueryProjectViewTree(ctx, caller, m.LargestProjectID, m.TreeViewID, query)
		if err != nil {
			return err
		}
		query.Cursor = first.NextCursor
		next, err := views.QueryProjectViewTree(ctx, caller, m.LargestProjectID, m.TreeViewID, query)
		if err != nil {
			return fmt.Errorf("verify wide-parent continuation as %s: %w", identity.name, err)
		}
		if len(next.Rows) != shape.wideChildren-shape.childPage || next.NextCursor != "" || next.Truncated ||
			slices.ContainsFunc(next.Rows, func(row queryviews.TreeRow) bool {
				return row.Level != 2 || row.ParentID != m.TreeWideParentID || slices.ContainsFunc(first.Rows, func(previous queryviews.TreeRow) bool {
					return row.Record.ID == previous.Record.ID
				})
			}) {
			return fmt.Errorf("invalid wide-parent continuation as %s: %d rows, continuation=%v", identity.name, len(next.Rows), next.NextCursor != "")
		}
	}
	return nil
}
