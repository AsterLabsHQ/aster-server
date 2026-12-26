package definition

type ProjectMember struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
	Kind string `json:"kind"`
	// Disabled members keep their role, but cannot sign in.
	Disabled bool `json:"disabled"`
}
