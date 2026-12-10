package store

const (
	WorkTimeTrackingDisabled = "disabled"
	WorkTimeTrackingWorkItem = "work_item"
	WorkTimeTrackingNode     = "node"
	WorkTimeTrackingAll      = "all"
)

func effectiveWorkTimeTracking(mode string) string {
	if mode == "" {
		return WorkTimeTrackingAll
	}
	return mode
}
