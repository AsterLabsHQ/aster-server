package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) exportMetricChartCSV(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send the chart reference in the JSON body")
	}
	input, ok := readJSONWithValidator[metricChartReferenceInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateMetricChartReferenceInputJSON(raw, false)
	})
	if !ok {
		return nil
	}
	result, err := s.storage.ExportMetricChartCSV(ctx, actor, input.Chart)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return writeCSVAttachment(ctx, result, "metric-chart.csv", "X-Exported-Rows")
}
