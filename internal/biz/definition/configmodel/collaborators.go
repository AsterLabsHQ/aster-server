package configmodel

import "github.com/AsterLabsHQ/aster-server/internal/biz/authz"

// Actor carries the verified identity and request correlation ID at the
// definition service boundary.
type Actor struct {
	authz.Subject
	RequestID string
	Bearer    authz.InstallationBearer
}

func (a Actor) IsApplication() bool {
	return a.Kind() == authz.Installation || a.Kind() == authz.Delegated
}

// WorkflowUpgradeBatchResult reports the outcome of one workflow-upgrade batch
// over records owned by workitem.
type WorkflowUpgradeBatchResult struct {
	CandidateCount int
	BatchLimit     int
	LastRecordID   string
	Outcomes       []RecordWorkflowMigrationOutcome
}

// TemplateBundle carries the portable configuration, definition, and shared
// views of a project template version.
type TemplateBundle struct {
	Config     ProjectConfig
	Definition ProjectDefinition
	Views      []TemplateViewSnapshot
}

// ReuseComponentMapping records one claimed or historical component mapping for
// a work-item type reuse relationship.
type ReuseComponentMapping struct {
	Source  ProjectTemplateImportReference
	Local   ProjectTemplateImportReference
	Key     string
	Claimed bool
}
