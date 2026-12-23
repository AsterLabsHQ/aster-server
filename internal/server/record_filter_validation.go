package server

import (
	"encoding/json"

	workitemqueryapi "github.com/AsterLabsHQ/aster-server/internal/service/workitemquery"
)

func validateRecordFormulaSortJSON(raw json.RawMessage) error {
	return workitemqueryapi.ValidateRecordFormulaSortJSON(raw)
}

func validateBusinessLineFilterJSON(raw json.RawMessage) error {
	return workitemqueryapi.ValidateBusinessLineFilterJSON(raw)
}

func validateRecordFilterJSON(raw []byte, depth int, nodes *int) error {
	return workitemqueryapi.ValidateRecordFilterJSON(raw, depth, nodes)
}

func validateRecordFilterWithAnchorJSON(raw []byte, depth int, nodes *int, allowAnchor bool) error {
	return workitemqueryapi.ValidateRecordFilterWithAnchorJSON(raw, depth, nodes, allowAnchor)
}

func validatePortableFilterWithAnchorJSON(raw []byte, depth int, remaining *int, allowAnchor bool) error {
	return workitemqueryapi.ValidatePortableFilterWithAnchorJSON(raw, depth, remaining, allowAnchor)
}

func validateRecordFieldSortsJSON(raw json.RawMessage) error {
	return workitemqueryapi.ValidateRecordFieldSortsJSON(raw)
}
