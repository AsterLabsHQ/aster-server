package panorama

func (input *WorkloadTimelineInput) ApplyPreferences(preferences WorkloadTimelineDefaults) {
	input.Scope, input.TeamIDs, input.MemberIDs = preferences.Scope, preferences.TeamIDs, preferences.MemberIDs
	input.IncludeDirectSubtasks, input.IncludeUnscheduled = preferences.IncludeDirectSubtasks, preferences.IncludeUnscheduled
	input.IncludeNodeTasks, input.OnlyScheduledMembers = preferences.IncludeNodeTasks, preferences.OnlyScheduledMembers
	input.NodeFilters, input.MemberSort = preferences.NodeFilters, preferences.MemberSort
}
