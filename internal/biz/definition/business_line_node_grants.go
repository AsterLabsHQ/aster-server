package definition

type BusinessLineNodeGrant struct {
	MemberID           string `json:"memberId"`
	Role               string `json:"role"`
	IncludeDescendants bool   `json:"includeDescendants"`
}

type BusinessLineNodeGrants struct {
	Revision   int64                   `json:"revision"`
	Grants     []BusinessLineNodeGrant `json:"grants"`
	Candidates []Member                `json:"candidates,omitempty"`
}

type ReplaceBusinessLineNodeGrantsInput struct {
	Revision int64                   `json:"revision"`
	Grants   []BusinessLineNodeGrant `json:"grants"`
}
