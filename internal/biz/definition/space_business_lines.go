package definition

import definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"

type (
	BusinessLineDefinition = definitionmodel.BusinessLineDefinition
	BusinessLineDirectory  = definitionmodel.BusinessLineDirectory
)

type ReplaceBusinessLineDirectoryInput struct {
	Revision int64                    `json:"revision"`
	Items    []BusinessLineDefinition `json:"items"`
}
