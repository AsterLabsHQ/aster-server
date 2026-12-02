package store

import (
	"context"
	"database/sql"
	"slices"
)

// A saved chart publishes a frozen source configuration. Its host ACL and
// the grants on the frozen sources are checked again on each published read.
type panoramaMetricSourcePublication struct {
	Sort              string                  `json:"sort"`
	Scope             string                  `json:"scope,omitempty"`
	Sources           []PanoramaViewSource    `json:"sources"`
	Columns           []PanoramaViewColumn    `json:"columns,omitempty"`
	ColumnKinds       map[string]string       `json:"columnKinds,omitempty"`
	DefaultOperations *PanoramaViewOperations `json:"defaultOperations,omitempty"`
}

func capturePanoramaMetricPublication(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) (*panoramaMetricSourcePublication, error) {
	catalog, err := loadPanoramaSourceCatalogForPrincipal(ctx, tx, actor, view.Sources, false)
	if err != nil {
		return nil, err
	}
	if !panoramaPublicationSourcesComplete(view.Sources, catalog) {
		return nil, metricBoardSourceUnavailable()
	}
	return &panoramaMetricSourcePublication{
		Sort: view.Sort, Scope: view.Scope, Sources: view.Sources, Columns: view.Columns,
		ColumnKinds: view.columnKinds, DefaultOperations: view.DefaultOperations,
	}, nil
}

func panoramaPublicationSourcesComplete(published []PanoramaViewSource, catalog []panoramaSourceCatalogEntry) bool {
	visible := make(map[[2]string]bool, len(catalog))
	for _, entry := range catalog {
		visible[[2]string{entry.source.ProjectID, entry.source.TypeID}] = true
	}
	return panoramaPublishedPairsComplete(published, visible)
}

func panoramaPublicationPlanComplete(published []PanoramaViewSource, sources []panoramaQuerySource) bool {
	visible := make(map[[2]string]bool, len(sources))
	for _, source := range sources {
		visible[[2]string{source.source.ProjectID, source.source.TypeID}] = true
	}
	return panoramaPublishedPairsComplete(published, visible)
}

func panoramaPublishedPairsComplete(published []PanoramaViewSource, visible map[[2]string]bool) bool {
	return !slices.ContainsFunc(published, func(source PanoramaViewSource) bool {
		return !visible[[2]string{source.ProjectID, source.TypeID}]
	})
}

func (publication *panoramaMetricSourcePublication) apply(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) (PanoramaView, error) {
	if publication == nil {
		return PanoramaView{}, missing("metric_chart_not_found", "图表不存在或无法访问")
	}
	if actor.IsApplication() {
		projects := panoramaSnapshotSourceProjects(publication.Sources)
		slices.Sort(projects)
		for _, projectID := range slices.Compact(projects) {
			_, err := applicationProjectRevision(ctx, tx, actor, projectID, ApplicationScopeWorkItemsRead, false)
			if panoramaSourceUnavailable(err) {
				return PanoramaView{}, missing("panorama_view_not_found", "全景视图不存在或无法访问")
			}
			if err != nil {
				return PanoramaView{}, err
			}
		}
	}
	view.Sort, view.Scope = publication.Sort, publication.Scope
	view.Sources, view.Columns = publication.Sources, publication.Columns
	view.columnKinds, view.DefaultOperations = publication.ColumnKinds, publication.DefaultOperations
	return view, nil
}

func panoramaSavedMetricReadScope(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, chart MetricChart) (PanoramaView, error) {
	if actor.IsApplication() || chart.UpdateMode == metricChartSnapshotMode {
		return chart.panoramaPublication.apply(ctx, tx, actor, view)
	}
	return view, nil
}
