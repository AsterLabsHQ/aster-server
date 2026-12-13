// Package configmodel defines the pure, zero-SQL configuration, definition,
// template, upgrade, and work-item type reuse data models shared across
// definition, store, and HTTP adapters.
package configmodel

import (
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

type (
	AutomationTemplate                 = automationmodel.AutomationTemplate
	CrossSpaceRelatedViewFilter        = crossspacemodel.CrossSpaceRelatedViewFilter
	Option                             = crossspacemodel.CandidateFieldOption
	ProjectCrossSpaceField             = crossspacemodel.ProjectCrossSpaceField
	ProjectCrossSpaceFieldDefinition   = crossspacemodel.ProjectCrossSpaceFieldDefinition
	TenantPermissionGroupSummary       = identitymodel.TenantPermissionGroupSummary
	RecordNodeRevision                 = notificationmodel.RecordNodeRevision
	ProjectCrossProjectDateRuleBinding = planningmodel.CrossProjectDateRuleBinding
	ProjectCrossProjectDateRuleSlot    = planningmodel.ProjectCrossProjectDateRuleSlot
	MetricChartDisplay                 = viewsmodel.MetricChartDisplay
	PanoramaMetricQueryInput           = viewsmodel.PanoramaMetricQueryInput
	ProjectTreeViewSettings            = viewsmodel.ProjectTreeViewSettings
	RecordQueryFilter                  = viewsmodel.RecordQueryFilter
	RecordRelatedViewOperations        = viewsmodel.RecordRelatedViewOperations
	ViewInput                          = viewsmodel.ViewInput
	ProjectDefinitionPublishIssue      = TemplatePublicationIssue
	ProjectTemplateSharedView          = TemplateViewSnapshot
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
