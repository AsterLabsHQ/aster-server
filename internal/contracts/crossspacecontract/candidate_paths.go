package crossspacecontract

type CrossSpaceCandidateSharedPath struct {
	SourceRelationID string `json:"sourceRelationId"`
	TargetRelationID string `json:"targetRelationId"`
}

type CrossSpaceCandidateSharedPathOption struct {
	CrossSpaceCandidateSharedPath
	SourceRelationName string `json:"sourceRelationName"`
	TargetRelationName string `json:"targetRelationName"`
	ViaSpaceID         string `json:"viaSpaceId"`
	ViaTypeID          string `json:"viaTypeId"`
	ViaSpaceName       string `json:"viaSpaceName"`
	ViaTypeName        string `json:"viaTypeName"`
}

func InvalidSharedPath() error {
	return InvalidCandidateScope("请选择两条有效且可访问的跨空间关系，指向同一个中间工作项类型")
}
