package definition

type SpaceAccessPolicy struct {
	Revision          int64    `json:"revision"`
	ApproverMemberIDs []string `json:"approverMemberIds"`
}

type ReplaceSpaceAccessPolicyInput struct {
	ExpectedRevision  int64    `json:"expectedRevision"`
	ApproverMemberIDs []string `json:"approverMemberIds"`
}
