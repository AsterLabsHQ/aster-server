package views

// Saved view normalization & stale validation.
func (settings ProjectTreeViewSettings) Level(number int) ProjectTreeViewLevel {
	for _, level := range settings.Levels {
		if level.Level == number {
			return level
		}
	}
	return ProjectTreeViewLevel{Level: number}
}

func (settings *ProjectViewScheduleSettings) Assignees() []string {
	if settings == nil || settings.NodeFilter == nil {
		return nil
	}
	return settings.NodeFilter.AssigneeIDs
}
