package store

func crossSpaceViewAttachTargetPath(anchor, counterpart crossSpaceLinkRecord, relation CrossSpaceRelation) (crossSpacePathCheck, error) {
	if relation.State != crossSpaceRelationActive || anchor.typeDisabled || counterpart.typeDisabled {
		return crossSpacePathCheck{}, crossSpaceLinkUnavailable()
	}
	source, target, _, err := resolveCrossSpaceLinkEndpoints(anchor, counterpart, relation)
	if err != nil {
		return crossSpacePathCheck{}, err
	}
	return crossSpacePathCheck{relationID: relation.ID, source: source, target: target}, nil
}
