package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/notification"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	querymetrics "ones.local/backend/internal/query/metrics"
	querypanorama "ones.local/backend/internal/query/panorama"
	queryschedule "ones.local/backend/internal/query/schedule"
	queryviews "ones.local/backend/internal/query/views"
	queryworkitem "ones.local/backend/internal/query/workitem"
)

// VerifyDSN validates that dsn points to ones_bench and runs VerifySeededData.
func VerifyDSN(ctx context.Context, dsn string) error {
	if err := ValidateDSN(dsn); err != nil {
		return err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := VerifyDatabase(ctx, db); err != nil {
		return err
	}
	return VerifySeededData(ctx, db)
}

// VerifySeededData runs post-seed business API spot-checks using all three benchmark identities
// (project admin, restricted normal member, and application) to confirm every seeded dataset
// satisfies domain invariants and permission boundaries.
func VerifySeededData(ctx context.Context, db *sql.DB) error {
	m, err := LoadManifest(ctx, db)
	if err != nil {
		return fmt.Errorf("load manifest: %w", err)
	}
	repo := newBenchStore(db)
	txMgr := platformdb.NewTxManager(db)
	workItemSvc := queryworkitem.NewService(txMgr)

	adminSub, err := m.Admin.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify admin identity: %w", err)
	}
	adminCaller := queryworkitem.MemberCaller(adminSub)
	restrictedSub, err := m.RestrictedMember.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify restricted member identity: %w", err)
	}
	restrictedCaller := queryworkitem.MemberCaller(restrictedSub)
	appSub, err := m.App.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify app identity: %w", err)
	}
	appCaller := queryworkitem.InstallationCaller(appSub, sha256.Sum256([]byte(BenchAppAccessToken)))

	// 1. Single-project QueryRecords: verify admin, restricted member, and app permissions on bug (participants) vs requirement (project).
	adminReqs, err := workItemSvc.QueryRecords(ctx, adminCaller, m.LargestProjectID, queryworkitem.RecordQueryInput{
		TypeIDs: []string{"requirement"},
		Limit:   20,
	})
	if err != nil {
		return fmt.Errorf("verify admin query requirements: %w", err)
	}
	if len(adminReqs.Items) == 0 {
		return errors.New("verify admin query requirements returned 0 items")
	}

	appReqs, err := workItemSvc.QueryRecords(ctx, appCaller, m.LargestProjectID, queryworkitem.RecordQueryInput{
		TypeIDs: []string{"requirement"},
		Limit:   20,
	})
	if err != nil {
		return fmt.Errorf("verify app query requirements: %w", err)
	}
	if len(appReqs.Items) == 0 {
		return errors.New("verify app query requirements returned 0 items")
	}

	adminBugs, err := workItemSvc.QueryRecords(ctx, adminCaller, m.LargestProjectID, queryworkitem.RecordQueryInput{
		TypeIDs: []string{"bug"},
		Limit:   50,
	})
	if err != nil {
		return fmt.Errorf("verify admin query bugs: %w", err)
	}
	memberBugs, err := workItemSvc.QueryRecords(ctx, restrictedCaller, m.LargestProjectID, queryworkitem.RecordQueryInput{
		TypeIDs: []string{"bug"},
		Limit:   50,
	})
	if err != nil {
		return fmt.Errorf("verify restricted member query bugs: %w", err)
	}
	if len(adminBugs.Items) > 0 && len(memberBugs.Items) >= len(adminBugs.Items) && len(adminBugs.Items) < 50 {
		return fmt.Errorf("expected restricted member to see fewer bugs than admin (%d vs %d)", len(memberBugs.Items), len(adminBugs.Items))
	}
	appBugs, err := workItemSvc.QueryRecords(ctx, appCaller, m.LargestProjectID, queryworkitem.RecordQueryInput{
		TypeIDs: []string{"bug"},
		Limit:   20,
	})
	if err != nil {
		return fmt.Errorf("verify app query bugs: %w", err)
	}
	if len(appBugs.Items) != 0 {
		return fmt.Errorf("expected app to see 0 participants-restricted bugs, got %d", len(appBugs.Items))
	}

	// 2. Single-project filtered + formula-sorted query (narrowed well within maxFormulaQueryCandidates=2000 across all scales)
	filteredPage, err := workItemSvc.QueryRecords(ctx, adminCaller, m.LargestProjectID, queryworkitem.RecordQueryInput{
		TypeIDs:   []string{"requirement"},
		StatusIDs: []string{"development"},
		Filter: &queryworkitem.RecordQueryFilter{
			All: []queryworkitem.RecordQueryFilter{
				{FieldID: "requirement_priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
				{FieldID: "requirement_category", Operator: "eq", Value: json.RawMessage(`"feature"`)},
				{FieldID: "requirement_score", Operator: "gte", Value: json.RawMessage(`800`)},
			},
		},
		FormulaSort: &queryworkitem.RecordFormulaSort{FieldID: "requirement_weighted_score", Direction: "desc"},
		Limit:       20,
	})
	if err != nil {
		return fmt.Errorf("verify formula-sorted filtered query: %w", err)
	}
	if len(filteredPage.Items) == 0 {
		return errors.New("verify formula-sorted filtered query returned 0 items")
	}

	// 3. Cross-project query
	crossCount := min(4, len(m.ProjectIDs))
	crossProjects := make([]queryworkitem.CrossRecordProjectQuery, crossCount)
	for i := 0; i < crossCount; i++ {
		crossProjects[i] = queryworkitem.CrossRecordProjectQuery{ProjectID: m.ProjectIDs[i]}
	}
	crossPage, err := workItemSvc.QueryRecordsAcrossProjects(ctx, restrictedCaller, queryworkitem.CrossProjectRecordQueryInput{
		Projects: crossProjects,
		Limit:    20,
	})
	if err != nil {
		return fmt.Errorf("verify cross-project query: %w", err)
	}
	if len(crossPage.Items) == 0 {
		return errors.New("verify cross-project query returned 0 items")
	}

	// 4. Record detail, history, comments, and plan with criticalPath=true
	workItems := api.NewWorkItemService(txMgr, repo)
	adminWorkItemSubject, err := m.Admin.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify admin workitem identity: %w", err)
	}
	adminWorkItemActor := domainworkitem.Actor{Subject: adminWorkItemSubject, RequestID: m.Admin.RequestID}
	if _, err := workItems.Record(ctx, adminWorkItemActor, m.LargestProjectID, m.DetailRecordID); err != nil {
		return fmt.Errorf("verify detail record: %w", err)
	}
	hist, err := workItems.RecordHistory(ctx, adminWorkItemActor, m.LargestProjectID, m.DetailRecordID, domainworkitem.RecordPageQuery{Limit: 20})
	if err != nil {
		return fmt.Errorf("verify detail record history: %w", err)
	}
	if len(hist.Items) < 20 {
		return fmt.Errorf("expected at least 20 history items on detail record, got %d", len(hist.Items))
	}
	planningSvc := api.NewPlanningService(txMgr)
	planningSvc.BindWorkItemWriter(workItems.Writer())
	plan, err := planningSvc.RecordPlanWithOptions(ctx, planningkit.Actor{Subject: adminWorkItemSubject, RequestID: m.Admin.RequestID}, m.LargestProjectID, m.PlanRootRecordID, planningkit.RecordPlanOptions{CriticalPath: true})
	if err != nil {
		return fmt.Errorf("verify plan with criticalPath: %w", err)
	}
	if len(plan.Rows) == 0 || plan.CriticalPath == nil {
		return fmt.Errorf("expected non-empty plan rows and criticalPath summary, got rows=%d cp=%v", len(plan.Rows), plan.CriticalPath != nil)
	}

	// 5. Panorama view query & 2D metrics
	restrictedSubject, err := m.RestrictedMember.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify panorama member identity: %w", err)
	}
	panPage, err := querypanorama.NewService(txMgr).QueryPanoramaView(ctx, restrictedSubject, m.PanoramaViewID, querypanorama.ViewQueryInput{Limit: 20})
	if err != nil {
		return fmt.Errorf("verify panorama view query: %w", err)
	}
	if len(panPage.Items) == 0 {
		return errors.New("verify panorama view query returned 0 items")
	}
	if len(m.PanoramaChartIDs) == 0 {
		return errors.New("expected at least 1 panorama metric chart")
	}
	metricsSvc := querymetrics.NewService(txMgr)
	restrictedMetricsCaller := querymetrics.MemberCaller(restrictedSubject)
	adminSubject, err := m.Admin.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify admin identity: %w", err)
	}
	adminMetricsCaller := querymetrics.MemberCaller(adminSubject)
	appSubject, err := m.App.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify app identity: %w", err)
	}
	appMetricsCaller := querymetrics.InstallationCaller(appSubject, sha256.Sum256([]byte(BenchAppAccessToken)))
	for _, cid := range m.PanoramaChartIDs {
		panMetric, err := metricsSvc.QueryPanoramaMetricChart(ctx, restrictedMetricsCaller, m.PanoramaViewID, cid)
		if err != nil {
			return fmt.Errorf("verify panorama metric chart %s: %w", cid, err)
		}
		if len(panMetric.Buckets) == 0 {
			return fmt.Errorf("verify panorama metric chart %s returned 0 buckets", cid)
		}
	}

	// 6. Project view charts & 10-chart metric board
	if len(m.ProjectViewChartIDs) == 0 {
		return errors.New("expected at least 1 project view metric chart")
	}
	for _, cid := range m.ProjectViewChartIDs {
		pvRes, err := metricsSvc.QueryProjectViewMetricChart(ctx, appMetricsCaller, m.LargestProjectID, m.ProjectViewID, cid)
		if err != nil {
			return fmt.Errorf("verify app project view metric chart %s: %w", cid, err)
		}
		if len(pvRes.Buckets) == 0 {
			return fmt.Errorf("verify project view metric chart %s returned 0 buckets", cid)
		}
	}
	if len(m.MetricBoardChartIDs) != 10 {
		return fmt.Errorf("expected 10 metric board charts, got %d", len(m.MetricBoardChartIDs))
	}
	for _, cid := range m.MetricBoardChartIDs {
		if _, err := metricsSvc.QueryMetricBoardChart(ctx, adminMetricsCaller, m.MetricBoardID, cid); err != nil {
			return fmt.Errorf("verify metric board chart %s: %w", cid, err)
		}
	}

	// 7. MyWork, MemberNotifications, CountUnreadMemberNotifications
	restrictedWorkItemActor := domainworkitem.Actor{Subject: restrictedSubject, RequestID: m.RestrictedMember.RequestID}
	myWork, err := workItems.MyWork(ctx, restrictedWorkItemActor, domainworkitem.MyWorkQuery{Limit: 20})
	if err != nil {
		return fmt.Errorf("verify my work: %w", err)
	}
	if len(myWork.Items) == 0 {
		return errors.New("verify my work returned 0 items")
	}
	notifications := newBenchNotificationService(db)
	notifPage, err := notifications.MemberNotifications(ctx, restrictedSubject, notification.MemberNotificationQuery{Limit: 20})
	if err != nil {
		return fmt.Errorf("verify member notifications: %w", err)
	}
	if len(notifPage.Items) == 0 {
		return errors.New("verify member notifications returned 0 items")
	}
	unread, err := notifications.CountUnreadMemberNotifications(ctx, restrictedSubject, "", "")
	if err != nil {
		return fmt.Errorf("verify unread count: %w", err)
	}
	if unread <= 0 {
		return fmt.Errorf("expected positive unread count for restricted member, got %d", unread)
	}

	// Verify app is properly rejected from member-only endpoints
	appWorkItemBearer, err := authz.NewInstallationBearer(appSubject, sha256.Sum256([]byte(BenchAppAccessToken)))
	if err != nil {
		return fmt.Errorf("verify app workitem bearer: %w", err)
	}
	appWorkItemActor := domainworkitem.Actor{Subject: appSubject, Bearer: appWorkItemBearer, RequestID: m.App.RequestID}
	if _, err := workItems.MyWork(ctx, appWorkItemActor, domainworkitem.MyWorkQuery{Limit: 10}); err == nil {
		return errors.New("expected app principal to be rejected from MyWork")
	}
	applicationSubject, err := m.App.AuthorizationSubject()
	if err != nil {
		return fmt.Errorf("verify notification application identity: %w", err)
	}
	if _, err := notifications.CountUnreadMemberNotifications(ctx, applicationSubject, "", ""); err == nil {
		return errors.New("expected app principal to be rejected from CountUnreadMemberNotifications")
	}
	return verifyBenchTreeViews(ctx, repo, queryviews.NewService(txMgr), queryschedule.NewService(txMgr), m)
}
