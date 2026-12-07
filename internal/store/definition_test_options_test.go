package store

import "ones.local/backend/internal/testworld/definitionfixture"

func init() {
	defaultTestProjectRecordFlowWriter = definitionfixture.RecordFlowWriter()
}
