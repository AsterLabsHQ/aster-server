package definition

import definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"

type Project = definitionmodel.Project

type ProjectSettings struct {
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
}

type UpdateProjectSettingsInput struct {
	Name         string `json:"name"`
	ExpectedName string `json:"expectedName"`
}
