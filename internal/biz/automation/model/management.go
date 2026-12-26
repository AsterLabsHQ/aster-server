package model

type ProjectAutomationTemplate struct {
	AutomationTemplate
	Rule                        *AutomationRule `json:"rule,omitempty"`
	ActivatedFromConfigRevision int64           `json:"activatedFromConfigRevision,omitempty"`
}

type ProjectAutomationTemplateCatalog struct {
	Items          []ProjectAutomationTemplate `json:"items"`
	ConfigRevision int64                       `json:"configRevision"`
}

type ProjectAutomationExecutor struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	AutomationAssign bool   `json:"automationAssign"`
}

type ActivateProjectAutomationTemplateInput struct {
	ExpectedConfigRevision int64  `json:"expectedConfigRevision"`
	InstallationID         string `json:"installationId"`
}
