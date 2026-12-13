package model

import "github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"

// TaskDependencyEdge describes one predecessor edge read from task_dependencies.
type TaskDependencyEdge struct {
	PredecessorID string
	Kind          string
}

// AutomationCause carries optional automation causation coordinates between
// work items and automation without coupling the two models.
type AutomationCause struct {
	ProjectID string
	RunID     string
}

// DateRulePlan holds the pre-transaction cross-project date-rule plan for
// work-item creation.
type DateRulePlan interface {
	ProjectIDs() []string
}

// SelectedTaskTemplate describes a matched create-time task template.
type SelectedTaskTemplate struct {
	Template         any
	HoldsInitialNode bool
	SelectorFieldID  string
}

// DeliverableSource carries the record creation facts needed to generate or
// validate configured plan deliverables.
type DeliverableSource struct {
	Record            Record
	IsTask            bool
	ConfigRevision    int64
	NodeFlow          *configmodel.ProjectNodeFlow
	TaskDeliverables  *configmodel.ProjectPlanDeliverables
	DeliverableBudget *int
}
