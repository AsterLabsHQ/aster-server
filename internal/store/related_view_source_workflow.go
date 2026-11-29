package store

// Source workflow IDs use the work item's pinned workflow identity. The active
// configuration defines which identities belong to a source.
func relatedViewSourceWorkflowSQL(ids []string, recordAlias string, bind func(any) string) string {
	if len(ids) == 0 {
		return ""
	}
	return " AND " + recordAlias + ".flow_key = ANY(" + bind(ids) + "::text[])"
}
