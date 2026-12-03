package store

type crossSpaceNodeSyncJobData struct {
	Source crossSpaceNodeSyncSnapshot `json:"source"`
	Target crossSpaceNodeSyncSnapshot `json:"target"`
}

// Store fingerprints instead of copying node members or schedule data into jobs.
type crossSpaceNodeSyncSnapshot struct {
	FlowRevision    int64                        `json:"flowRevision"`
	Phase           string                       `json:"phase"`
	Attempt         int                          `json:"attempt"`
	MemberDigest    string                       `json:"memberDigest"`
	ScheduleDigest  string                       `json:"scheduleDigest,omitempty"`
	PlanRevision    int64                        `json:"planRevision,omitempty"`
	RecordRevision  int64                        `json:"-"`
	MemberIDs       []string                     `json:"-"`
	Schedule        *Schedule                    `json:"-"`
	Assignment      crossSpaceNodeSyncAssignment `json:"-"`
	sourceNode      ProjectWorkflowNode
	explicitMembers []string
}
