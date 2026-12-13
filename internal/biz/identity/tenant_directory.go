package identity

// CreateTenantMemberInput describes a managed human account or a token-only agent.
type CreateTenantMemberInput struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Nickname string `json:"nickname"`
	Login    string `json:"login"`
}
