package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

// NotificationDigestRenderer reads saved chart data inside an already opened
// notification transaction.
type NotificationDigestRenderer struct {
	RegionalHolidays querypanorama.RegionalHolidayReader
}

// RenderInboxTx keeps the inbox recipient's ordinary chart visibility.
func (renderer NotificationDigestRenderer) RenderInboxTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, title string, raw []byte, scheduledFor time.Time, baseURL string) (notificationmodel.Content, error) {
	refs, err := notificationDigestChartRefs(raw)
	if err != nil {
		return notificationmodel.Content{}, err
	}
	caller := queryCaller{Caller: metricsquery.MemberCaller(subject), regionalHolidays: renderer.RegionalHolidays}
	return renderNotificationDigest(title, refs, scheduledFor, baseURL, func(ref metricsquery.MetricChartRef) (savedMetricChartData, error) {
		return readSavedMetricChartDataTx(ctx, tx, caller, ref)
	})
}

// LoadChannelTx captures the installation and publisher authority from the
// lease transaction. Each chart independently locks and verifies its sources.
func (renderer NotificationDigestRenderer) LoadChannelTx(ctx context.Context, tx *sql.Tx, request notificationtx.MetricDigestRequest) (func(string) (notificationmodel.Content, error), error) {
	if tx == nil || request.ProjectID == "" || request.SpaceID == "" || request.AuthorizationID <= 0 {
		return nil, automationmodel.AuthorityUnavailable()
	}
	grant, err := authzread.ReadApplicationProjectEditorGrant(ctx, tx, request.TenantID, request.ProjectID, request.InstallationID,
		automationmodel.ExecutorScopes(), request.AuthorizationID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, automationmodel.AuthorityUnavailable()
	}
	if err != nil {
		return nil, err
	}
	installation, err := authz.NewInstallationSubject(request.TenantID, grant.ApplicationID, request.InstallationID)
	if err != nil {
		return nil, automationmodel.AuthorityUnavailable()
	}
	refs, err := notificationDigestChartRefs(request.Action)
	if err != nil {
		return nil, err
	}
	publisher, err := authz.NewMemberSubject(request.TenantID, request.PublisherID)
	if err != nil {
		return nil, automationmodel.AuthorityUnavailable()
	}
	if err := lockDigestInstallationProjects(ctx, tx, installation, []string{request.ProjectID}); err != nil {
		return nil, err
	}
	caller := queryCaller{Caller: metricsquery.MemberCaller(publisher), regionalHolidays: renderer.RegionalHolidays}
	return func(baseURL string) (notificationmodel.Content, error) {
		return renderNotificationDigest(request.Title, refs, request.ScheduledFor.Time, baseURL, func(ref metricsquery.MetricChartRef) (savedMetricChartData, error) {
			return readNotificationChannelChart(ctx, tx, caller, installation, request.SpaceID, ref)
		})
	}, nil
}

func notificationDigestChartRefs(raw []byte) ([]metricsquery.MetricChartRef, error) {
	var action struct {
		Charts []metricsquery.MetricChartRef `json:"charts"`
	}
	if err := json.Unmarshal(raw, &action); err != nil {
		return nil, err
	}
	return action.Charts, nil
}

func renderNotificationDigest(title string, refs []metricsquery.MetricChartRef, scheduledFor time.Time, baseURL string, read func(metricsquery.MetricChartRef) (savedMetricChartData, error)) (notificationmodel.Content, error) {
	const maxRows = 3
	digest := &notificationmodel.MetricDigestContent{ScheduledFor: scheduledFor.UTC(), Charts: make([]notificationmodel.MetricDigestChart, 0, len(refs))}
	for _, ref := range refs {
		data, err := read(ref)
		if err != nil {
			if _, ok := errs.As(err); !ok {
				return notificationmodel.Content{}, err
			}
			digest.Charts = append(digest.Charts, notificationmodel.MetricDigestChart{Name: "图表不可用"})
			continue
		}
		section := notificationmodel.MetricDigestChart{Available: true, Chart: &ref, Name: data.name,
			URL: baseURL + notificationDigestChartPath(ref), Columns: metricChartDataHeaders(data.query),
			Snapshot: data.snapshot, Truncated: len(data.buckets) > maxRows}
		for _, bucket := range data.buckets[:min(len(data.buckets), maxRows)] {
			row := metricChartDataRow(data.query, bucket)
			for i, cell := range row {
				if cell != nil && len(*cell) > notificationmodel.MaxMetricDigestCellBytes {
					value := notificationmodel.TrimMetricDigestText(*cell, notificationmodel.MaxMetricDigestCellBytes)
					row[i], section.Truncated = &value, true
				}
			}
			section.Rows = append(section.Rows, row)
		}
		digest.Charts = append(digest.Charts, section)
	}
	return notificationmodel.Content{Title: title, MetricDigest: digest}, nil
}

func notificationDigestChartPath(ref metricsquery.MetricChartRef) string {
	var owner string
	switch ref.Kind {
	case metricChartProjectViewOwner:
		owner = "/projects/" + url.PathEscape(ref.ProjectID) + "/views/" + url.PathEscape(ref.ViewID)
	case metricChartPanoramaViewOwner:
		owner = "/panorama-views/" + url.PathEscape(ref.ViewID)
	case metricChartBoardOwner:
		owner = "/metric-boards/" + url.PathEscape(ref.BoardID)
	}
	return "/open/v1" + owner + "/charts/" + url.PathEscape(ref.ChartID)
}

// AuthorizeMetricDigestChartTx validates live chart access during rule authoring.
// A channel publisher must see the entire saved source, not just the host.
func AuthorizeMetricDigestChartTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, ref metricsquery.MetricChartRef, publish bool) error {
	caller := queryCaller{Caller: metricsquery.MemberCaller(subject)}
	if publish {
		_, err := resolveDigestPublisherChart(ctx, tx, caller, ref)
		return err
	}
	switch ref.Kind {
	case metricChartPanoramaViewOwner:
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), ref.ViewID, false)
		if err != nil {
			return err
		}
		chart, err := findMetricChart(ctx, tx, caller.tenantID(), panoramaMetricChartOwner(view.ID), ref.ChartID)
		if err != nil {
			return err
		}
		_, err = chart.panoramaPublication.apply(ctx, tx, caller, view)
		return err
	case metricChartProjectViewOwner:
		_, _, err := findProjectViewMetricChartTx(ctx, tx, caller, ref.ProjectID, ref.ViewID, ref.ChartID)
		return err
	case metricChartBoardOwner:
		_, _, err := findMetricBoardChartTx(ctx, tx, caller, ref.BoardID, ref.ChartID)
		return err
	default:
		return errs.Invalid("invalid_metric_chart_ref", "请选择支持定时推送的图表")
	}
}

func resolveDigestPublisherChart(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricSnapshotChart, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id=m.user_id
		WHERE (m.tenant_id,m.id)=($1,$2) AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active'))`,
		caller.tenantID(), caller.memberID()).Scan(&active)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	if caller.Subject.Kind() != authz.Member || !active {
		return metricSnapshotChart{}, errs.Forbidden("tenant_membership_required", "需要组织成员权限")
	}
	chart, err := resolveMetricSnapshotChart(ctx, tx, caller, ref)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	return chart, chart.sourceError
}

func readNotificationChannelChart(ctx context.Context, tx *sql.Tx, publisher queryCaller, installation authz.Subject, spaceID string, ref metricsquery.MetricChartRef) (savedMetricChartData, error) {
	chart, err := resolveDigestPublisherChart(ctx, tx, publisher, ref)
	if err != nil {
		return savedMetricChartData{}, err
	}
	if err := verifyDigestChartHost(ctx, tx, publisher.tenantID(), spaceID, ref); err != nil {
		return savedMetricChartData{}, err
	}
	if ref.Kind == metricChartBoardOwner {
		source := chart.chart.board.Source
		switch source.Kind {
		case metricBoardSourceProjectView:
			err = verifyDigestChartHost(ctx, tx, publisher.tenantID(), spaceID, metricsquery.MetricChartRef{Kind: metricChartProjectViewOwner, ProjectID: source.ProjectID, ViewID: source.ViewID})
		case metricBoardSourcePanoramaView:
			err = verifyDigestChartHost(ctx, tx, publisher.tenantID(), spaceID, metricsquery.MetricChartRef{Kind: metricChartPanoramaViewOwner, ViewID: source.ViewID})
		}
		if err != nil {
			return savedMetricChartData{}, err
		}
	}
	projects := slices.Clone(chart.plan.snapshotProjectIDs)
	if chart.scope.ProjectID != "" {
		projects = append(projects, chart.scope.ProjectID)
	}
	slices.Sort(projects)
	projects = slices.Compact(projects)
	if err := lockDigestInstallationProjects(ctx, tx, installation, projects); err != nil {
		return savedMetricChartData{}, err
	}
	if err := lockDigestPublisherProjects(ctx, tx, publisher.Subject, projects); err != nil {
		return savedMetricChartData{}, err
	}
	data := savedMetricChartData{name: chart.chart.Name, query: chart.plan.input}
	if chart.chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := readLatestMetricSnapshot(ctx, tx, publisher.tenantID(), chart)
		if err != nil {
			return savedMetricChartData{}, err
		}
		data.buckets, data.snapshot = snapshot.Result.Buckets, &snapshot.MetricChartSnapshotSummary
		return data, nil
	}
	plan, err := preparePublicNotificationMetricPlan(ctx, tx, publisher, chart.plan)
	if err != nil {
		return savedMetricChartData{}, err
	}
	result, err := queryPreparedMetrics(ctx, tx, publisher, chart.chart.Revision, plan)
	data.buckets = result.Buckets
	return data, err
}

func verifyDigestChartHost(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, ref metricsquery.MetricChartRef) error {
	var allowed bool
	var err error
	switch ref.Kind {
	case metricChartProjectViewOwner:
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_views v
			WHERE (v.tenant_id,v.project_id,v.id)=($1,$2,$3) AND v.deleted_at IS NULL
			AND v.visibility='shared' AND v.access_mode='project'
			AND (NULLIF(v.settings->>'typeId','') IS NULL OR EXISTS (SELECT 1 FROM entity_types kind
				WHERE (kind.tenant_id,kind.project_id,kind.id)=(v.tenant_id,v.project_id,v.settings->>'typeId') AND cardinality(kind.read_group_ids)=0)))`,
			tenantID, ref.ProjectID, ref.ViewID).Scan(&allowed)
	case metricChartPanoramaViewOwner:
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM panorama_views v JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
			WHERE (v.tenant_id,v.id)=($1,$2) AND v.deleted_at IS NULL AND v.visibility='shared' AND v.access_mode='space')`, tenantID, ref.ViewID).Scan(&allowed)
	case metricChartBoardOwner:
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM metric_boards b JOIN active_spaces s ON (s.tenant_id,s.id)=(b.tenant_id,b.space_id)
			WHERE (b.tenant_id,b.id)=($1,$2) AND b.deleted_at IS NULL AND
			((b.project_id IS NULL AND b.space_id=$3 AND b.access_mode='space') OR (b.project_id IS NOT NULL AND b.access_mode='project')))`,
			tenantID, ref.BoardID, spaceID).Scan(&allowed)
	default:
		return errs.Invalid("invalid_metric_chart_ref", "请选择支持定时推送的图表")
	}
	if err != nil {
		return err
	}
	if !allowed {
		return metricChartNotFound()
	}
	return nil
}

func lockDigestInstallationProjects(ctx context.Context, tx *sql.Tx, installation authz.Subject, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT g.project_id FROM application_project_grants g
		WHERE (g.tenant_id,g.installation_id)=($1,$2) AND g.project_id=ANY($3::text[])
		ORDER BY g.project_id COLLATE "C" FOR SHARE OF g
	) locked_grants`, installation.TenantID(), installation.InstallationID(), projects).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(projects) {
		return automationmodel.AuthorityUnavailable()
	}
	return nil
}

func lockDigestPublisherProjects(ctx context.Context, tx *sql.Tx, publisher authz.Subject, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT m.project_id FROM project_members m
		WHERE (m.tenant_id,m.member_id)=($1,$2) AND m.project_id=ANY($3::text[])
		ORDER BY m.project_id COLLATE "C" FOR SHARE OF m
	) locked_memberships`, publisher.TenantID(), publisher.MemberID(), projects).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(projects) {
		return automationmodel.AuthorityUnavailable()
	}
	return nil
}

func preparePublicNotificationMetricPlan(ctx context.Context, tx *sql.Tx, caller queryCaller, plan metricPlan) (metricPlan, error) {
	input := plan.input
	if plan.projectViewCriteriaAudience == configengine.ProjectViewCriteriaAdmins ||
		(input.Object != panoramaMetricObjectWorkItem && input.Object != panoramaMetricObjectNode && input.Object != panoramaMetricObjectSubtask) ||
		len(input.TeamIDs) != 0 || input.ActualDateRange != nil ||
		(input.Object != panoramaMetricObjectWorkItem && slices.Contains(plan.columnIDs, panoramaMetricActualMinutes)) {
		return metricPlan{}, publicMetricQueryRequired()
	}
	plan.publicOnly = true
	plan.permissionFiltered = true
	plan.sources = slices.Clone(plan.sources)
	for i := range plan.sources {
		source := &plan.sources[i]
		var columns []string
		if input.Object == panoramaMetricObjectWorkItem {
			columns = plan.columnIDs
		}
		requested := source.MetricFieldDependencies(columns)
		if mappedFields, ok := source.ParentFilter.MappedOpColFields.(map[string]string); ok {
			requested = append(requested, slices.Collect(maps.Values(mappedFields))...)
		}
		if plan.projectView != nil && plan.projectView.Filter != nil {
			requested = configengine.CollectRecordFilterFields(*plan.projectView.Filter, requested)
		}
		if len(requested) != 0 {
			_, proofs, _, err := authzread.ProvePublicFormulaFields(ctx, tx, caller.tenantID(), source.ProjectID(), source.TypeID(), requested)
			if err != nil {
				return metricPlan{}, err
			}
			for _, id := range requested {
				evidence, available := proofs[id]
				if !available {
					return metricPlan{}, publicMetricQueryRequired()
				}
				if plan.publicCapture != nil {
					plan.publicCapture.addFormulaEvidence(source.ProjectID(), source.TypeID(), evidence)
				}
			}
		}
		if plan.publicCapture != nil && plan.projectView != nil && plan.projectView.Search != "" && plan.projectView.Search != input.Search {
			if err := plan.publicCapture.proveSearchFields(ctx, tx, caller.tenantID(), source.ProjectID(), source.TypeID()); err != nil {
				return metricPlan{}, err
			}
		}
		*source = source.PublicMetricProjection()
		if plan.projectView != nil {
			source.ParentFilter.HasFormulaFilter = false
			source.ParentFilter.FormulaRecordIDs = nil
			if _, err := plan.applyProjectViewSourceCriteria(ctx, tx, caller, source, *plan.projectView, true); err != nil {
				return metricPlan{}, err
			}
		}
	}
	return plan, nil
}

func publicMetricQueryRequired() error {
	return errs.Invalid("metric_snapshot_requires_public_query", "快照只支持公共可读的工作项、字段和节点指标")
}
