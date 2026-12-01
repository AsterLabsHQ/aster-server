package api

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectViewMetricCharts(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	items, err := s.storage.ProjectViewMetricCharts(ctx, actor, vars.Get("projectId"), vars.Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MetricChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MetricChart]{Items: items})
}

func (s service) projectViewMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	chart, err := s.storage.ProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (s service) createProjectViewMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readMetricChartInput(ctx, false)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	projectID, viewID := vars.Get("projectId"), vars.Get("viewId")
	chart, err := s.storage.CreateProjectViewMetricChart(ctx, actor, projectID, viewID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/projects/"+url.PathEscape(projectID)+"/views/"+url.PathEscape(viewID)+"/charts/"+url.PathEscape(chart.ID))
	return ctx.JSON(http.StatusCreated, chart)
}

func (s service) updateProjectViewMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readMetricChartInput(ctx, true)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	chart, err := s.storage.UpdateProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (s service) deleteProjectViewMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readMetricChartDeleteRevision(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) projectViewMetricChartRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	page, err := s.storage.ProjectViewMetricChartRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.MetricChartRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) restoreProjectViewMetricChartFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "chart")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	entry, err := s.storage.RestoreProjectViewMetricChartFromRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) queryProjectViewMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	if !validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.QueryProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) drilldownProjectViewMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readPanoramaMetricDrilldown(ctx, true)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.DrilldownProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
