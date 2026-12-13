package model

// DetailMetricChartIDEntry binds one work-item type detail chart key to its
// allocated persistent UUIDv7 identifier. The definition publisher captures
// candidate bindings, and the registry keeps the IDs of surviving operands.
type DetailMetricChartIDEntry struct {
	TypeID       string
	ChartKey     string
	ID           string
	ColumnIDs    []string
	FilterLabels map[string]map[string]bool
	Bindings     ColumnBindings
}
