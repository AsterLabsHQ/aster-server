package openplatform

type ApplicationProjectGrant struct {
	InstallationID   string `json:"installationId"`
	ProjectID        string `json:"projectId"`
	Role             string `json:"role"`
	AutomationAssign bool   `json:"automationAssign"`
}

type SetApplicationProjectGrantInput struct {
	Role             string `json:"role"`
	AutomationAssign bool   `json:"automationAssign"`
}
