package crossspacekit

// Collaborators supply workspace policy and domain operations using the same transaction.
type Collaborators struct {
	Relations RelationCollaborators
	Sync      SyncCollaborators
	Bindings  BindingCollaborators
}
