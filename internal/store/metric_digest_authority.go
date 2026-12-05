package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/authz"
)

type metricDigestInstallationProof struct {
	tx      *sql.Tx
	subject authz.Subject
}

type metricDigestPublisherProof struct {
	tx      *sql.Tx
	subject authz.Subject
}

type metricDigestChannelAuthority struct {
	installation metricDigestInstallationProof
	publisher    metricDigestPublisherProof
	holidays     RegionalHolidayReader
	projectID    string
	spaceID      string
	charts       []MetricChartRef
}

type metricDigestChartRead struct {
	installation metricDigestInstallationProof
	spaceID      string
	ref          MetricChartRef
	projects     []string
}

type metricDigestChartReadKey struct{}

func metricDigestChartReadFrom(ctx context.Context) *metricDigestChartRead {
	read, _ := ctx.Value(metricDigestChartReadKey{}).(*metricDigestChartRead)
	return read
}

// The worker mints both proofs from a leased delivery and its saved rule revision.
// The installation and source grants are independently checked for every chart.
func loadMetricDigestChannelAuthority(ctx context.Context, tx *sql.Tx, tenantID, projectID, spaceID, installationID, publisherID string,
	authorizationID int64, charts []MetricChartRef,
) (metricDigestChannelAuthority, error) {
	if tx == nil || projectID == "" || spaceID == "" || authorizationID <= 0 {
		return metricDigestChannelAuthority{}, automationAuthorityUnavailable()
	}
	grant, err := readAutomationGrant(ctx, tx, tenantID, projectID, installationID, authorizationID, true)
	if err != nil {
		return metricDigestChannelAuthority{}, err
	}
	installation, err := authz.NewInstallationSubject(tenantID, grant.appID, installationID)
	if err != nil {
		return metricDigestChannelAuthority{}, automationAuthorityUnavailable()
	}
	publisher, err := authz.NewMemberSubject(tenantID, publisherID)
	if err != nil {
		return metricDigestChannelAuthority{}, automationAuthorityUnavailable()
	}
	if err := lockMetricDigestProjectGrants(ctx, tx, installation, []string{projectID}); err != nil {
		return metricDigestChannelAuthority{}, err
	}
	return metricDigestChannelAuthority{
		installation: metricDigestInstallationProof{tx: tx, subject: installation},
		publisher:    metricDigestPublisherProof{tx: tx, subject: publisher},
		projectID:    projectID, spaceID: spaceID, charts: slices.Clone(charts),
	}, nil
}

func (authority metricDigestChannelAuthority) matches(tx *sql.Tx, tenantID, projectID, spaceID string) bool {
	return tx != nil && authority.installation.tx == tx && authority.publisher.tx == tx &&
		authority.installation.subject.Kind() == authz.Installation && authority.publisher.subject.Kind() == authz.Member &&
		authority.installation.subject.TenantID() == tenantID && authority.publisher.subject.TenantID() == tenantID &&
		authority.projectID == projectID && authority.spaceID == spaceID
}

func (proof metricDigestPublisherProof) resolveChart(ctx context.Context, tx *sql.Tx, ref MetricChartRef) (metricSnapshotChart, error) {
	if tx == nil || proof.tx != tx || proof.subject.Kind() != authz.Member {
		return metricSnapshotChart{}, automationAuthorityUnavailable()
	}
	member := Principal{TenantID: proof.subject.TenantID(), MemberID: proof.subject.MemberID()}
	return resolveMetricDigestPublisherChart(ctx, tx, member, ref)
}

func (proof metricDigestInstallationProof) principal() Principal {
	return Principal{
		TenantID: proof.subject.TenantID(), AppID: proof.subject.ApplicationID(), InstallationID: proof.subject.InstallationID(),
	}
}

// The installation lock serializes grant writers. Lock the actual grant rows
// as well so repeatable read detects a revoke that committed while we waited
// for the installation, even when the installation row itself did not change.
func lockMetricDigestProjectGrants(ctx context.Context, tx *sql.Tx, subject authz.Subject, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT g.project_id FROM application_project_grants g
		WHERE (g.tenant_id,g.installation_id)=($1,$2) AND g.project_id=ANY($3::text[])
		ORDER BY g.project_id COLLATE "C" FOR SHARE OF g
	) locked_grants`, subject.TenantID(), subject.InstallationID(), projects).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(projects) {
		return automationAuthorityUnavailable()
	}
	return nil
}

func lockMetricDigestPublisherMemberships(ctx context.Context, tx *sql.Tx, publisher authz.Subject, projects []string) error {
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
		return automationAuthorityUnavailable()
	}
	return nil
}

func (read *metricDigestChartRead) requireInstallation(tx *sql.Tx, actor Principal, scope string, lock bool) error {
	subject, err := actor.AuthorizationSubject()
	if err != nil || tx == nil || read.installation.tx != tx || subject.Kind() != authz.Installation ||
		subject != read.installation.subject || actor.appTokenDigest != [32]byte{} ||
		lock || scope != ApplicationScopeWorkItemsRead {
		return automationAuthorityUnavailable()
	}
	return nil
}

func (read *metricDigestChartRead) requireProject(tx *sql.Tx, actor Principal, projectID, scope string, write bool) error {
	if err := read.requireInstallation(tx, actor, scope, write); err != nil {
		return err
	}
	if !slices.Contains(read.projects, projectID) {
		return missing("project_not_found", "项目不存在或无法访问")
	}
	return nil
}

func (read *metricDigestChartRead) findSpaceBoard(ctx context.Context, tx *sql.Tx, actor Principal, boardID, spaceID string) (MetricBoard, error) {
	authorization, err := authz.NewSpaceContext(tx, read.installation.subject, actor.TenantID, spaceID, "metric_digest.read_space_board")
	if err != nil {
		return MetricBoard{}, automationAuthorityUnavailable()
	}
	if err := read.requireInstallation(authorization.Transaction(), actor, authorization.Permission().InstallationScope, false); err != nil {
		return MetricBoard{}, err
	}
	if read.ref.Kind != metricChartBoardOwner || read.ref.BoardID != boardID || read.spaceID != authorization.SpaceID() {
		return MetricBoard{}, metricBoardMissing()
	}
	board, err := scanMetricBoard(authorization.Transaction().QueryRowContext(ctx, `SELECT b.id,b.space_id,''::text,b.name,b.filters,b.revision,b.access_mode,
		false,false,false,false FROM metric_boards b JOIN active_spaces space ON (space.tenant_id,space.id)=(b.tenant_id,b.space_id)
		WHERE (b.tenant_id,b.space_id,b.id)=($1,$2,$3) AND b.project_id IS NULL AND b.access_mode='space' AND b.deleted_at IS NULL`,
		authorization.TenantID(), authorization.SpaceID(), boardID))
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
	_, err := resolveMetricDigestPublisherChart(ctx, tx, actor, ref)
	return err
}

func resolveMetricDigestPublisherChart(ctx context.Context, tx *sql.Tx, actor Principal, ref MetricChartRef) (metricSnapshotChart, error) {
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return metricSnapshotChart{}, err
	}
	chart, err := resolveMetricSnapshotChart(ctx, tx, nil, actor, ref, false)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	return chart, chart.sourceError
}
