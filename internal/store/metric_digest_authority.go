package store

import (
	"context"
	"database/sql"
	"errors"
)

type metricDigestAuthority struct {
	tx             *sql.Tx
	tenantID       string
	spaceID        string
	appID          string
	installationID string
	publisherID    string
}

// The channel's automation rule has a live editor grant in its owning project.
// Chart reads additionally resolve all source projects with ordinary installation grants.
func loadMetricDigestChannelPrincipal(ctx context.Context, tx *sql.Tx, tenantID, projectID, spaceID, installationID, publisherID string,
	authorizationID int64,
) (Principal, error) {
	grant, err := readAutomationGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	if err != nil {
		return Principal{}, err
	}
	actor := Principal{TenantID: tenantID, AppID: grant.appID, InstallationID: installationID, metricDigest: &metricDigestAuthority{
		tx: tx, tenantID: tenantID, spaceID: spaceID, appID: grant.appID, installationID: installationID, publisherID: publisherID,
	}}
	if err := lockMetricDigestProjectGrants(ctx, tx, actor, []string{projectID}); err != nil {
		return Principal{}, err
	}
	return actor, nil
}

// The installation lock serializes grant writers. Lock the actual grant rows
// as well so repeatable read detects a revoke that committed while we waited
// for the installation, even when the installation row itself did not change.
func lockMetricDigestProjectGrants(ctx context.Context, tx *sql.Tx, actor Principal, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT g.project_id FROM application_project_grants g
		WHERE (g.tenant_id,g.installation_id)=($1,$2) AND g.project_id=ANY($3::text[])
		ORDER BY g.project_id COLLATE "C" FOR SHARE OF g
	) locked_grants`, actor.TenantID, actor.InstallationID, projects).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(projects) {
		return automationAuthorityUnavailable()
	}
	return nil
}

func lockMetricDigestPublisherMemberships(ctx context.Context, tx *sql.Tx, publisher Principal, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT m.project_id FROM project_members m
		WHERE (m.tenant_id,m.member_id)=($1,$2) AND m.project_id=ANY($3::text[])
		ORDER BY m.project_id COLLATE "C" FOR SHARE OF m
	) locked_memberships`, publisher.TenantID, publisher.MemberID, projects).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(projects) {
		return automationAuthorityUnavailable()
	}
	return nil
}

func metricDigestApplicationAccess(ctx context.Context, tx *sql.Tx, actor Principal, scope string, lock bool) error {
	authority := actor.metricDigest
	if lock || scope != ApplicationScopeWorkItemsRead || authority.tx != tx || actor.TenantID != authority.tenantID ||
		actor.AppID != authority.appID || actor.InstallationID != authority.installationID || actor.MemberID != "" || automationExecutionForActor(ctx, actor) != nil {
		return automationAuthorityUnavailable()
	}
	return nil
}

func findMetricDigestSpaceBoard(ctx context.Context, tx *sql.Tx, actor Principal, boardID, spaceID string) (MetricBoard, error) {
	if actor.metricDigest.spaceID != spaceID {
		return MetricBoard{}, metricBoardMissing()
	}
	board, err := scanMetricBoard(tx.QueryRowContext(ctx, `SELECT b.id,b.space_id,''::text,b.name,b.filters,b.revision,b.access_mode,
		false,false,false,false FROM metric_boards b JOIN active_spaces space ON (space.tenant_id,space.id)=(b.tenant_id,b.space_id)
		WHERE (b.tenant_id,b.space_id,b.id)=($1,$2,$3) AND b.project_id IS NULL AND b.access_mode='space' AND b.deleted_at IS NULL`,
		actor.TenantID, spaceID, boardID))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoard{}, metricBoardMissing()
	}
	return board, err
}

func requireMetricDigestChartOwnerRead(ctx context.Context, tx *sql.Tx, actor Principal, ref MetricChartRef) error {
	switch ref.Kind {
	case metricChartPanoramaViewOwner:
		view, err := findPanoramaMetricReadView(ctx, tx, actor, ref.ViewID)
		if err != nil {
			return err
		}
		chart, err := findMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), ref.ChartID)
		if err != nil {
			return err
		}
		_, err = panoramaSavedMetricReadScope(ctx, tx, actor, view, chart)
		return err
	case metricChartProjectViewOwner:
		_, _, err := findProjectViewMetricChart(ctx, tx, actor, ref.ProjectID, ref.ViewID, ref.ChartID)
		return err
	case metricChartBoardOwner:
		_, _, err := findMetricBoardChart(ctx, tx, actor, ref.BoardID, ref.ChartID)
		return err
	default:
		return invalid("invalid_metric_chart_ref", "请选择支持定时推送的图表")
	}
}

// Publishing to a channel requires the author to be able to read the entire
// declared scope, as well as an installation that can read the public subset.
func requireMetricDigestPublisherChart(ctx context.Context, tx *sql.Tx, actor Principal, ref MetricChartRef) error {
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return err
	}
	chart, err := resolveMetricSnapshotChart(ctx, tx, actor, ref, false)
	if err != nil {
		return err
	}
	return chart.sourceError
}
