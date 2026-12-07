// Package configmodel defines the pure, zero-SQL configuration, definition,
// template, upgrade, and work-item type reuse data models shared across
// definition, store, and HTTP adapters.
package configmodel

import (
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/identitycontract"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/viewskit"
)

type (
	AutomationTemplate                 = automationkit.AutomationTemplate
	CrossSpaceRelatedViewFilter        = crossspacekit.CrossSpaceRelatedViewFilter
	Option                             = crossspacekit.CandidateFieldOption
	ProjectCrossSpaceField             = crossspacekit.ProjectCrossSpaceField
	ProjectCrossSpaceFieldDefinition   = crossspacekit.ProjectCrossSpaceFieldDefinition
	TenantPermissionGroupSummary       = identitycontract.TenantPermissionGroupSummary
	RecordNodeRevision                 = notificationkit.RecordNodeRevision
	ProjectCrossProjectDateRuleBinding = planningkit.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleSlot    = planningkit.ProjectCrossProjectDateRuleSlot
	MetricChartDisplay                 = viewskit.MetricChartDisplay
	PanoramaMetricQueryInput           = viewskit.PanoramaMetricQueryInput
	ProjectTreeViewSettings            = viewskit.ProjectTreeViewSettings
	RecordQueryFilter                  = viewskit.RecordQueryFilter
	RecordRelatedViewOperations        = viewskit.RecordRelatedViewOperations
	ViewInput                          = viewskit.ViewInput

	ProjectDefinitionPublishIssue = TemplatePublicationIssue
	ProjectTemplateSharedView     = TemplateViewSnapshot
)

const (
	MaxProjectReviewElements          = 160
	MaxProjectHierarchyTrees          = 10
	MaxProjectTemplateComponents      = 1670 + MaxProjectReviewElements + MaxProjectHierarchyTrees
	MaxProjectTemplateUpgradeProjects = 100

	NodeConclusionPassed  = "passed"
	NodeConclusionNeutral = "neutral"
	NodeConclusionFailed  = "failed"
)
