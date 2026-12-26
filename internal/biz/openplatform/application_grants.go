package openplatform

type ApplicationProjectGrant struct {
	InstallationID   string `json:"installationId"`
	ProjectID        string `json:"projectId"`
	Role             string `json:"role"`
	AutomationAssign bool   `json:"automationAssign"`
}

type SetApplicationProjectGrantInput struct {
	Role             string `json:"role"`
	AutomationAssign *bool  `json:"automationAssign,omitempty"`
}

func (input SetApplicationProjectGrantInput) ResolveAutomationAssignment(previous ApplicationProjectGrant) (allowed, valid bool) {
	if input.Role != "editor" {
		return false, input.AutomationAssign == nil || !*input.AutomationAssign
	}
	if input.AutomationAssign != nil {
		return *input.AutomationAssign, true
	}
	// An older client can repeat an editor grant without changing its assignment permission.
	return previous.Role == "editor" && previous.AutomationAssign, true
}
