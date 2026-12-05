package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
)

func ValidPanoramaReadRevision(revision PanoramaReadRevision) bool {
	raw, err := hex.DecodeString(string(revision))
	return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == string(revision)
}

func panoramaMetricReadRevision(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, chartID string, chartRevision int64,
	plan panoramaMetricPlan,
) (PanoramaReadRevision, TenantWorkCalendar, error) {
	fixedMembers, err := panoramaVisibleFixedMembers(ctx, tx, plan.sources)
	if err != nil {
		return "", TenantWorkCalendar{}, err
	}
	var calendar TenantWorkCalendar
	if plan.input.DateRange != nil {
		calendar, err = loadTenantWorkCalendarWithHolidays(ctx, tx, plan.holidays, actor.TenantID)
		if err != nil {
			return "", TenantWorkCalendar{}, err
		}
	}
	sources := slices.Clone(plan.panoramaReadSources)
	for i := range sources {
		// Space labels are hydrated for drilldown rows only. Both the aggregate
		// and its drilldown bind to the same metric settings.
		sources[i].SpaceName = ""
		sources[i].Mappings = slices.DeleteFunc(slices.Clone(sources[i].Mappings), func(mapping panoramaRecordReadMapping) bool {
			return !slices.Contains(plan.columnIDs, mapping.ColumnID)
		})
	}
	revision, err := hashPanoramaMetricReadRevision("panorama_metric_live_v1", actor.TenantID, actor.MemberID, actor.AppID,
		actor.InstallationID, view.ID, chartID, chartRevision, view.Sort, view.Scope, plan.input, sources, fixedMembers, calendar.Revision)
	return revision, calendar, err
}

func panoramaSnapshotReadRevision(actor Principal, viewID string, chart MetricChart, snapshot MetricChartSnapshot) (PanoramaReadRevision, error) {
	return hashPanoramaMetricReadRevision("panorama_metric_snapshot_v1", actor.TenantID, actor.MemberID, actor.AppID,
		actor.InstallationID, viewID, chart.ID, chart.Revision, snapshot.ID)
}

func hashPanoramaMetricReadRevision(parts ...any) (PanoramaReadRevision, error) {
	raw, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return PanoramaReadRevision(hex.EncodeToString(sum[:])), nil
}
