package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) drilldownPanoramaMetrics(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readPanoramaMetricDrilldown(ctx, false)
	if !ok {
		return nil
	}
	result, err := s.storage.DrilldownPanoramaMetrics(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) drilldownPanoramaMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readPanoramaMetricDrilldown(ctx, true)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.DrilldownPanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readPanoramaMetricDrilldown(ctx kratoshttp.Context, saved bool) (store.PanoramaMetricDrilldownInput, bool) {
	return readMetricDrilldown[store.PanoramaMetricDrilldownInput](ctx, func(raw []byte) error {
		return validateMetricDrilldownPayload(raw, "viewRevision", saved, func(value json.RawMessage) bool {
			var revision store.PanoramaReadRevision
			return json.Unmarshal(value, &revision) == nil && store.ValidPanoramaReadRevision(revision)
		})
	})
}

func readProjectViewMetricDrilldown(ctx kratoshttp.Context) (store.ProjectViewMetricDrilldownInput, bool) {
	return readMetricDrilldown[store.ProjectViewMetricDrilldownInput](ctx, func(raw []byte) error {
		return validateMetricDrilldownPayload(raw, "viewRevision", true, func(value json.RawMessage) bool {
			var revision store.ProjectViewReadRevision
			return json.Unmarshal(value, &revision) == nil && store.ValidProjectViewReadRevision(revision)
		})
	})
}

func readMetricDrilldown[T any](ctx kratoshttp.Context, validate func([]byte) error) (T, bool) {
	if ctx.Request().URL.RawQuery != "" {
		var empty T
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body")
		return empty, false
	}
	return readJSONWithValidator[T](ctx, maxRecordValueJSONBody, validate)
}

func validateMetricDrilldownJSON(raw []byte, ownerRevision string, saved bool, extraProperties ...string) error {
	return validateMetricDrilldownPayload(raw, ownerRevision, saved, func(value json.RawMessage) bool {
		var revision int64
		return json.Unmarshal(value, &revision) == nil && revision > 0
	}, extraProperties...)
}

func validateMetricDrilldownPayload(raw []byte, ownerRevision string, saved bool,
	validOwnerRevision func(json.RawMessage) bool, extraProperties ...string,
) error {
	if !utf8.Valid(raw) {
		return errors.New("metric drilldown must use valid UTF-8")
	}
	properties := []string{"keys", "measureId", ownerRevision, "limit", "cursor"}
	if saved {
		properties = append(properties, "chartRevision")
	} else {
		properties = append(properties, "query")
	}
	properties = append(properties, extraProperties...)
	var revisionValid bool
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if !slices.Contains(properties, name) {
			return errors.New("unknown drilldown property")
		}
		if name == ownerRevision {
			revisionValid = validOwnerRevision(value)
		}
		return nil
	}); err != nil {
		return err
	}
	var request struct {
		Keys          []*string       `json:"keys"`
		MeasureID     string          `json:"measureId"`
		ChartRevision int64           `json:"chartRevision"`
		Query         json.RawMessage `json:"query"`
		Limit         *int            `json:"limit"`
		Cursor        string          `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return err
	}
	if !validIdentifier(request.MeasureID) || !revisionValid || (saved && request.ChartRevision < 1) {
		return errors.New("supply the metric measure identifier and current revision")
	}
	if request.Keys == nil || len(request.Keys) > maxPanoramaMetricDimensions {
		return errors.New("supply the ordered metric bucket keys, or an empty array for a grand total")
	}
	for _, key := range request.Keys {
		if key != nil && (*key == "" || len(*key) > 4096 || strings.ContainsRune(*key, 0)) {
			return errors.New("metric bucket keys must be null or nonempty text up to 4096 bytes")
		}
	}
	if request.Limit != nil && (*request.Limit < 1 || *request.Limit > 100) {
		return errors.New("drilldown page size must be between 1 and 100")
	}
	if len(request.Cursor) > 4096 {
		return errors.New("drilldown cursor exceeds the supported size")
	}
	if saved {
		return nil
	}
	return validatePanoramaMetricQueryJSON(request.Query)
}
