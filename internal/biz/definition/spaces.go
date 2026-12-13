package definition

import definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"

type Space = definitionmodel.Space

type SpaceMember struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type Member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
