package store

const (
	maxWorkTimeSummaryGroups       = 500
	workTimeSummaryGroupMember     = "member"
	workTimeSummaryGroupDate       = "work_date"
	workTimeSummaryGroupMemberDate = "member_date"
)

type WorkTimeSummaryInput struct {
	NodeID    string `json:"nodeId,omitempty"`
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
	GroupBy   string `json:"groupBy,omitempty"`
}

type WorkTimeSummary struct {
	ProjectID              string                 `json:"projectId"`
	RecordID               string                 `json:"recordId"`
	NodeID                 string                 `json:"nodeId,omitempty"`
	WorkflowID             string                 `json:"workflowId,omitempty"`
	WorkflowConfigRevision int64                  `json:"workflowConfigRevision,omitempty"`
	WorkflowEpoch          int64                  `json:"workflowEpoch,omitempty"`
	TotalMinutes           int64                  `json:"totalMinutes"`
	EntryCount             int64                  `json:"entryCount"`
	Groups                 []WorkTimeSummaryGroup `json:"groups"`
}

type WorkTimeSummaryGroup struct {
	MemberID     string `json:"memberId,omitempty"`
	WorkDate     string `json:"workDate,omitempty"`
	TotalMinutes int64  `json:"totalMinutes"`
	EntryCount   int64  `json:"entryCount"`
}

func normalizeWorkTimeSummary(input WorkTimeSummaryInput) error {
	if input.NodeID != "" && !configIdentifier.MatchString(input.NodeID) {
		return invalid("invalid_work_time_summary", "请选择有效的流程节点")
	}
	if !validScheduleDate(input.StartDate) || !validScheduleDate(input.EndDate) ||
		(input.StartDate != "" && input.EndDate != "" && input.StartDate > input.EndDate) {
		return invalid("invalid_work_time_summary", "汇总日期须为有效日期且结束日期不得早于开始日期")
	}
	switch input.GroupBy {
	case "", workTimeSummaryGroupMember, workTimeSummaryGroupDate, workTimeSummaryGroupMemberDate:
		return nil
	default:
		return invalid("invalid_work_time_summary", "请选择按成员、日期或成员与日期汇总")
	}
}
