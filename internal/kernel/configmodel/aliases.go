// Package configmodel defines the pure, zero-SQL configuration, definition,
// template, upgrade, and work-item type reuse data models shared across
// definition, store, and HTTP adapters.
package configmodel

import (
	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/identitycontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/viewscontract"
)

type (
	AutomationTemplate                 = automationcontract.AutomationTemplate
	CrossSpaceRelatedViewFilter        = crossspacecontract.CrossSpaceRelatedViewFilter
	Option                             = crossspacecontract.CandidateFieldOption
	ProjectCrossSpaceField             = crossspacecontract.ProjectCrossSpaceField
	ProjectCrossSpaceFieldDefinition   = crossspacecontract.ProjectCrossSpaceFieldDefinition
	TenantPermissionGroupSummary       = identitycontract.TenantPermissionGroupSummary
	RecordNodeRevision                 = notificationcontract.RecordNodeRevision
	ProjectCrossProjectDateRuleBinding = planningcontract.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleSlot    = planningcontract.ProjectCrossProjectDateRuleSlot
	MetricChartDisplay                 = viewscontract.MetricChartDisplay
	PanoramaMetricQueryInput           = viewscontract.PanoramaMetricQueryInput
	ProjectTreeViewSettings            = viewscontract.ProjectTreeViewSettings
	RecordQueryFilter                  = viewscontract.RecordQueryFilter
	RecordRelatedViewOperations        = viewscontract.RecordRelatedViewOperations
	ViewInput                          = viewscontract.ViewInput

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
