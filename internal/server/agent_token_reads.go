package server

import (
	"net/http"
	"slices"

	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	agentReadAPI      = "/open/v1"
	agentReadPanorama = agentReadAPI + "/panorama-views/{viewId}"
	agentReadBoard    = agentReadAPI + "/metric-boards/{boardId}"
	agentReadSpace    = agentReadAPI + "/spaces/{spaceId}"
	agentReadProject  = agentReadAPI + "/projects/{projectId}"
	agentReadView     = agentReadProject + "/views/{viewId}"
	agentReadRecord   = agentReadProject + "/records/{recordId}"
)

// Match the registered template exactly. New routes, including GETs, need an
// explicit review before agent member tokens can use them. The normal
// credential and resource checks still apply.
func agentTokenRead(entry routeauth.HTTPEntry) bool {
	return slices.Contains(agentTokenReadPaths[entry.Method], entry.Path)
}

// Exclude credential administration and command previews. Some previews
// actually modify state, for example the import session and its staged rows.
var agentTokenReadPaths = map[string][]string{
	http.MethodGet: {
		agentReadAPI + "/event-types",
		agentReadAPI + "/holiday-calendars",
		agentReadAPI + "/holiday-calendars/{region}/{year}",
		agentReadAPI + "/me",
		agentReadAPI + "/me/followed-work-items",
		agentReadAPI + "/me/notifications",
		agentReadAPI + "/me/notifications/unread-count",
		agentReadAPI + "/me/notifications/{notificationId}/metric-digest",
		agentReadAPI + "/me/recent-items",
		agentReadAPI + "/metric-chart-snapshots/{snapshotId}",
		agentReadAPI + "/my-work",
		agentReadAPI + "/my-work/time-entries",
		agentReadAPI + "/panorama-views",
		agentReadAPI + "/planning-teams",
		agentReadAPI + "/planning-teams/{teamId}",
		agentReadAPI + "/projects",
		agentReadAPI + "/projects/recycle-bin",
		agentReadAPI + "/search:suggest",
		agentReadAPI + "/spaces",
		agentReadAPI + "/spaces/recycle-bin",
		agentReadAPI + "/subscriptions",
		agentReadAPI + "/subscriptions/{subscriptionId}/checkpoint",
		agentReadAPI + "/subscriptions/{subscriptionId}/deliveries",
		agentReadAPI + "/subscriptions/{subscriptionId}/events",
		agentReadAPI + "/templates",
		agentReadAPI + "/templates/drafts",
		agentReadAPI + "/templates/recycle-bin",
		agentReadAPI + "/templates/{templateId}/draft",
		agentReadAPI + "/templates/{templateId}/releases",
		agentReadAPI + "/templates/{templateId}/releases/{revision}",
		agentReadAPI + "/templates/{templateId}/upgrade-projects",
		agentReadAPI + "/tenant",
		agentReadAPI + "/tenant/members",
		agentReadAPI + "/tenant/members/{memberId}",
		agentReadAPI + "/tenant/organization-directory",
		agentReadAPI + "/tenant/permission-groups",
		agentReadAPI + "/tenant/permission-groups/{groupId}",
		agentReadAPI + "/tenant/work-calendar",

		agentReadPanorama,
		agentReadPanorama + "/access",
		agentReadPanorama + "/charts",
		agentReadPanorama + "/charts/recycle-bin",
		agentReadPanorama + "/charts/{chartId}",

		agentReadBoard,
		agentReadBoard + "/access",
		agentReadBoard + "/charts",
		agentReadBoard + "/charts/recycle-bin",
		agentReadBoard + "/charts/{chartId}",

		agentReadSpace + "/access-policy",
		agentReadSpace + "/access-requests",
		agentReadSpace + "/access-requests/{requestId}",
		agentReadSpace + "/audit",
		agentReadSpace + "/audit/{eventId}",
		agentReadSpace + "/business-lines",
		agentReadSpace + "/business-lines/{businessLineId}/node-grants",
		agentReadSpace + "/cross-space-relations",
		agentReadSpace + "/cross-space-relations/{relationId}/sync",
		agentReadSpace + "/cross-space-relations/{relationId}/sync/flows",
		agentReadSpace + "/cross-space-relations/{relationId}/sync/nodes",
		agentReadSpace + "/cross-space-relations/{relationId}/sync/{direction}/runs",
		agentReadSpace + "/incoming-work-item-type-reuses",
		agentReadSpace + "/lifecycle",
		agentReadSpace + "/member-candidates",
		agentReadSpace + "/members",
		agentReadSpace + "/metric-boards",
		agentReadSpace + "/metric-boards/recycle-bin",
		agentReadSpace + "/notification-channels",
		agentReadSpace + "/notification-channels/{channelId}",
		agentReadSpace + "/panorama-view-recycle-bin",
		agentReadSpace + "/permission-groups",
		agentReadSpace + "/permission-groups/{groupId}/historical-usage",
		agentReadSpace + "/permission-groups/{groupId}/usage",
		agentReadSpace + "/settings",
		agentReadSpace + "/system-user-group-departments",
		agentReadSpace + "/user-group-departments",
		agentReadSpace + "/user-groups",
		agentReadSpace + "/user-groups/{groupId}",
		agentReadSpace + "/workload-navigation",
		agentReadSpace + "/workload-view-pins",

		agentReadProject + "/automation-executors",
		agentReadProject + "/automation-rules",
		agentReadProject + "/automation-rules/{ruleId}",
		agentReadProject + "/automation-rules/{ruleId}/collection-batches",
		agentReadProject + "/automation-rules/{ruleId}/revisions/{revision}",
		agentReadProject + "/automation-rules/{ruleId}/runs",
		agentReadProject + "/automation-templates",
		agentReadProject + "/business-lines",
		agentReadProject + "/configuration",
		agentReadProject + "/configuration-audit",
		agentReadProject + "/configuration-audit/{eventId}",
		agentReadProject + "/cross-project-date-rule-bindings",
		agentReadProject + "/cross-space-field-bindings",
		agentReadProject + "/definition-draft",
		agentReadProject + "/definition-releases",
		agentReadProject + "/definition-releases/{definitionRevision}",
		agentReadProject + "/definition-releases/{definitionRevision}/workflow-upgrade",
		agentReadProject + "/lifecycle",
		agentReadProject + "/member-candidates",
		agentReadProject + "/members",
		agentReadProject + "/metric-boards",
		agentReadProject + "/metric-boards/recycle-bin",
		agentReadProject + "/notification-channels",
		agentReadProject + "/permission-groups",
		agentReadProject + "/record-import-template",
		agentReadProject + "/record-imports/{importId}",
		agentReadProject + "/record-imports/{importId}/errors",
		agentReadProject + "/record-recycle-bin",
		agentReadProject + "/record-schema",
		agentReadProject + "/record-types/{typeId}/create-form",
		agentReadProject + "/record-types/{typeId}/cross-space-fields/{fieldId}/candidates",
		agentReadProject + "/records",
		agentReadProject + "/records/archived",
		agentReadProject + "/role-default-bindings",
		agentReadProject + "/task-templates",
		agentReadProject + "/view-recycle-bin",
		agentReadProject + "/views",
		agentReadProject + "/work-item-type-reuses",
		agentReadProject + "/workload-source-options",
		agentReadProject + "/workspace",

		agentReadView,
		agentReadView + "/access",
		agentReadView + "/charts",
		agentReadView + "/charts/recycle-bin",
		agentReadView + "/charts/{chartId}",

		agentReadRecord,
		// Mounted attachments follow record and field visibility. Even GET on
		// a file upload requires current project write access.
		agentReadRecord + "/attachments/{attachmentId}",
		agentReadRecord + "/charts",
		agentReadRecord + "/comments",
		agentReadRecord + "/comments/{commentId}",
		agentReadRecord + "/cross-space-link-candidates",
		agentReadRecord + "/cross-space-links",
		agentReadRecord + "/cross-space-related-view-create-options",
		agentReadRecord + "/detail-form",
		agentReadRecord + "/followers",
		agentReadRecord + "/history",
		agentReadRecord + "/link-candidates",
		agentReadRecord + "/links",
		agentReadRecord + "/node-flow",
		agentReadRecord + "/node-flow/nodes/{nodeId}/review-issues",
		agentReadRecord + "/nodes/{nodeId}/personal-plan",
		agentReadRecord + "/nodes/{nodeId}/tasks",
		agentReadRecord + "/plan",
		agentReadRecord + "/plan/activity-revision",
		agentReadRecord + "/plan/baselines",
		agentReadRecord + "/plan/baselines/{baselineId}",
		agentReadRecord + "/plan/cross-project-date-rules",
		agentReadRecord + "/plan/cross-project-dependencies",
		agentReadRecord + "/plan/draft",
		agentReadRecord + "/plan/schedule-scope",
		agentReadRecord + "/related-views/{viewId}",
		agentReadRecord + "/related-views/{viewId}/settings",
		agentReadRecord + "/related-views/{viewId}/sources/{viewSourceId}/create-options",
		agentReadRecord + "/rollups",
		agentReadRecord + "/tasks/{taskId}/node",
		agentReadRecord + "/time-entries",
		agentReadRecord + "/time-entries/summary",
	},
	http.MethodPost: {
		agentReadAPI + "/metric-chart-snapshots:history",
		agentReadAPI + "/metric-charts:export",
		agentReadAPI + "/records:query",
		agentReadAPI + "/search",

		agentReadPanorama + "/charts/{chartId}:drilldown",
		agentReadPanorama + "/charts/{chartId}:query",
		agentReadPanorama + "/metrics:drilldown",
		agentReadPanorama + "/metrics:query",
		agentReadPanorama + "/records:query",
		agentReadPanorama + "/workload-timeline:query",

		agentReadBoard + "/charts:preview",
		agentReadBoard + "/charts/{chartId}:drilldown",
		agentReadBoard + "/charts/{chartId}:query",

		agentReadSpace + "/workload-timeline:query",

		agentReadProject + "/records:export",
		agentReadProject + "/records:query",

		agentReadView + "/charts:preview",
		agentReadView + "/charts/{chartId}:drilldown",
		agentReadView + "/charts/{chartId}:query",
		agentReadView + "/records:query-schedule",
		agentReadView + "/records:query-tree",

		agentReadRecord + "/charts/{chartId}:drilldown",
		agentReadRecord + "/charts/{chartId}:query",
		agentReadRecord + "/related-views/{viewId}:query",
	},
}
