package model

// DetailMetricChartIDEntry binds one work-item type detail chart key to its
// allocated persistent UUIDv7 identifier.
type DetailMetricChartIDEntry struct {
	TypeID   string
	ChartKey string
	ID       string
}
