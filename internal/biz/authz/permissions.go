// Package authz defines the authority and operation vocabulary shared by
// transport contracts and domain authorization.
package authz

import (
	"slices"
	"strings"
)

type SubjectKinds uint8

const (
	Member SubjectKinds = 1 << iota
	Installation
	Delegated
	Process
	Runtime
	AgentDelegated
)

func (kinds SubjectKinds) Names() []string {
	var result []string
	for _, kind := range []struct {
		value SubjectKinds
		name  string
	}{
		{Member, "member"},
		{Installation, "installation"},
		{Delegated, "delegated"},
		{Process, "process"},
		{Runtime, "runtime"},
		{AgentDelegated, "agent-delegated"},
	} {
		if kinds&kind.value != 0 {
			result = append(result, kind.name)
		}
	}
	return result
}

type Denial string

const (
	Conceal Denial = "concealed"
	Forbid  Denial = "forbidden"
	Omit    Denial = "omitted"
)

type Permission struct {
	Resource                    string
	Action                      string
	Parent                      string
	Subjects                    SubjectKinds
	InstallationScope           string // Primary atomic scope.
	AdditionalInstallationScope string // Atomic scope required in addition to the primary scope.
	Policy                      string
	Lifecycle                   string
	Denial                      Denial
	Execution                   string
	// Search uses a separate atomic scope for project and work item categories.
	categoryInstallationScopes [2]string
	contextTarget              contextTarget
}

func (p Permission) ID() string { return p.Resource + "." + p.Action }

// SearchInstallationScopes returns the atomic scope for the projects category
// and the scope for the remaining search categories, in that order.
func (p Permission) SearchInstallationScopes() (projects, workItems string) {
	return p.categoryInstallationScopes[0], p.categoryInstallationScopes[1]
}

func (p Permission) InstallationScopeLabel() string {
	if p.categoryInstallationScopes[0] != "" {
		return strings.Join(p.categoryInstallationScopes[:], " or ")
	}
	if p.AdditionalInstallationScope == "" {
		return p.InstallationScope
	}
	scopes := [2]string{p.InstallationScope, p.AdditionalInstallationScope}
	slices.Sort(scopes[:])
	return strings.Join(scopes[:], " + ")
}

func PermissionByID(id string) (Permission, bool) {
	for _, permission := range permissions {
		if permission.ID() == id {
			return permission, true
		}
	}
	return Permission{}, false
}

func Permissions() []Permission {
	return slices.Clone(permissions)
}

const (
	workItemsRead  = "work_items:read"
	workItemsWrite = "work_items:write"
	projectsRead   = "projects:read"
	eventsRead     = "events:read"
	eventsManage   = "events:manage"
	humanOrApp     = Member | Installation
)

const updateImportScope = ". Update mode also requires work_items:read for installations"

var permissions = []Permission{
	{Resource: "tenant", Action: "read", Subjects: Member, Policy: "Active tenant membership", Lifecycle: "active", Denial: Conceal},
	{Resource: "tenant", Action: "manage", contextTarget: tenantContextTarget, Subjects: Member, Policy: "Direct tenant administrator", Lifecycle: "active", Denial: Forbid, Execution: "Recheck management facts before mutation. Agent configuration and runtime credentials require a human administrator. Lock directory, member, account and role on writes and replays. Only browser sessions can mutate. Never replay a runtime secret"},
	{Resource: "plan_topology", Action: "manage", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Direct tenant administrator may inspect complete plan dependency incidence; the command separately checks access to each named target. A project editor who may update the target can add an edge inside the project, and learns only whether it closes a cycle", Lifecycle: "active", Denial: Forbid, Execution: "Resolve topology authority and keep the grant stable before reading private graph state for a mutation"},
	{Resource: "application", Action: "manage", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Current tenant administrator, with separate installation and scope checks", Lifecycle: "active or retained as applicable", Denial: Forbid, Execution: "Registration, installation approval, rotation and uninstall validate current state"},
	{Resource: "application_project_grant", Action: "manage", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Current tenant and direct project administrator, with the active installation in that tenant", Lifecycle: "active installation and project", Denial: Forbid, Execution: "Lock the directory, linked actor account and tenant grant before the project and installation. Removing access revokes dependent subscriptions"},
	{Resource: "space", Action: "read", Parent: "tenant", Subjects: Member, Policy: "Effective space membership including department grants", Lifecycle: "active", Denial: Conceal},
	{Resource: "space_access_request", Action: "decide", Parent: "space", Subjects: Member, Policy: "Current eligible reviewer for the pending request", Lifecycle: "pending", Denial: Conceal, Execution: "Lock request and recheck role, state and revision"},
	{Resource: "project", Action: "read", Parent: "space", Subjects: humanOrApp, InstallationScope: projectsRead, Policy: "Active project member or current installation grant", Lifecycle: "active", Denial: Conceal},
	{Resource: "project", Action: "manage", contextTarget: projectContextTarget, Parent: "space", Subjects: Member, Policy: "Current project administrator or space administrator where expressly supported", Lifecycle: "active", Denial: Forbid},
	{Resource: "project_access_request", Action: "read", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Human applicant for own requests or current project or space administrator for review", Lifecycle: "active project", Denial: Conceal, Execution: "Check project visibility before exposing its name and scope each page to the member and view"},
	{Resource: "project_access_request", Action: "submit", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Human space member without project access where requests are enabled", Lifecycle: "active project", Denial: Conceal, Execution: "One pending request per applicant and project. Scope retries to the same member and project"},
	{Resource: "project_access_request", Action: "decide", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Current direct project administrator or effective space administrator other than the applicant", Lifecycle: "pending", Denial: Conceal, Execution: "Recheck authority, status and revision under lock. Grant viewer or editor without lowering an existing role"},
	{Resource: "project_access_request", Action: "withdraw", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Human applicant for own pending request", Lifecycle: "pending", Denial: Conceal, Execution: "Recheck applicant, status and revision under lock"},
	{Resource: "work_item", Action: "read", contextTarget: projectContextTarget, Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Project scope, current type and row audience", Lifecycle: "active, or explicitly archived for eligible members", Denial: Conceal},
	{Resource: "work_item", Action: "create", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, AdditionalInstallationScope: workItemsRead, Policy: "Current project write access, type create and writable initial fields. Only members may supply a preset", Lifecycle: "new", Denial: Forbid, Execution: "Validate proposed record and links. Replay uses current read and field policy"},
	{Resource: "work_item_preset", Action: "read", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Project members can read presets of visible types. Omit unreadable fields", Lifecycle: "current", Denial: Conceal},
	{Resource: "work_item_preset", Action: "create", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Project write access, type creation rights and readable, writable start values", Lifecycle: "new", Denial: Forbid, Execution: "Check source visibility and copy eligible fields under lock"},
	{Resource: "work_item_preset", Action: "update", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Creator with project write and type creation rights or project administrator", Lifecycle: "current", Denial: Forbid, Execution: "Match the revision and preserve hidden values"},
	{Resource: "work_item_preset", Action: "delete", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Creator with project write and type creation rights or project administrator", Lifecycle: "current", Denial: Forbid, Execution: "Match the revision under the project lock"},
	{Resource: "work_item", Action: "copy", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Readable source work item, project write access, type create and writable initial fields; copying subtasks requires read and create access per visible subtask", Lifecycle: "active or archived source, new copy", Denial: Forbid, Execution: "Lock source rows FOR SHARE in the same transaction without bumping source revision, skip hidden fields and subtasks without hints, drop invalid values with caller-readable field IDs, and create through the standard creation path"},
	{Resource: "work_item", Action: "move", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Human member with write access to both projects, read and archive rights on the source and create rights on the target type", Lifecycle: "active source, new target", Denial: Forbid, Execution: "Check both projects on preview and execution. Recheck the preview under lock and commit creation and termination together. Show each link only to readers of the other item"},
	{Resource: "work_item", Action: "update", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, AdditionalInstallationScope: workItemsRead, Policy: "Current read and write access, action and exact patch policy", Lifecycle: "active", Denial: Forbid, Execution: "Recheck locked record and evaluate the proposed state"},
	{Resource: "work_item", Action: "batch_update", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Per-record read, update and batch permissions", Lifecycle: "active", Denial: Forbid, Execution: "Single commands retain their own checks when applied in bulk"},
	{Resource: "work_item", Action: "transition", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Row is readable and actor may perform the current transition", Lifecycle: "active, current flow revision", Denial: Forbid, Execution: "Use live state, fixed workflow and proposed payload; automatic archive also needs the archive policy, or direct project administration without one, and a member"},
	{Resource: "work_item", Action: "delete", Parent: "project", Subjects: Member, Policy: "Readable record and current delete policy, or direct project administration without one", Lifecycle: "active or archived as supported", Denial: Conceal, Execution: "Evaluate all dependencies. Only administrators learn which kind prevents the change"},
	{Resource: "work_item", Action: "recover", Parent: "project", Subjects: Member, Policy: "Current visibility and recover policy, or direct project administration without one", Lifecycle: "soft deleted", Denial: Conceal, Execution: "Identify and lock retained record, then evaluate all dependencies. Only administrators learn which kind prevents the change"},
	{Resource: "work_item", Action: "export", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Row read, export action and exportable field projection", Lifecycle: "active", Denial: Omit},
	{Resource: "work_item_field", Action: "read", Parent: "work_item", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current, historical or pinned field policy with current group and role facts", Lifecycle: "current, retained or flow pinned", Denial: Omit},
	{Resource: "work_item_field", Action: "write", Parent: "work_item", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Field is readable and field write policy permits this patch", Lifecycle: "current or flow pinned", Denial: Forbid, Execution: "Pinned field restrictions compose with current restrictions"},
	{Resource: "work_item_link", Action: "read", Parent: "work_item on both ends", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Check both endpoints, definition and any authorized cross-scope path", Lifecycle: "active", Denial: Omit},
	{Resource: "work_item_link", Action: "write", Parent: "work_item on both ends", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Authorized scope and exact endpoints under current relation rules", Lifecycle: "active", Denial: Forbid, Execution: "Apply cardinality and concurrency rules. Ordinary capped positions require complete authority from a direct project administrator, an endpoint created in this transaction or the known singleton being replaced. A scoped hierarchy write requires an active and readable exact replay or a wholly staged hierarchy. Application replay, replacement and initial hierarchy links require work_items:read"},
	{Resource: "agent_run", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Direct human project member with current work item visibility", Lifecycle: "retained", Denial: Conceal, Execution: "Recheck parent visibility on every page. Only the triggering member can see the manual instruction"},
	{Resource: "agent_run", Action: "start", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Direct human project editor or administrator and an eligible agent with work item access", Lifecycle: "active", Denial: Forbid, Execution: "Recheck permissions on manual retries. Execute requires the agent to be the sole assignee. Record rejected assignments and mentions as failed runs"},
	{Resource: "agent_run", Action: "ask", contextTarget: projectContextTarget, Parent: "work_item", Subjects: AgentDelegated, Policy: "Active delegated attempt with the ask_human tool", Lifecycle: "active", Denial: Conceal, Execution: "Revalidate the run credential, current lease, participants and source in the question transaction. Release the attempt on success"},
	{Resource: "agent_run", Action: "record_read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: AgentDelegated, Policy: "Active delegated attempt with the record_read tool", Lifecycle: "active", Denial: Conceal, Execution: "Read only the data visible to both the agent and the triggering member in the run project"},
	{Resource: "agent_run", Action: "record_search", contextTarget: projectContextTarget, Parent: "work_item", Subjects: AgentDelegated, Policy: "Active delegated attempt with the record_search tool", Lifecycle: "active", Denial: Omit, Execution: "Apply both participants' visibility in the run project before ordering and paging"},
	{Resource: "agent_run", Action: "comment_add", contextTarget: projectContextTarget, Parent: "work_item", Subjects: AgentDelegated, Policy: "Both participants may comment on the run item with the comment_add tool", Lifecycle: "active", Denial: Forbid, Execution: "Recheck the credential, lease and tool in the write transaction. Replay within the same run"},
	{Resource: "agent_run", Action: "record_patch", contextTarget: projectContextTarget, Parent: "work_item", Subjects: AgentDelegated, Policy: "Both participants may apply the exact patch to the assigned run item with the record_patch tool", Lifecycle: "active", Denial: Forbid, Execution: "Recheck the credential, lease, execution mode, tool and agent revision in the write transaction"},
	{Resource: "agent_run", Action: "answer", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Triggering human with current access", Lifecycle: "active", Denial: Forbid, Execution: "Check revision, open question and delegation before requeueing the same run"},
	{Resource: "agent_run", Action: "control", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Triggering human or direct project administrator with current access", Lifecycle: "active", Denial: Forbid, Execution: "Check revision, authority and state. Resume only after cleanup and renewed permission checks"},
	{Resource: "agent_runtime", Action: "report", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Registered owner of the exact attempt", Lifecycle: "active", Denial: Conceal, Execution: "Recheck the lease and current authority for activity, usage and terminal writes. Replay only minimal receipts"},
	{Resource: "agent_runtime", Action: "stop", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Registered owner of a released attempt", Lifecycle: "retained", Denial: Conceal, Execution: "Only record process exit for the original instance and attempt"},
	{Resource: "agent_runtime", Action: "register", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Active runtime credential for this organization", Lifecycle: "active", Denial: Forbid, Execution: "Lock the runtime and bind one instance to its current key epoch. Registration cannot take over another instance"},
	{Resource: "agent_runtime", Action: "heartbeat", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Registered runtime instance with current credential", Lifecycle: "active", Denial: Forbid, Execution: "Recheck the runtime and return stop instructions for reported attempts. Never acquire or renew ownership from a report"},
	{Resource: "agent_runtime", Action: "claim", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Registered runtime bound to a compatible queued run", Lifecycle: "active", Denial: Forbid, Execution: "Check organization and agent capacity in the claim transaction. Only replay a still valid claim to the same instance"},
	{Resource: "agent_runtime", Action: "execute", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Current owner of a live attempt", Lifecycle: "active", Denial: Conceal, Execution: "Lock and recheck the runtime, attempt and lease before starting, rotating or renewing. Never replay a run credential"},
	{Resource: "agent_runtime", Action: "inspect", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Runtime, Policy: "Registered owner of this exact attempt", Lifecycle: "retained", Denial: Conceal, Execution: "Recheck the registered instance and key epoch. Return status only, without secrets, business input or successor attempts"},
	{Resource: "comment", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Reader can read parent work item. Lists retain a deleted root as an empty placeholder while it has live replies", Lifecycle: "live or placeholder", Denial: Omit},
	{Resource: "comment", Action: "write", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Current readable work item and project comment write access for comments, replies and reactions. Editing or deleting a comment requires authorship or applicable moderation", Lifecycle: "active", Denial: Forbid},
	{Resource: "follower", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Current readable work item and active eligible followers", Lifecycle: "retained", Denial: Omit},
	{Resource: "follower", Action: "write", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Self, or authorized administrator acting for an eligible reader", Lifecycle: "active", Denial: Forbid},
	{Resource: "work_item_history", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Current readability of row, fields and related endpoints", Lifecycle: "retained", Denial: Omit},
	{Resource: "work_item_attachment", Action: "download", contextTarget: projectContextTarget, Parent: "work_item", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Readable field file on an active item, or a live comment file for members who can read the active or archived item", Lifecycle: "mounted", Denial: Conceal},
	{Resource: "node_attempt", Action: "act", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Current attempt, parent visibility, transition access, assigned or delegated authority and declared submission profile", Lifecycle: "current active attempt", Denial: Forbid, Execution: "Admission-only preview, immutable receipt and atomic reauthorization at execution"},
	{Resource: "node_attempt", Action: "act_from_notification", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Node submission scope plus a signed notification for the same current recipient and attempt", Lifecycle: "active attempt or retained receipt", Denial: Conceal, Execution: "Validate current source and signature in the same admission transaction"},
	{Resource: "node_attempt", Action: "withdraw_intent", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Current project writer and original submission member", Lifecycle: "retained receipt", Denial: Conceal, Execution: "Serialize withdrawal with execution and return the original receipt"},
	{Resource: "node_attempt", Action: "assign", Parent: "work_item", Subjects: Member, Policy: "Node assignment or explicit delegation granted by current rules", Lifecycle: "current active attempt", Denial: Forbid},
	{Resource: "record_plan_draft", Action: "read", contextTarget: projectContextTarget, Parent: "record_plan", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Parent read and projection of authorized rows", Lifecycle: "draft", Denial: Omit},
	{Resource: "record_plan_draft", Action: "edit", contextTarget: projectContextTarget, Parent: "record_plan", Subjects: humanOrApp, InstallationScope: workItemsWrite, AdditionalInstallationScope: workItemsRead, Policy: "Project and record edit permission plus draft policy", Lifecycle: "draft", Denial: Forbid, Execution: "Compare the authorized draft revision and merge permitted changes under the write guard"},
	{Resource: "record_plan_draft", Action: "reset", contextTarget: projectContextTarget, Parent: "record_plan", Subjects: Member, Policy: "Direct project administrator with complete draft authority", Lifecycle: "draft", Denial: Forbid, Execution: "Check complete authority before reading the current draft"},
	{Resource: "record_plan_draft", Action: "preview", contextTarget: projectContextTarget, Parent: "record_plan", Subjects: Member, Policy: "Live tenant administrator and direct project administrator", Lifecycle: "draft", Denial: Forbid, Execution: "Evaluate the complete proposal without mutation"},
	{Resource: "record_plan_draft", Action: "publish", contextTarget: projectContextTarget, Parent: "record_plan", Subjects: Member, Policy: "Live tenant administrator and direct project administrator with access to affected endpoints", Lifecycle: "draft", Denial: Forbid, Execution: "Recheck complete operation authority and the preview proof under the write guard"},
	{Resource: "deliverable", Action: "read", Parent: "node_attempt", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current readable work item and deliverable endpoints, plus conclusion policy", Lifecycle: "current or retained", Denial: Omit},
	{Resource: "deliverable", Action: "publish", Parent: "node_attempt", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Node, target and field or relation publication policy", Lifecycle: "current active attempt", Denial: Forbid},
	{Resource: "review_issue", Action: "raise", Parent: "node_attempt", Subjects: Member, Policy: "Eligible reviewer for the parent and issue operation", Lifecycle: "current active attempt", Denial: Forbid},
	{Resource: "project_view", Action: "read", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Personal owner or shared scope with current effective access", Lifecycle: "active", Denial: Conceal},
	{Resource: "project_view", Action: "query_tree", contextTarget: projectContextTarget, Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current saved view access and criteria audience, with work item and field read policies at every tree level", Lifecycle: "active", Denial: Conceal, Execution: "Bind pagination to the authorized view, reader and parent coordinate"},
	{Resource: "project_view", Action: "query_schedule", contextTarget: projectContextTarget, Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current saved view access, criteria audience and read permission for every returned work item, schedule field, activity and dependency endpoint", Lifecycle: "active", Denial: Conceal, Execution: "Bind pagination to the authorized view, reader and parent coordinate, and project only authorized schedule data"},
	{Resource: "project_view", Action: "edit", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Owner or eligible shared view collaborator", Lifecycle: "active", Denial: Forbid, Execution: "Access management requires separate authority"},
	{Resource: "project_view", Action: "create", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Eligible project member for personal settings or direct project administrator for shared settings", Lifecycle: "new", Denial: Forbid, Execution: "Check current type and initial member and group grants before saving"},
	{Resource: "project_view", Action: "delete", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Personal owner or direct project administrator for a shared view", Lifecycle: "active", Denial: Conceal, Execution: "Recheck type and active view under the project write guard"},
	{Resource: "project_view", Action: "edit_membership", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Addition requires active tenant and direct project administration. Removal uses current owner, administrator or collaborator authority on named readable work items", Lifecycle: "active", Denial: Forbid, Execution: "Check the audience of additions and removals under the write lock"},
	{Resource: "project_view", Action: "manage_access", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Direct project administrator for a shared view", Lifecycle: "active", Denial: Forbid, Execution: "Validate live group and member grants before changing access"},
	{Resource: "project_view", Action: "read_deleted", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Personal owner or authorized shared view administrator", Lifecycle: "soft deleted", Denial: Conceal},
	{Resource: "project_view", Action: "restore", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Personal owner or authorized shared view administrator with current type access", Lifecycle: "soft deleted", Denial: Conceal, Execution: "Recheck role, type and tombstone before restoring"},
	{Resource: "panorama_view", Action: "read", contextTarget: tenantContextTarget, Parent: "space", Subjects: Member, Policy: "View access and distinct current permissions on each source", Lifecycle: "active", Denial: Omit},
	{Resource: "panorama_view", Action: "edit", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Current container edit access and separate source operation authority", Lifecycle: "active", Denial: Forbid, Execution: "Save and remove validate source scope and current revision"},
	{Resource: "panorama_view", Action: "manage_access", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Current space administrator of a shared view", Lifecycle: "active", Denial: Forbid, Execution: "Recheck home space administration under the write lock"},
	{Resource: "panorama_view", Action: "read_deleted", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Personal owner or shared view administrator with current space access", Lifecycle: "soft deleted", Denial: Conceal},
	{Resource: "panorama_view", Action: "restore", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Personal owner or shared view administrator with current space access", Lifecycle: "soft deleted", Denial: Conceal, Execution: "Recheck the current space and tombstone under the write lock"},
	{Resource: "metric_board", Action: "lookup", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Admit the subject before resolving the board home; live container and board access are checked separately", Lifecycle: "active", Denial: Conceal},
	{Resource: "metric_board", Action: "read", contextTarget: projectContextTarget, Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current project and board access. Installations may read project-visible boards with a live project grant", Lifecycle: "active", Denial: Conceal},
	{Resource: "metric_board", Action: "read_space", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Current effective space membership and board access", Lifecycle: "active or eligible soft deleted", Denial: Conceal},
	{Resource: "metric_board", Action: "edit", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Current project administrator or eligible board collaborator; access and lifecycle operations may require administration", Lifecycle: "active or eligible soft deleted", Denial: Forbid, Execution: "Recheck the parent and board under existing write locks"},
	{Resource: "metric_board", Action: "edit_space", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Current space administrator or eligible board collaborator; access and lifecycle operations may require administration", Lifecycle: "active or eligible soft deleted", Denial: Forbid, Execution: "Recheck the parent and board under existing write locks"},
	{Resource: "metric_chart", Action: "read_panorama_host", contextTarget: tenantContextTarget, Parent: "space", Subjects: Installation, InstallationScope: workItemsRead, Policy: "A current installation may resolve a public shared host for a saved chart; published source authority is checked separately", Lifecycle: "active", Denial: Conceal},
	{Resource: "metric_chart", Action: "read_sources", contextTarget: tenantContextTarget, Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Resolve live project membership or installation grants for each selected source, then apply type and field policy", Lifecycle: "active", Denial: Omit},
	{Resource: "metric_digest", Action: "read_space_board", contextTarget: spaceContextTarget, Parent: "space", Subjects: Installation, InstallationScope: workItemsRead, Policy: "Only the leased digest chart command can resolve its exact space-public board in the same transaction", Lifecycle: "active", Denial: Conceal},
	{Resource: "metric_chart", Action: "read", Parent: "view, board or work item", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Read chart owner and authorized sources and fields", Lifecycle: "active", Denial: Omit},
	{Resource: "metric_snapshot", Action: "read", Parent: "metric_chart", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current access and valid historical publication proof", Lifecycle: "retained", Denial: Conceal, Execution: "Public rendering is an audience boundary with separate publisher authority"},
	{Resource: "work_time", Action: "write_own", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Own entry on a visible, editable work item. New entries also require current type and node tracking eligibility", Lifecycle: "active", Denial: Forbid},
	{Resource: "team_workload", Action: "read", Parent: "project", Subjects: Member, Policy: "Explicitly configured team workload access", Lifecycle: "active", Denial: Omit},
	{Resource: "automation_rule", Action: "manage", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Current direct project administrator", Lifecycle: "active", Denial: Forbid, Execution: "Management identity does not confer runtime installation authority"},
	{Resource: "automation_run", Action: "execute", Parent: "automation_rule", Subjects: Process | Installation, InstallationScope: workItemsWrite, Policy: "Current installed actor and authorized command arguments", Lifecycle: "queued and eligible", Denial: Forbid, Execution: "Revalidate installation and project grant at execution"},
	{Resource: "member_notification", Action: "read", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Current recipient and retained content subject to current visibility", Lifecycle: "retained", Denial: Omit},
	{Resource: "member_notification", Action: "acknowledge", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Current recipient and current source visibility", Lifecycle: "retained", Denial: Conceal, Execution: "Recheck recipient and source access under the write locks"},
	{Resource: "member_notification_preferences", Action: "read", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Active members read their own notification preferences", Lifecycle: "default or saved", Denial: Forbid},
	{Resource: "member_notification_preferences", Action: "update", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Active members change their own notification preferences", Lifecycle: "default or saved", Denial: Forbid, Execution: "Recheck membership under the directory lock and match the expected revision"},
	{Resource: "notification_channel", Action: "list_choices", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Direct project administrator can list enabled channels in the home space", Lifecycle: "enabled", Denial: Forbid},
	{Resource: "notification_channel", Action: "manage", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Current tenant member and effective space administrator", Lifecycle: "enabled or disabled", Denial: Forbid},
	{Resource: "notification_channel", Action: "publish", Parent: "project", Subjects: Process, Policy: "Current publisher authority and project-public output boundary", Lifecycle: "pending or retryable", Denial: Omit, Execution: "Recompute projected public content before external delivery"},
	{Resource: "event_subscription", Action: "manage", contextTarget: projectContextTarget, Parent: "project", Subjects: humanOrApp, InstallationScope: eventsManage, Policy: "Both tenant and direct project administrator roles, or the owning installation with a current grant", Lifecycle: "active grant generation", Denial: Conceal},
	{Resource: "event_feed", Action: "read", contextTarget: projectContextTarget, Parent: "event_subscription", Subjects: humanOrApp, InstallationScope: eventsRead, Policy: "Tenant and direct project administrator or current installation grant. Project the authorized event audience and both link endpoints", Lifecycle: "retention and grant generation", Denial: Omit},
	{Resource: "webhook_delivery", Action: "send", Parent: "event_subscription", Subjects: Process, Policy: "Current subscription, audience, project grant and projected body", Lifecycle: "leased", Denial: Omit, Execution: "Reauthorize with the live projection before network send"},
	{Resource: "webhook_delivery", Action: "replay", contextTarget: projectContextTarget, Parent: "event_subscription", Subjects: humanOrApp, InstallationScope: eventsManage, Policy: "Same administrator or current installation authority as subscription management and an eligible event", Lifecycle: "eligible recent failure", Denial: Conceal, Execution: "Refresh route and compare captured and current body"},
	{Resource: "global_search", Action: "query", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: humanOrApp, categoryInstallationScopes: [2]string{projectsRead, workItemsRead}, Policy: "Per-category scope and current row, field and container visibility before scoring, count and projection", Lifecycle: "active or eligible archived", Denial: Omit},
	{Resource: "global_search", Action: "suggest", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: humanOrApp, categoryInstallationScopes: [2]string{projectsRead, workItemsRead}, Policy: "Title-only projection under the same current visibility rules", Lifecycle: "active", Denial: Omit},
	{Resource: "recent_item", Action: "read", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Current user's recent items with live target access", Lifecycle: "retained and visible now", Denial: Omit},
	{Resource: "recent_item", Action: "mark", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Current member and current target access", Lifecycle: "active", Denial: Conceal, Execution: "Explicit member command records access"},
	{Resource: "record_batch", Action: "cancel", Parent: "project", Subjects: Member, Policy: "Project read access and the member who created the batch", Lifecycle: "queued or running", Denial: Conceal, Execution: "Lock the batch and end its lease. A group in progress is rolled back"},
	{Resource: "record_batch", Action: "create", Parent: "project", Subjects: Member, Policy: "Project write access, or project administrator or editor to delete", Lifecycle: "active project", Denial: Forbid, Execution: "Store the member and the items. The worker checks every item again"},
	{Resource: "record_batch", Action: "execute", Parent: "project", Subjects: Process, Policy: "Process claims a due batch and reauthorizes the member who created it", Lifecycle: "queued or running", Denial: Forbid, Execution: "Apply the rules of the direct batch operations to every item under the project write lock"},
	{Resource: "record_batch", Action: "read", Parent: "project", Subjects: Member, Policy: "Project read access and the member who created the batch", Lifecycle: "not expired", Denial: Conceal},
	{Resource: "record_export", Action: "cancel", Parent: "project", Subjects: Member, Policy: "Project read access and the member who created the export", Lifecycle: "not expired", Denial: Conceal, Execution: "Lock the export, end its lease and give up its file"},
	{Resource: "record_export", Action: "create", Parent: "project", Subjects: Member, Policy: "Project read access and current readable columns", Lifecycle: "active project", Denial: Forbid, Execution: "Store the member. The worker checks export grants and visibility again"},
	{Resource: "record_export", Action: "download", Parent: "project", Subjects: Member, Policy: "Project read access and the member who created the export", Lifecycle: "ready and not expired", Denial: Conceal, Execution: "Compare the current row, export and field access with the file before signing a short-lived address"},
	{Resource: "record_export", Action: "execute", Parent: "project", Subjects: Process, Policy: "Process claims a queued export and reauthorizes the member who created it", Lifecycle: "queued or running", Denial: Forbid, Execution: "Read rows, export grants and fields with the current access of the member in one snapshot"},
	{Resource: "record_export", Action: "read", Parent: "project", Subjects: Member, Policy: "Project read access and the member who created the export", Lifecycle: "not expired", Denial: Conceal},
	{Resource: "record_import", Action: "apply", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access and the session initiator" + updateImportScope, Lifecycle: "pending, or previously queued for exact replay", Denial: Conceal, Execution: "Check the preview proof and current type access under lock. Recheck ownership and scopes on replay"},
	{Resource: "record_import", Action: "cancel", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access and the session initiator or direct project administrator" + updateImportScope, Lifecycle: "retained, while cancelable for mutation", Denial: Conceal, Execution: "Lock the session before cancellation"},
	{Resource: "record_import", Action: "create", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access, current type access and writable column policy" + updateImportScope, Lifecycle: "active project and enabled type for creation", Denial: Forbid, Execution: "Check type create permission for create mode and retain the initiating identity"},
	{Resource: "record_import", Action: "errors", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access and the session initiator or direct project administrator" + updateImportScope, Lifecycle: "retained", Denial: Conceal, Execution: "Recheck current item visibility before showing stored update diagnostics"},
	{Resource: "record_import", Action: "execute", Parent: "project", Subjects: humanOrApp | Process, InstallationScope: workItemsWrite, Policy: "Process reauthorizes the originating member or installation" + updateImportScope, Lifecycle: "queued or running", Denial: Forbid, Execution: "Recheck grants and captured scopes per batch. Updates require both update and batch update permission and a matching row digest"},
	{Resource: "record_import", Action: "mapping", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access, the session initiator and current type access" + updateImportScope, Lifecycle: "pending and unqueued", Denial: Conceal, Execution: "Lock session and revalidate columns and mapping revision"},
	{Resource: "record_import", Action: "preview", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access, the session initiator and current type access" + updateImportScope, Lifecycle: "pending and unqueued", Denial: Conceal, Execution: "Check type create permission for creation and both update and batch update permission for updates"},
	{Resource: "record_import", Action: "read", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access and the session initiator or direct project administrator" + updateImportScope, Lifecycle: "retained", Denial: Conceal, Execution: "Project columns under current grants"},
	{Resource: "record_import", Action: "template", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access, work item type create permission and writable column policy", Lifecycle: "active project and enabled type", Denial: Forbid, Execution: "Project only writable columns for the current identity"},
	{Resource: "space", Action: "manage", contextTarget: spaceContextTarget, Parent: "tenant", Subjects: Member, Policy: "Current effective space administrator", Lifecycle: "active", Denial: Forbid},
	{Resource: "project_definition", Action: "manage", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Current direct project administrator or effective home space administrator", Lifecycle: "active", Denial: Forbid, Execution: "Recheck the effective administrator after locking before a write"},
	{Resource: "project_definition", Action: "publish", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Project configuration administrator, including authorized space administrator", Lifecycle: "draft", Denial: Forbid, Execution: "Preview checks proposed definition, apply locks and verifies revision, replay rechecks actor"},
	{Resource: "project_template", Action: "manage", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Authorized template or space administrator", Lifecycle: "active or explicitly trashed", Denial: Forbid, Execution: "Preview and apply recheck source and target independently"},
	{Resource: "configuration_audit", Action: "read_project", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Current direct project administrator", Lifecycle: "current or retained history", Denial: Conceal},
	{Resource: "configuration_audit", Action: "read_space", contextTarget: spaceContextTarget, Parent: "space", Subjects: Member, Policy: "Current effective space administrator", Lifecycle: "current or retained history", Denial: Conceal},
	{Resource: "node_attempt", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Parent visibility plus node-specific restrictions for details", Lifecycle: "current or retained", Denial: Omit},
	{Resource: "record_node_task", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Visible active parent and tasks, plus access to the current owning node when bound", Lifecycle: "active", Denial: Omit},
	{Resource: "record_node_task", Action: "change_binding", contextTarget: projectContextTarget, Parent: "work_item", Subjects: humanOrApp, InstallationScope: workItemsWrite, AdditionalInstallationScope: workItemsRead, Policy: "Current read and update access to the parent and task, plus current and destination node access", Lifecycle: "active", Denial: Forbid, Execution: "Compare the binding revision under lock and preserve task ownership"},
	{Resource: "record_node_personal_plan", Action: "read", contextTarget: projectContextTarget, Parent: "node_attempt", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Visible active parent and current node, with per-person schedule projection", Lifecycle: "active", Denial: Omit},
	{Resource: "record_plan", Action: "read", contextTarget: projectContextTarget, Parent: "work_item", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current visibility at each returned record and node", Lifecycle: "current plan or retained baseline", Denial: Omit},
	{Resource: "record_plan", Action: "apply_pending_date_rules", contextTarget: projectContextTarget, Parent: "work_item", Subjects: Member, Policy: "Active tenant topology administrator and direct administrator of every project in the complete affected scope", Lifecycle: "active work item", Denial: Forbid, Execution: "Confirm the currently reviewed workflow and bindings, lock and recheck the complete scope, then apply and clear the pending state atomically"},
	{Resource: "review_issue", Action: "read", contextTarget: projectContextTarget, Parent: "node_attempt", Subjects: humanOrApp, InstallationScope: workItemsRead, Policy: "Current and pinned node read plus issue and element visibility", Lifecycle: "current or retained", Denial: Omit},
	{Resource: "permission_preview", Action: "explain", contextTarget: projectContextTarget, Parent: "project", Subjects: Member, Policy: "Direct project administrator", Lifecycle: "active", Denial: Forbid, Execution: "Explicit administrator preview of a specified member"},
	{Resource: "record_plan_schedule", Action: "apply", Parent: "project", Subjects: Member, Policy: "Live active tenant administrator and direct administrator of each named project with current affected endpoint authority. For a change to one activity in a single plan, also a project editor with update access to every activity that moves", Lifecycle: "active", Denial: Forbid, Execution: "Lock tenant and projects, then compare the reviewed preview proof before mutation. For an editor, activities and links that they cannot see are treated as absent"},
	{Resource: "record_plan_schedule", Action: "discover", Parent: "project", Subjects: Member, Policy: "Live active tenant administrator and direct administrator of the initiating and every returned project", Lifecycle: "active", Denial: Forbid, Execution: "Inaccessible peer yields a topology outcome without partial coordinates or contents"},
	{Resource: "record_plan_schedule", Action: "preview", Parent: "project", Subjects: Member, Policy: "Live active tenant administrator and direct administrator of each named project with current affected endpoint authority. For a change to one activity in a single plan, also a project editor with update access to every activity that moves", Lifecycle: "active", Denial: Forbid, Execution: "Evaluate the complete graph within the read snapshot, or for an editor the part that they can see"},
	{Resource: "record_plan_schedule", Action: "undo", Parent: "project", Subjects: Member, Policy: "Original active tenant administrator who directly administers the initiation project and every named project, or the original editor for a change to one activity in a single plan", Lifecycle: "retained", Denial: Forbid, Execution: "Check receipt anchor before payload, then recheck current endpoint authority before mutation or replay"},
	{Resource: "review_element", Action: "change", Parent: "node_attempt", Subjects: Member, Policy: "Trim and Add require live tenant administration and direct administration of the named project before evaluating the binding, dependencies or conditions", Lifecycle: "current active attempt", Denial: Forbid},
	{Resource: "member_access_token", Action: "manage", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Active members manage their own tokens. Active tenant administrators can inspect or revoke other tokens and issue read-only agent tokens", Lifecycle: "active issuance or retained metadata", Denial: Forbid, Execution: "Only the person can issue their own human token. Issuance and revocation recheck the caller under the directory and linked-account locks. Agent tokens are restricted to explicitly approved reads within existing permissions"},
	{Resource: "member_work_time", Action: "read", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Active members read their own working time and absences. Active tenant administrators read any active tenant member's working time", Lifecycle: "active", Denial: Conceal},
	{Resource: "member_work_time", Action: "write", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "Active members replace their own working time and absences. Active tenant administrators replace any active tenant member's working time", Lifecycle: "active", Denial: Conceal, Execution: "Lock the tenant directory and member identities in canonical order, recheck caller and target authority, and compare expectedRevision under the row lock"},
	{Resource: "follower", Action: "list_personal", contextTarget: tenantContextTarget, Parent: "tenant", Subjects: Member, Policy: "An active member reads their own follows under current project and work item access", Lifecycle: "active or eligible archived", Denial: Omit},
	{Resource: "file_upload", Action: "create", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Current project write access and configured file and project limits", Lifecycle: "fixed expiry at creation (default 24 hours, maximum 7 days)", Denial: Forbid, Execution: "Recheck project access on each single or batch item replay"},
	{Resource: "file_upload", Action: "manage", Parent: "project", Subjects: humanOrApp, InstallationScope: workItemsWrite, Policy: "Project write access and original member or installation with unchanged project grant", Lifecycle: "inspect, sign parts, complete or cancel", Denial: Conceal},
}
