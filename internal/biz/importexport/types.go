package importexport

import (
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
)

type (
	Actor  = importexportmodel.Actor
	Option = importexportmodel.Option
)

func ValidWorkItemID(id string) bool { return platformid.IsValidUUIDv7(id) }
