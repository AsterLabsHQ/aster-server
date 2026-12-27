package definition

import definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"

type Project = definitionmodel.Project

type ProjectSettings struct {
	ProjectID             string `json:"projectId"`
	Name                  string `json:"name"`
	AccessRequestsEnabled bool   `json:"accessRequestsEnabled"`
}

type UpdateProjectSettingsInput struct {
	Name                  string `json:"name"`
	ExpectedName          string `json:"expectedName"`
	AccessRequestsEnabled *bool  `json:"accessRequestsEnabled,omitempty"`
}

func (input UpdateProjectSettingsInput) Apply(before ProjectSettings) (ProjectSettings, []string) {
	after := before
	var changed []string
	if input.Name != before.Name {
		after.Name = input.Name
		changed = append(changed, "name")
	}
	if input.AccessRequestsEnabled != nil && *input.AccessRequestsEnabled != before.AccessRequestsEnabled {
		after.AccessRequestsEnabled = *input.AccessRequestsEnabled
		changed = append(changed, "accessRequestsEnabled")
	}
	return after, changed
}
