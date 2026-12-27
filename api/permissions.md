# Authorization catalog

Generated from the backend catalogs with `go generate ./internal/server`.

HTTP credentials control entry to the handler. Domain policies control which objects, fields and operations are available. The permission points below describe decisions at the domain boundary. Equal HTTP credentials do not imply equal object access.

## Permission points

| Resource | Action | Parent | Subjects | Installation scope | Default policy | Lifecycle | Denial | Preview, apply and replay |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| agent_run | answer | work_item | member | — | Triggering human with current access | active | forbidden | Check revision, open question and delegation before requeueing the same run |
| agent_run | ask | work_item | agent-delegated | — | Active delegated attempt with the ask_human tool | active | concealed | Revalidate the run credential, current lease, participants and source in the question transaction. Release the attempt on success |
| agent_run | comment_add | work_item | agent-delegated | — | Both participants may comment on the run item with the comment_add tool | active | forbidden | Recheck the credential, lease and tool in the write transaction. Replay within the same run |
| agent_run | control | work_item | member | — | Triggering human or direct project administrator with current access | active | forbidden | Check revision, authority and state. Resume only after cleanup and renewed permission checks |
| agent_run | read | work_item | member | — | Direct human project member with current work item visibility | retained | concealed | Recheck parent visibility on every page. Only the triggering member can see the manual instruction |
| agent_run | record_patch | work_item | agent-delegated | — | Both participants may apply the exact patch to the assigned run item with the record_patch tool | active | forbidden | Recheck the credential, lease, execution mode, tool and agent revision in the write transaction |
| agent_run | record_read | work_item | agent-delegated | — | Active delegated attempt with the record_read tool | active | concealed | Read only the data visible to both the agent and the triggering member in the run project |
| agent_run | record_search | work_item | agent-delegated | — | Active delegated attempt with the record_search tool | active | omitted | Apply both participants' visibility in the run project before ordering and paging |
| agent_run | start | work_item | member | — | Direct human project editor or administrator and an eligible agent with work item access | active | forbidden | Recheck permissions on manual retries. Execute requires the agent to be the sole assignee. Record rejected assignments and mentions as failed runs |
| agent_runtime | claim | tenant | runtime | — | Registered runtime bound to a compatible queued run | active | forbidden | Check organization and agent capacity in the claim transaction. Only replay a still valid claim to the same instance |
| agent_runtime | execute | tenant | runtime | — | Current owner of a live attempt | active | concealed | Lock and recheck the runtime, attempt and lease before starting, rotating or renewing. Never replay a run credential |
| agent_runtime | heartbeat | tenant | runtime | — | Registered runtime instance with current credential | active | forbidden | Recheck the runtime and return stop instructions for reported attempts. Never acquire or renew ownership from a report |
| agent_runtime | inspect | tenant | runtime | — | Registered owner of this exact attempt | retained | concealed | Recheck the registered instance and key epoch. Return status only, without secrets, business input or successor attempts |
| agent_runtime | register | tenant | runtime | — | Active runtime credential for this organization | active | forbidden | Lock the runtime and bind one instance to its current key epoch. Registration cannot take over another instance |
| agent_runtime | report | tenant | runtime | — | Registered owner of the exact attempt | active | concealed | Recheck the lease and current authority for activity, usage and terminal writes. Replay only minimal receipts |
| agent_runtime | stop | tenant | runtime | — | Registered owner of a released attempt | retained | concealed | Only record process exit for the original instance and attempt |
| application | manage | tenant | member | — | Current tenant administrator, with separate installation and scope checks | active or retained as applicable | forbidden | Registration, installation approval, rotation and uninstall validate current state |
| application_project_grant | manage | project | member | — | Current tenant and direct project administrator, with the active installation in that tenant | active installation and project | forbidden | Lock the directory, linked actor account and tenant grant before the project and installation. Editors need an explicit grant for automation assignment. Removing access revokes dependent subscriptions |
| automation_rule | manage | project | member | — | Current direct project administrator | active | forbidden | Management identity does not confer runtime installation authority |
| automation_run | execute | automation_rule | installation, process | work_items:write | Current installed actor and authorized command arguments | queued and eligible | forbidden | Revalidate installation and project grant at execution. Assignment also requires the saved assignment grant generation, a current project administrator as publisher and the triggering work item |
| comment | read | work_item | member | — | Reader can read parent work item. Lists retain a deleted root as an empty placeholder while it has live replies | live or placeholder | omitted | — |
| comment | write | work_item | member | — | Current readable work item and project comment write access for comments, replies and reactions. Editing or deleting a comment requires authorship or applicable moderation | active | forbidden | — |
| configuration_audit | read_project | project | member | — | Current direct project administrator | current or retained history | concealed | — |
| configuration_audit | read_space | space | member | — | Current effective space administrator | current or retained history | concealed | — |
| deliverable | publish | node_attempt | member, installation | work_items:write | Node, target and field or relation publication policy | current active attempt | forbidden | — |
| deliverable | read | node_attempt | member, installation | work_items:read | Current readable work item and deliverable endpoints, plus conclusion policy | current or retained | omitted | — |
| development_link | read | work_item | member, installation | work_items:read | Current readable work item | retained | concealed | — |
| development_link | write | work_item | member, installation | work_items:write | Project write access or an editor grant, and each readable active work item | active | concealed | — |
| event_feed | read | event_subscription | member, installation | events:read | Tenant and direct project administrator or current installation grant. Project the authorized event audience and both link endpoints | retention and grant generation | omitted | — |
| event_subscription | manage | project | member, installation | events:manage | Both tenant and direct project administrator roles, or the owning installation with a current grant | active grant generation | concealed | — |
| file_upload | create | project | member, installation | work_items:write | Current project write access and configured file and project limits | fixed expiry at creation (default 24 hours, maximum 7 days) | forbidden | Recheck project access on each single or batch item replay |
| file_upload | manage | project | member, installation | work_items:write | Project write access and original member or installation with unchanged project grant | inspect, sign parts, complete or cancel | concealed | — |
| follower | list_personal | tenant | member | — | An active member reads their own follows under current project and work item access | active or eligible archived | omitted | — |
| follower | read | work_item | member | — | Current readable work item and active eligible followers | retained | omitted | — |
| follower | write | work_item | member | — | Self, or authorized administrator acting for an eligible reader | active | forbidden | — |
| global_search | query | tenant | member, installation | projects:read or work_items:read | Per-category scope and current row, field and container visibility before scoring, count and projection | active or eligible archived | omitted | — |
| global_search | suggest | tenant | member, installation | projects:read or work_items:read | Title-only projection under the same current visibility rules | active | omitted | — |
| member_access_token | manage | tenant | member | — | Active members manage their own tokens. Active tenant administrators can inspect or revoke other tokens and issue read-only agent tokens | active issuance or retained metadata | forbidden | Only the person can issue their own human token. Issuance and revocation recheck the caller under the directory and linked-account locks. Agent tokens are restricted to explicitly approved reads within existing permissions |
| member_handover | create | project | member | — | Current human direct project administrator for two human project members, with an active successor | active project | forbidden | Lock directory, both members, linked accounts and project, recheck the preview hash and queue the first 5000 eligible items on record_batch |
| member_handover | preview | project | member | — | Current human direct project administrator for two human project members, with an active successor | active project | forbidden | Count matching open assignments and visible blockers in one read snapshot. Hidden items contribute only to the hidden count |
| member_notification | acknowledge | tenant | member | — | Current recipient and current source visibility | retained | concealed | Recheck recipient and source access under the write locks |
| member_notification | read | tenant | member | — | Current recipient and retained content subject to current visibility | retained | omitted | — |
| member_notification_preferences | read | tenant | member | — | Active members read their own notification preferences | default or saved | forbidden | — |
| member_notification_preferences | update | tenant | member | — | Active members change their own notification preferences | default or saved | forbidden | Recheck membership under the directory lock and match the expected revision |
| member_work_time | read | tenant | member | — | Active members read their own working time and absences. Active tenant administrators read any active tenant member's working time | active | concealed | — |
| member_work_time | write | tenant | member | — | Active members replace their own working time and absences. Active tenant administrators replace any active tenant member's working time | active | concealed | Lock the tenant directory and member identities in canonical order, recheck caller and target authority, and compare expectedRevision under the row lock |
| metric_board | edit | project | member | — | Current project administrator or eligible board collaborator; access and lifecycle operations may require administration | active or eligible soft deleted | forbidden | Recheck the parent and board under existing write locks |
| metric_board | edit_space | space | member | — | Current space administrator or eligible board collaborator; access and lifecycle operations may require administration | active or eligible soft deleted | forbidden | Recheck the parent and board under existing write locks |
| metric_board | lookup | tenant | member, installation | work_items:read | Admit the subject before resolving the board home; live container and board access are checked separately | active | concealed | — |
| metric_board | read | project | member, installation | work_items:read | Current project and board access. Installations may read project-visible boards with a live project grant | active | concealed | — |
| metric_board | read_space | space | member | — | Current effective space membership and board access | active or eligible soft deleted | concealed | — |
| metric_chart | read | view, board or work item | member, installation | work_items:read | Read chart owner and authorized sources and fields | active | omitted | — |
| metric_chart | read_panorama_host | space | installation | work_items:read | A current installation may resolve a public shared host for a saved chart; published source authority is checked separately | active | concealed | — |
| metric_chart | read_sources | project | member, installation | work_items:read | Resolve live project membership or installation grants for each selected source, then apply type and field policy | active | omitted | — |
| metric_digest | read_space_board | space | installation | work_items:read | Only the leased digest chart command can resolve its exact space-public board in the same transaction | active | concealed | — |
| metric_snapshot | read | metric_chart | member, installation | work_items:read | Current access and valid historical publication proof | retained | concealed | Public rendering is an audience boundary with separate publisher authority |
| node_attempt | act | work_item | member | — | Current attempt, parent visibility, transition access, assigned or delegated authority and declared submission profile | current active attempt | forbidden | Admission-only preview, immutable receipt and atomic reauthorization at execution |
| node_attempt | act_from_notification | work_item | member | — | Node submission scope plus a signed notification for the same current recipient and attempt | active attempt or retained receipt | concealed | Validate current source and signature in the same admission transaction |
| node_attempt | assign | work_item | member | — | Node assignment or explicit delegation granted by current rules | current active attempt | forbidden | — |
| node_attempt | read | work_item | member | — | Parent visibility plus node-specific restrictions for details | current or retained | omitted | — |
| node_attempt | withdraw_intent | work_item | member | — | Current project writer and original submission member | retained receipt | concealed | Serialize withdrawal with execution and return the original receipt |
| notification_channel | list_choices | project | member | — | Direct project administrator can list enabled channels in the home space | enabled | forbidden | — |
| notification_channel | manage | space | member | — | Current tenant member and effective space administrator | enabled or disabled | forbidden | — |
| notification_channel | publish | project | process | — | Current publisher authority and project-public output boundary | pending or retryable | omitted | Recompute projected public content before external delivery |
| panorama_view | edit | space | member | — | Current container edit access and separate source operation authority | active | forbidden | Save and remove validate source scope and current revision |
| panorama_view | manage_access | space | member | — | Current space administrator of a shared view | active | forbidden | Recheck home space administration under the write lock |
| panorama_view | read | space | member | — | View access and distinct current permissions on each source | active | omitted | — |
| panorama_view | read_deleted | space | member | — | Personal owner or shared view administrator with current space access | soft deleted | concealed | — |
| panorama_view | restore | space | member | — | Personal owner or shared view administrator with current space access | soft deleted | concealed | Recheck the current space and tombstone under the write lock |
| permission_preview | explain | project | member | — | Direct project administrator | active | forbidden | Explicit administrator preview of a specified member |
| plan_topology | manage | tenant | member | — | Direct tenant administrator may inspect complete plan dependency incidence; the command separately checks access to each named target. A project editor who may update the target can add an edge inside the project, and learns only whether it closes a cycle | active | forbidden | Resolve topology authority and keep the grant stable before reading private graph state for a mutation |
| project | manage | space | member | — | Current project administrator or space administrator where expressly supported | active | forbidden | — |
| project | read | space | member, installation | projects:read | Active project member or current installation grant | active | concealed | — |
| project_access_request | decide | project | member | — | Current direct project administrator or effective space administrator other than the applicant | pending | concealed | Recheck authority, status and revision under lock. Grant viewer or editor without lowering an existing role |
| project_access_request | read | project | member | — | Human applicant for own requests or current project or space administrator for review | active project | concealed | Check project visibility before exposing its name and scope each page to the member and view |
| project_access_request | submit | project | member | — | Human space member without project access where requests are enabled | active project | concealed | One pending request per applicant and project. Scope retries to the same member and project |
| project_access_request | withdraw | project | member | — | Human applicant for own pending request | pending | concealed | Recheck applicant, status and revision under lock |
| project_definition | manage | project | member | — | Current direct project administrator or effective home space administrator | active | forbidden | Recheck the effective administrator after locking before a write |
| project_definition | publish | project | member | — | Project configuration administrator, including authorized space administrator | draft | forbidden | Preview checks proposed definition, apply locks and verifies revision, replay rechecks actor |
| project_template | manage | space | member | — | Authorized template or space administrator | active or explicitly trashed | forbidden | Preview and apply recheck source and target independently |
| project_view | create | project | member | — | Eligible project member for personal settings or direct project administrator for shared settings | new | forbidden | Check current type and initial member and group grants before saving |
| project_view | delete | project | member | — | Personal owner or direct project administrator for a shared view | active | concealed | Recheck type and active view under the project write guard |
| project_view | edit | project | member | — | Owner or eligible shared view collaborator | active | forbidden | Access management requires separate authority |
| project_view | edit_membership | project | member | — | Addition requires active tenant and direct project administration. Removal uses current owner, administrator or collaborator authority on named readable work items | active | forbidden | Check the audience of additions and removals under the write lock |
| project_view | manage_access | project | member | — | Direct project administrator for a shared view | active | forbidden | Validate live group and member grants before changing access |
| project_view | query_schedule | project | member, installation | work_items:read | Current saved view access, criteria audience and read permission for every returned work item, schedule field, activity and dependency endpoint | active | concealed | Bind pagination to the authorized view, reader and parent coordinate, and project only authorized schedule data |
| project_view | query_tree | project | member, installation | work_items:read | Current saved view access and criteria audience, with work item and field read policies at every tree level | active | concealed | Bind pagination to the authorized view, reader and parent coordinate |
| project_view | read | project | member | — | Personal owner or shared scope with current effective access | active | concealed | — |
| project_view | read_deleted | project | member | — | Personal owner or authorized shared view administrator | soft deleted | concealed | — |
| project_view | restore | project | member | — | Personal owner or authorized shared view administrator with current type access | soft deleted | concealed | Recheck role, type and tombstone before restoring |
| recent_item | mark | tenant | member | — | Current member and current target access | active | concealed | Explicit member command records access |
| recent_item | read | tenant | member | — | Current user's recent items with live target access | retained and visible now | omitted | — |
| record_batch | cancel | project | member | — | Project read access and the member who created the batch | queued or running | concealed | Lock the batch and end its lease. A group in progress is rolled back |
| record_batch | create | project | member | — | Project write access, or project administrator or editor to delete | active project | forbidden | Store the member and the items. The worker checks every item again |
| record_batch | execute | project | process | — | Process claims a due batch and reauthorizes the member who created it | queued or running | forbidden | Apply the rules of the direct batch operations to every item under the project write lock. Handover groups also lock both participants and recheck direct project administration |
| record_batch | read | project | member | — | Project read access and the member who created the batch; handover rejections also require current human direct project administration and current row visibility | not expired | concealed | — |
| record_export | cancel | project | member | — | Project read access and the member who created the export | not expired | concealed | Lock the export, end its lease and give up its file |
| record_export | create | project | member | — | Project read access and current readable columns | active project | forbidden | Store the member. The worker checks export grants and visibility again |
| record_export | download | project | member | — | Project read access and the member who created the export | ready and not expired | concealed | Compare the current row, export and field access with the file before signing a short-lived address |
| record_export | execute | project | process | — | Process claims a queued export and reauthorizes the member who created it | queued or running | forbidden | Read rows, export grants and fields with the current access of the member in one snapshot |
| record_export | read | project | member | — | Project read access and the member who created the export | not expired | concealed | — |
| record_import | apply | project | member, installation | work_items:write | Project write access and the session initiator. Update mode also requires work_items:read for installations | pending, or previously queued for exact replay | concealed | Check the preview proof and current type access under lock. Recheck ownership and scopes on replay |
| record_import | cancel | project | member, installation | work_items:write | Project write access and the session initiator or direct project administrator. Update mode also requires work_items:read for installations | retained, while cancelable for mutation | concealed | Lock the session before cancellation |
| record_import | create | project | member, installation | work_items:write | Project write access, current type access and writable column policy. Update mode also requires work_items:read for installations | active project and enabled type for creation | forbidden | Check type create permission for create mode and retain the initiating identity |
| record_import | errors | project | member, installation | work_items:write | Project write access and the session initiator or direct project administrator. Update mode also requires work_items:read for installations | retained | concealed | Recheck current item visibility before showing stored update diagnostics |
| record_import | execute | project | member, installation, process | work_items:write | Process reauthorizes the originating member or installation. Update mode also requires work_items:read for installations | queued or running | forbidden | Recheck grants and captured scopes per batch. Updates require both update and batch update permission and a matching row digest |
| record_import | mapping | project | member, installation | work_items:write | Project write access, the session initiator and current type access. Update mode also requires work_items:read for installations | pending and unqueued | concealed | Lock session and revalidate columns and mapping revision |
| record_import | preview | project | member, installation | work_items:write | Project write access, the session initiator and current type access. Update mode also requires work_items:read for installations | pending and unqueued | concealed | Check type create permission for creation and both update and batch update permission for updates |
| record_import | read | project | member, installation | work_items:write | Project write access and the session initiator or direct project administrator. Update mode also requires work_items:read for installations | retained | concealed | Project columns under current grants |
| record_import | template | project | member, installation | work_items:write | Project write access, work item type create permission and writable column policy | active project and enabled type | forbidden | Project only writable columns for the current identity |
| record_node_personal_plan | read | node_attempt | member, installation | work_items:read | Visible active parent and current node, with per-person schedule projection | active | omitted | — |
| record_node_task | change_binding | work_item | member, installation | work_items:read + work_items:write | Current read and update access to the parent and task, plus current and destination node access | active | forbidden | Compare the binding revision under lock and preserve task ownership |
| record_node_task | read | work_item | member, installation | work_items:read | Visible active parent and tasks, plus access to the current owning node when bound | active | omitted | — |
| record_plan | apply_pending_date_rules | work_item | member | — | Active tenant topology administrator and direct administrator of every project in the complete affected scope | active work item | forbidden | Confirm the currently reviewed workflow and bindings, lock and recheck the complete scope, then apply and clear the pending state atomically |
| record_plan | read | work_item | member, installation | work_items:read | Current visibility at each returned record and node | current plan or retained baseline | omitted | — |
| record_plan_draft | edit | record_plan | member, installation | work_items:read + work_items:write | Project and record edit permission plus draft policy | draft | forbidden | Compare the authorized draft revision and merge permitted changes under the write guard |
| record_plan_draft | preview | record_plan | member | — | Live tenant administrator and direct project administrator | draft | forbidden | Evaluate the complete proposal without mutation |
| record_plan_draft | publish | record_plan | member | — | Live tenant administrator and direct project administrator with access to affected endpoints | draft | forbidden | Recheck complete operation authority and the preview proof under the write guard |
| record_plan_draft | read | record_plan | member, installation | work_items:read | Parent read and projection of authorized rows | draft | omitted | — |
| record_plan_draft | reset | record_plan | member | — | Direct project administrator with complete draft authority | draft | forbidden | Check complete authority before reading the current draft |
| record_plan_schedule | apply | project | member | — | Live active tenant administrator and direct administrator of each named project with current affected endpoint authority. For a change to one activity in a single plan, also a project editor with update access to every activity that moves | active | forbidden | Lock tenant and projects, then compare the reviewed preview proof before mutation. For an editor, activities and links that they cannot see are treated as absent |
| record_plan_schedule | discover | project | member | — | Live active tenant administrator and direct administrator of the initiating and every returned project | active | forbidden | Inaccessible peer yields a topology outcome without partial coordinates or contents |
| record_plan_schedule | preview | project | member | — | Live active tenant administrator and direct administrator of each named project with current affected endpoint authority. For a change to one activity in a single plan, also a project editor with update access to every activity that moves | active | forbidden | Evaluate the complete graph within the read snapshot, or for an editor the part that they can see |
| record_plan_schedule | undo | project | member | — | Original active tenant administrator who directly administers the initiation project and every named project, or the original editor for a change to one activity in a single plan | retained | forbidden | Check receipt anchor before payload, then recheck current endpoint authority before mutation or replay |
| review_element | change | node_attempt | member | — | Trim and Add require live tenant administration and direct administration of the named project before evaluating the binding, dependencies or conditions | current active attempt | forbidden | — |
| review_issue | raise | node_attempt | member | — | Eligible reviewer for the parent and issue operation | current active attempt | forbidden | — |
| review_issue | read | node_attempt | member, installation | work_items:read | Current and pinned node read plus issue and element visibility | current or retained | omitted | — |
| space | manage | tenant | member | — | Current effective space administrator | active | forbidden | — |
| space | read | tenant | member | — | Effective space membership including department grants | active | concealed | — |
| space_access_request | decide | space | member | — | Current eligible reviewer for the pending request | pending | concealed | Lock request and recheck role, state and revision |
| team_workload | read | project | member | — | Explicitly configured team workload access | active | omitted | — |
| tenant | manage | — | member | — | Direct tenant administrator | active | forbidden | Recheck management facts before mutation. Agent configuration and runtime credentials require a human administrator. Lock directory, member, account and role on writes and replays. Only browser sessions can mutate. Never replay a runtime secret |
| tenant | read | — | member | — | Active tenant membership | active | concealed | — |
| webhook_delivery | replay | event_subscription | member, installation | events:manage | Same administrator or current installation authority as subscription management and an eligible event | eligible recent failure | concealed | Refresh route and compare captured and current body |
| webhook_delivery | send | event_subscription | process | — | Current subscription, audience, project grant and projected body | leased | omitted | Reauthorize with the live projection before network send |
| work_item | batch_update | project | member, installation | work_items:write | Per-record read, update and batch permissions | active | forbidden | Single commands retain their own checks when applied in bulk |
| work_item | copy | project | member | — | Readable source work item, project write access, type create and writable initial fields; copying subtasks requires read and create access per visible subtask | active or archived source, new copy | forbidden | Lock source rows FOR SHARE in the same transaction without bumping source revision, skip hidden fields and subtasks without hints, drop invalid values with caller-readable field IDs, and create through the standard creation path |
| work_item | create | project | member, installation | work_items:read + work_items:write | Current project write access, type create and writable initial fields. Only members may supply a preset | new | forbidden | Validate proposed record and links. Replay uses current read and field policy |
| work_item | delete | project | member | — | Readable record and current delete policy, or direct project administration without one | active or archived as supported | concealed | Evaluate all dependencies. Only administrators learn which kind prevents the change |
| work_item | export | project | member, installation | work_items:read | Row read, export action and exportable field projection | active | omitted | — |
| work_item | move | project | member | — | Human member with write access to both projects, read and archive rights on the source and create rights on the target type | active source, new target | forbidden | Check both projects on preview and execution. Recheck the preview under lock and commit creation and termination together. Show each link only to readers of the other item |
| work_item | read | project | member, installation | work_items:read | Project scope, current type and row audience | active, or explicitly archived for eligible members | concealed | — |
| work_item | recover | project | member | — | Current visibility and recover policy, or direct project administration without one | soft deleted | concealed | Identify and lock retained record, then evaluate all dependencies. Only administrators learn which kind prevents the change |
| work_item | transition | project | member, installation | work_items:write | Row is readable and actor may perform the current transition | active, current flow revision | forbidden | Use live state, fixed workflow and proposed payload; automatic archive also needs the archive policy, or direct project administration without one, and a member |
| work_item | update | project | member, installation | work_items:read + work_items:write | Current read and write access, action and exact patch policy | active | forbidden | Recheck locked record and evaluate the proposed state |
| work_item_attachment | download | work_item | member, installation | work_items:read | Readable field file on an active item, or a live comment file for members who can read the active or archived item | mounted | concealed | — |
| work_item_field | read | work_item | member, installation | work_items:read | Current, historical or pinned field policy with current group and role facts | current, retained or flow pinned | omitted | — |
| work_item_field | write | work_item | member, installation | work_items:write | Field is readable and field write policy permits this patch | current or flow pinned | forbidden | Pinned field restrictions compose with current restrictions |
| work_item_history | read | work_item | member | — | Current readability of row, fields and related endpoints | retained | omitted | — |
| work_item_link | read | work_item on both ends | member, installation | work_items:read | Check both endpoints, definition and any authorized cross-scope path | active | omitted | — |
| work_item_link | write | work_item on both ends | member, installation | work_items:write | Authorized scope and exact endpoints under current relation rules | active | forbidden | Apply cardinality and concurrency rules. Ordinary capped positions require complete authority from a direct project administrator, an endpoint created in this transaction or the known singleton being replaced. A scoped hierarchy write requires an active and readable exact replay or a wholly staged hierarchy. Application replay, replacement and initial hierarchy links require work_items:read |
| work_item_preset | create | project | member | — | Project write access, type creation rights and readable, writable start values | new | forbidden | Check source visibility and copy eligible fields under lock |
| work_item_preset | delete | project | member | — | Creator with project write and type creation rights or project administrator | current | forbidden | Match the revision under the project lock |
| work_item_preset | read | project | member | — | Project members can read presets of visible types. Omit unreadable fields | current | concealed | — |
| work_item_preset | update | project | member | — | Creator with project write and type creation rights or project administrator | current | forbidden | Match the revision and preserve hidden values |
| work_time | write_own | work_item | member | — | Own entry on a visible, editable work item. New entries also require current type and node tracking eligibility | active | forbidden | — |

## HTTP entries

Only entries marked `member-token (human or agent)` accept agent member tokens. Other `member-token` entries require a human. Agent reads still require normal resource permissions. Runtime credentials are accepted only on the HTTPS runtime control routes. Run credentials allow HTTPS POST to the matching run's questions endpoint and to `/open/v1/agent-runtime/v1/mcp`. Each tool requires a live delegation and the configured tool grant. Both participants' permissions apply.

| Method | Path | Entry class | Allowed credentials | Installation scope alternatives |
| --- | --- | --- | --- | --- |
| GET | `/healthz` | public | anonymous | — |
| POST | `/oauth/token` | credential-exchange | installation-secret | — |
| GET | `/open/v1/account` | public | anonymous | — |
| GET | `/open/v1/account/contacts` | account-session | account-session | — |
| POST | `/open/v1/account/contacts` | account-session | account-session | — |
| DELETE | `/open/v1/account/contacts/{kind}/{value}` | account-session | account-session | — |
| GET | `/open/v1/account/enter` | public | anonymous | — |
| POST | `/open/v1/account/enter:issue` | account-session | account-session | — |
| GET | `/open/v1/account/invitations` | account-session | account-session | — |
| POST | `/open/v1/account/invitations/{invitationId}:accept` | account-session | account-session | — |
| POST | `/open/v1/account/invitations/{invitationId}:decline` | account-session | account-session | — |
| POST | `/open/v1/account/invitations:inspect` | public | anonymous | — |
| GET | `/open/v1/account/organizations` | account-session | account-session | — |
| POST | `/open/v1/account/organizations` | account-session | account-session | — |
| PUT | `/open/v1/account/password` | account-session | account-session | — |
| POST | `/open/v1/account/password-setup:complete` | credential-exchange | password-setup-token | — |
| POST | `/open/v1/account/password-setup:inspect` | credential-exchange | password-setup-token | — |
| POST | `/open/v1/account/password:reset` | credential-exchange | verification-code | — |
| DELETE | `/open/v1/account/session` | account-session | account-session | — |
| GET | `/open/v1/account/session` | account-session | account-session | — |
| POST | `/open/v1/account/session` | credential-exchange | password | — |
| POST | `/open/v1/account/session:by-code` | credential-exchange | verification-code | — |
| POST | `/open/v1/account/session:renew` | account-session | account-session | — |
| GET | `/open/v1/account/sign-in-options` | public | anonymous | — |
| POST | `/open/v1/account/verification-codes` | credential-exchange | anonymous, account-session | — |
| POST | `/open/v1/account:register` | credential-exchange | verification-code | — |
| POST | `/open/v1/agent-runtime/v1/claim` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/heartbeat` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/mcp` | agent-run | agent-run | — |
| GET | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/activities` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/finish` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/heartbeat` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/start` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/stopped` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/token:rotate` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/projects/{projectId}/runs/{runId}/attempts/{attempt}/usage` | agent-runtime | agent-runtime | — |
| POST | `/open/v1/agent-runtime/v1/register` | agent-runtime | agent-runtime | — |
| GET | `/open/v1/application-installations` | member-only | member-session, member-token | — |
| POST | `/open/v1/application-installations` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/application-installations/{installationId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/application-installations/{installationId}/projects` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/application-installations/{installationId}/projects/{projectId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/application-installations/{installationId}/projects/{projectId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/application-installations/{installationId}:rotate-secret` | member-only | member-session, member-token | — |
| GET | `/open/v1/applications` | member-only | member-session, member-token | — |
| POST | `/open/v1/applications` | member-only | member-session, member-token | — |
| GET | `/open/v1/auth/connections/{connectionId}/callback` | public | anonymous | — |
| GET | `/open/v1/auth/connections/{connectionId}:start` | public | anonymous | — |
| GET | `/open/v1/auth/enter` | public | anonymous | — |
| POST | `/open/v1/auth/enter:complete` | credential-exchange | sign-in-ticket | — |
| GET | `/open/v1/auth/methods` | public | anonymous | — |
| POST | `/open/v1/auth/password-setup:complete` | credential-exchange | password-setup-token | — |
| POST | `/open/v1/auth/password-setup:inspect` | credential-exchange | password-setup-token | — |
| DELETE | `/open/v1/auth/session` | session-optional | anonymous, member-session | — |
| GET | `/open/v1/auth/session` | session-only | member-session | — |
| POST | `/open/v1/auth/session` | credential-exchange | password | — |
| POST | `/open/v1/auth/session:renew` | session-only | member-session | — |
| POST | `/open/v1/cross-project-plan-schedules:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/cross-project-plan-schedules:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/cross-project-plan-schedules:undo` | member-only | member-session, member-token | — |
| GET | `/open/v1/event-types` | installation | member-session, member-token (human or agent), installation-token | none |
| GET | `/open/v1/holiday-calendars` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/holiday-calendars/{region}/{year}` | account-session | account-session | — |
| GET | `/open/v1/holiday-calendars/{region}/{year}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/holiday-calendars/{region}/{year}` | account-session | account-session | — |
| POST | `/open/v1/mcp` | member-token-only | member-token | — |
| GET | `/open/v1/me` | installation | member-session, member-token (human or agent), installation-token | none |
| GET | `/open/v1/me/followed-work-items` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/me/identity-links` | session-only | member-session | — |
| POST | `/open/v1/me/identity-links` | session-only | member-session | — |
| DELETE | `/open/v1/me/identity-links/{connectionId}` | session-only | member-session | — |
| GET | `/open/v1/me/notification-preferences` | member-only | member-session, member-token | — |
| PUT | `/open/v1/me/notification-preferences` | member-only | member-session, member-token | — |
| GET | `/open/v1/me/notifications` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/me/notifications/unread-count` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/me/notifications/{notificationId}/metric-digest` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/me/notifications/{notificationId}:read` | member-only | member-session, member-token | — |
| POST | `/open/v1/me/notifications:mark-all-read` | member-only | member-session, member-token | — |
| PUT | `/open/v1/me/password` | session-only | member-session | — |
| GET | `/open/v1/me/recent-items` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/me/recent-items` | member-only | member-session, member-token | — |
| GET | `/open/v1/me/sessions` | session-only | member-session | — |
| DELETE | `/open/v1/me/sessions/{sessionId}` | session-only | member-session | — |
| POST | `/open/v1/me/sessions:end-others` | session-only | member-session | — |
| DELETE | `/open/v1/metric-boards/{boardId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/metric-boards/{boardId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/metric-boards/{boardId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/metric-boards/{boardId}/access` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/metric-boards/{boardId}/access` | member-only | member-session, member-token | — |
| GET | `/open/v1/metric-boards/{boardId}/charts` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/metric-boards/{boardId}/charts` | member-only | member-session, member-token | — |
| GET | `/open/v1/metric-boards/{boardId}/charts/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/metric-boards/{boardId}/charts/{chartId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/metric-boards/{boardId}/charts/{chartId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/metric-boards/{boardId}/charts/{chartId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/metric-boards/{boardId}/charts/{chartId}:drilldown` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/metric-boards/{boardId}/charts/{chartId}:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/metric-boards/{boardId}/charts/{chartId}:restore` | member-only | member-session, member-token | — |
| POST | `/open/v1/metric-boards/{boardId}:restore` | member-only | member-session, member-token | — |
| GET | `/open/v1/metric-chart-snapshots/{snapshotId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/metric-chart-snapshots:history` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/metric-chart-snapshots:refresh` | member-only | member-session, member-token | — |
| POST | `/open/v1/metric-charts:export` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/my-work` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/my-work/time-entries` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/openapi.yaml` | public | anonymous | — |
| GET | `/open/v1/panorama-views` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/panorama-views` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/panorama-views/{viewId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/panorama-views/{viewId}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/panorama-views/{viewId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/panorama-views/{viewId}/access` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/panorama-views/{viewId}/access` | member-only | member-session, member-token | — |
| GET | `/open/v1/panorama-views/{viewId}/charts` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/panorama-views/{viewId}/charts` | member-only | member-session, member-token | — |
| GET | `/open/v1/panorama-views/{viewId}/charts/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/panorama-views/{viewId}/charts/{chartId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/panorama-views/{viewId}/charts/{chartId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/panorama-views/{viewId}/charts/{chartId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/panorama-views/{viewId}/charts/{chartId}:drilldown` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/panorama-views/{viewId}/charts/{chartId}:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/panorama-views/{viewId}/charts/{chartId}:restore` | member-only | member-session, member-token | — |
| POST | `/open/v1/panorama-views/{viewId}/metrics:drilldown` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/panorama-views/{viewId}/metrics:query` | member-only | member-session, member-token (human or agent) | — |
| PATCH | `/open/v1/panorama-views/{viewId}/records` | member-only | member-session, member-token | — |
| POST | `/open/v1/panorama-views/{viewId}/records:query` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/panorama-views/{viewId}/workload-navigation` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/panorama-views/{viewId}/workload-pin` | member-only | member-session, member-token | — |
| PUT | `/open/v1/panorama-views/{viewId}/workload-pin` | member-only | member-session, member-token | — |
| POST | `/open/v1/panorama-views/{viewId}/workload-timeline:query` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/planning-teams` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/planning-teams` | member-only | member-session, member-token | — |
| GET | `/open/v1/planning-teams/{teamId}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/planning-teams/{teamId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/platform/settings` | account-session | account-session | — |
| PUT | `/open/v1/platform/settings` | account-session | account-session | — |
| GET | `/open/v1/projects` | installation | member-session, member-token (human or agent), installation-token | projects:read |
| POST | `/open/v1/projects` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/recycle-bin/{projectId}:restore` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/access-availability` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/access-requests` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/access-requests` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/access-requests/{requestId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/access-requests/{requestId}:decide` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/access-requests/{requestId}:withdraw` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/agent-runs` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/agent-runs/{runId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/agent-runs/{runId}/activities` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/agent-runs/{runId}/attempts/{attempt}:confirm-stopped` | session-only | member-session | — |
| POST | `/open/v1/projects/{projectId}/agent-runs/{runId}/questions` | agent-run | agent-run | — |
| POST | `/open/v1/projects/{projectId}/agent-runs/{runId}/questions/{seq}:answer` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/agent-runs/{runId}:cancel` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/agent-runs/{runId}:resume` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/agent-runs/{runId}:suspend` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/automation-executors` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/automation-rules` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/projects/{projectId}/automation-rules/{ruleId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/automation-rules/{ruleId}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/automation-rules/{ruleId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-batches` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/automation-rules/{ruleId}/collection-preview` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/automation-rules/{ruleId}/revisions/{revision}` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/automation-rules/{ruleId}/runs` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/automation-rules/{ruleId}:pause` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/automation-rules/{ruleId}:preview` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/automation-templates` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/automation-templates/{presetId}:activate` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/business-lines` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/configuration` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/configuration` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/configuration-audit` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/configuration-audit/{eventId}` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/cross-project-date-rule-bindings` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/cross-project-date-rule-bindings` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/cross-space-field-bindings` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/cross-space-field-bindings` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/definition-draft` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/definition-draft` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/definition-draft:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/definition-draft:publish` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/definition-draft:simulate` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/definition-releases` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/definition-releases/{definitionRevision}` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/definition-releases/{definitionRevision}/workflow-upgrade` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/definition-releases/{definitionRevision}:restore-draft` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/definition-releases:compare` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/development-links:report` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/file-uploads` | installation | member-session, member-token, installation-token | work_items:write |
| DELETE | `/open/v1/projects/{projectId}/file-uploads/{uploadId}` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/file-uploads/{uploadId}` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/file-uploads/{uploadId}:complete` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/file-uploads/{uploadId}:sign-parts` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/file-uploads:batch` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/lifecycle` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/links` | installation | member-session, member-token, installation-token | work_items:write |
| DELETE | `/open/v1/projects/{projectId}/links/{relationId}/{sourceId}/{targetId}` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/links/{relationId}:replace` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/member-candidates` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/member-handovers` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/member-handovers:preview` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/members` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/projects/{projectId}/members/{memberId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/projects/{projectId}/members/{memberId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/metric-boards` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/metric-boards` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/metric-boards/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/notification-channels` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/permission-groups` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/permissions:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/plan-baselines:batch-create` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-batches` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/record-batches` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-batches/{batchId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-batches/{batchId}/rejections` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/record-batches/{batchId}:cancel` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-exports` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/record-exports` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-exports/{exportId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/record-exports/{exportId}:cancel` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/record-exports/{exportId}:download` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-import-template` | installation | member-session, member-token (human or agent), installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/record-imports` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/record-imports/{importId}` | installation | member-session, member-token (human or agent), installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/record-imports/{importId}/errors` | installation | member-session, member-token (human or agent), installation-token | work_items:write |
| PUT | `/open/v1/projects/{projectId}/record-imports/{importId}/mapping` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/record-imports/{importId}:apply` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/record-imports/{importId}:cancel` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/record-imports/{importId}:preview` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/record-node-intents/{intentId}:withdraw` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-presets` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/record-presets` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}/record-presets/{presetId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-presets/{presetId}` | member-only | member-session, member-token | — |
| PATCH | `/open/v1/projects/{projectId}/record-presets/{presetId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/record-recycle-bin/{recordId}:restore` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/record-schema` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/record-types/{typeId}/create-form` | installation | member-session, member-token (human or agent), installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates` | installation | member-session, member-token (human or agent), installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/record-types/{typeId}/cross-space-fields/{fieldId}/candidates` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/archived` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/records/batch-lifecycle:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-lifecycle:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-node-action:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-node-action:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-transition:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-transition:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-transition:targets` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/batch-update:apply` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/batch-update:preview` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/workflow-migrations:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/workflow-migrations:preview` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/agent-runs` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/attachments/{attachmentId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/charts` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/charts/{chartId}:drilldown` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/charts/{chartId}:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/comments` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/comments` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}` | member-only | member-session, member-token (human or agent) | — |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}/reactions/{key}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/comments/{commentId}/reactions/{key}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/cross-space-link-candidates` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/cross-space-links` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/cross-space-links` | installation | member-session, member-token, installation-token | work_items:write |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/cross-space-links/{linkId}` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/cross-space-related-view-create-options` | installation | member-session, member-token (human or agent), installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/detail-form` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/development-links` | installation | member-session, member-token, installation-token | work_items:read |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/development-links/{linkId}` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/followers` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/followers/{memberId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/history` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/link-candidates` | installation | member-session, member-token (human or agent), installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/links` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/links` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/node-flow` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/assignees` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-elements:add` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-elements:trim` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-issues` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}/review-issues` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:act` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}:actFromNotification` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/personal-plan` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/personal-plan` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/nodes/{nodeId}/tasks` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/plan` | member-only | member-session, member-token | — |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/plan/activity-dependencies` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/activity-revision` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/baselines` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/baselines` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/plan/baselines/{baselineId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/baselines:compare` | installation | member-session, member-token, installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules/pending:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-date-rules:apply-presets` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/plan/cross-project-dependencies` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/plan/date-rules` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/draft` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/plan/draft` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/draft:preview` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/draft:publish` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/draft:reset` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/plan/schedule-scope` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/plan/schedule:undo` | member-only | member-session, member-token | — |
| PATCH | `/open/v1/projects/{projectId}/records/{recordId}/plan/task-dependencies/{taskId}` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/settings` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}/create-options` | installation | member-session, member-token (human or agent), installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:attach` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}/sources/{viewSourceId}:preview-attach` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/related-views/{viewId}:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/rollups` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/sprint-report` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:apply` | installation | member-session, member-token, installation-token | work_items:write |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/task-templates/{templateId}:preview-schedule` | installation | member-session, member-token, installation-token | work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/tasks/{taskId}/node` | installation | member-session, member-token, installation-token | work_items:read + work_items:write |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/time-entries` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}/time-entries` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/records/{recordId}/time-entries/summary` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/projects/{projectId}/records/{recordId}/time-entries/{entryId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:archive` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:change-type` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:copy` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:freeze` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:move` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:move-sprint-items` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:preview-move` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:preview-type-change` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:restore` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:resume` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:terminate` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:unfreeze` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records/{recordId}:update-field-group` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:attachments` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:capabilities` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:changes` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:export` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records:group` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/records:query-history` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:rank` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/records:select` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/role-default-bindings` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/role-default-bindings` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/settings` | member-only | member-session, member-token | — |
| PUT | `/open/v1/projects/{projectId}/settings` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/sprints` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/task-templates` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/template-capture-preview` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/view-recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/view-recycle-bin/{viewId}:restore` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/views` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/views` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/projects/{projectId}/views/{viewId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/views/{viewId}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/views/{viewId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/views/{viewId}/access` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/projects/{projectId}/views/{viewId}/access` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/views/{viewId}/charts` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/views/{viewId}/charts` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/views/{viewId}/charts/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| PUT | `/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:drilldown` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/views/{viewId}/charts/{chartId}:restore` | member-only | member-session, member-token | — |
| PATCH | `/open/v1/projects/{projectId}/views/{viewId}/fixed-membership` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/views/{viewId}/records:query-schedule` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/projects/{projectId}/views/{viewId}/records:query-tree` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| GET | `/open/v1/projects/{projectId}/work-item-type-reuses` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects/{projectId}/work-item-type-reuses` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:approve` | member-only | member-session, member-token | — |
| POST | `/open/v1/projects/{projectId}/work-item-type-reuses/{reuseId}:detach` | member-only | member-session, member-token | — |
| GET | `/open/v1/projects/{projectId}/workload-source-options` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/projects/{projectId}/workspace` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/projects:preview` | member-only | member-session, member-token | — |
| POST | `/open/v1/records:query` | installation | member-session, member-token (human or agent), installation-token | work_items:read |
| POST | `/open/v1/search` | installation | member-session, member-token (human or agent), installation-token | work_items:read or projects:read |
| GET | `/open/v1/search:suggest` | installation | member-session, member-token (human or agent), installation-token | work_items:read or projects:read |
| GET | `/open/v1/spaces` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/recycle-bin/{spaceId}:restore` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/access-availability` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/access-policy` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/access-policy` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/access-requests` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/access-requests` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/access-requests/{requestId}` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/access-requests/{requestId}:decide` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/audit` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/audit/{eventId}` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/business-lines` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/business-lines` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/business-lines/{businessLineId}/node-grants` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/cross-space-relations` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/cross-space-relations` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/flows` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/nodes` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-grant` | member-only | member-session, member-token | — |
| PUT | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/flow-rules` | member-only | member-session, member-token | — |
| PUT | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/grant` | member-only | member-session, member-token | — |
| PUT | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-grant` | member-only | member-session, member-token | — |
| PUT | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/node-rules` | member-only | member-session, member-token | — |
| PUT | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/rule` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}/sync/{direction}/runs` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:accept` | member-only | member-session, member-token | — |
| POST | `/open/v1/spaces/{spaceId}/cross-space-relations/{relationId}:revoke` | member-only | member-session, member-token | — |
| POST | `/open/v1/spaces/{spaceId}/flow-metrics:query` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/incoming-work-item-type-reuses` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/lifecycle` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/member-candidates` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/members` | member-only | member-session, member-token (human or agent) | — |
| DELETE | `/open/v1/spaces/{spaceId}/members/{memberId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/spaces/{spaceId}/members/{memberId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/metric-boards` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/metric-boards` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/metric-boards/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/notification-channels` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/notification-channels` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/spaces/{spaceId}/notification-channels/{channelId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/notification-channels/{channelId}` | member-only | member-session, member-token (human or agent) | — |
| PATCH | `/open/v1/spaces/{spaceId}/notification-channels/{channelId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/panorama-view-recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/panorama-view-recycle-bin/{viewId}:restore` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/permission-groups` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/permission-groups/{groupId}/historical-usage` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/permission-groups/{groupId}/usage` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/settings` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/settings` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/system-user-group-departments` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/system-user-group-departments` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/user-group-departments` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/user-groups` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/user-groups` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/user-groups/{groupId}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/spaces/{spaceId}/user-groups/{groupId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/spaces/{spaceId}/workload-navigation` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}/workload-timeline:query` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/spaces/{spaceId}/workload-view-pins` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/spaces/{spaceId}:recycle` | member-only | member-session, member-token | — |
| GET | `/open/v1/subscriptions` | installation | member-session, member-token (human or agent), installation-token | events:manage |
| POST | `/open/v1/subscriptions` | installation | member-session, member-token, installation-token | events:manage |
| DELETE | `/open/v1/subscriptions/{subscriptionId}` | installation | member-session, member-token, installation-token | events:manage |
| GET | `/open/v1/subscriptions/{subscriptionId}/checkpoint` | installation | member-session, member-token (human or agent), installation-token | events:read |
| GET | `/open/v1/subscriptions/{subscriptionId}/deliveries` | installation | member-session, member-token (human or agent), installation-token | events:manage |
| POST | `/open/v1/subscriptions/{subscriptionId}/deliveries/{deliveryId}:redeliver` | installation | member-session, member-token, installation-token | events:manage |
| GET | `/open/v1/subscriptions/{subscriptionId}/events` | installation | member-session, member-token (human or agent), installation-token | events:read |
| POST | `/open/v1/subscriptions/{subscriptionId}:verify` | installation | member-session, member-token, installation-token | events:manage |
| GET | `/open/v1/templates` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/templates` | member-only | member-session, member-token | — |
| GET | `/open/v1/templates/drafts` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/templates/recycle-bin` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/templates/recycle-bin/{templateId}:restore` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/templates/{templateId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/templates/{templateId}/draft` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/templates/{templateId}/draft` | member-only | member-session, member-token | — |
| POST | `/open/v1/templates/{templateId}/draft:import-template` | member-only | member-session, member-token | — |
| POST | `/open/v1/templates/{templateId}/draft:preview-template-import` | member-only | member-session, member-token | — |
| POST | `/open/v1/templates/{templateId}/draft:publish` | member-only | member-session, member-token | — |
| POST | `/open/v1/templates/{templateId}/draft:simulate` | member-only | member-session, member-token | — |
| POST | `/open/v1/templates/{templateId}/draft:validate` | member-only | member-session, member-token | — |
| GET | `/open/v1/templates/{templateId}/releases` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/templates/{templateId}/releases/{revision}` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/templates/{templateId}/upgrade-projects` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/templates/{templateId}/upgrade-projects:apply` | member-only | member-session, member-token | — |
| POST | `/open/v1/templates/{templateId}/upgrade-projects:preview` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/tenant/agent-limits` | member-only | member-session, member-token | — |
| PUT | `/open/v1/tenant/agent-limits` | session-only | member-session | — |
| GET | `/open/v1/tenant/agent-runtimes` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/agent-runtimes` | session-only | member-session | — |
| GET | `/open/v1/tenant/agent-runtimes/{runtimeId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/agent-runtimes/{runtimeId}:revoke` | session-only | member-session | — |
| POST | `/open/v1/tenant/agent-runtimes/{runtimeId}:rotate` | session-only | member-session | — |
| GET | `/open/v1/tenant/agents` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/agents/{agentId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/tenant/agents/{agentId}` | session-only | member-session | — |
| GET | `/open/v1/tenant/domains` | session-only | member-session | — |
| POST | `/open/v1/tenant/domains` | session-only | member-session | — |
| DELETE | `/open/v1/tenant/domains/{domain}` | session-only | member-session | — |
| POST | `/open/v1/tenant/domains/{domain}:verify` | session-only | member-session | — |
| GET | `/open/v1/tenant/identity-connections` | session-only | member-session | — |
| POST | `/open/v1/tenant/identity-connections` | session-only | member-session | — |
| DELETE | `/open/v1/tenant/identity-connections/{connectionId}` | session-only | member-session | — |
| GET | `/open/v1/tenant/identity-connections/{connectionId}` | session-only | member-session | — |
| PUT | `/open/v1/tenant/identity-connections/{connectionId}` | session-only | member-session | — |
| POST | `/open/v1/tenant/identity-connections/{connectionId}:activate` | session-only | member-session | — |
| POST | `/open/v1/tenant/identity-connections/{connectionId}:disable` | session-only | member-session | — |
| POST | `/open/v1/tenant/identity-connections/{connectionId}:test` | session-only | member-session | — |
| GET | `/open/v1/tenant/invitations` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/invitations` | member-only | member-session, member-token | — |
| DELETE | `/open/v1/tenant/invitations/{invitationId}` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/invitations/{invitationId}:resend` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/members` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/tenant/members` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/members/{memberId}` | member-only | member-session, member-token (human or agent) | — |
| GET | `/open/v1/tenant/members/{memberId}/access-tokens` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/members/{memberId}/access-tokens` | session-only | member-session | — |
| DELETE | `/open/v1/tenant/members/{memberId}/access-tokens/{tokenId}` | member-only | member-session, member-token | — |
| PUT | `/open/v1/tenant/members/{memberId}/active` | member-only | member-session, member-token | — |
| PUT | `/open/v1/tenant/members/{memberId}/login` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/members/{memberId}/password-setup` | session-only | member-session | — |
| PUT | `/open/v1/tenant/members/{memberId}/profile` | member-only | member-session, member-token | — |
| PUT | `/open/v1/tenant/members/{memberId}/role` | session-only | member-session | — |
| GET | `/open/v1/tenant/members/{memberId}/work-time` | member-only | member-session, member-token | — |
| PUT | `/open/v1/tenant/members/{memberId}/work-time` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/organization-directory` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/tenant/organization-directory` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/permission-groups` | member-only | member-session, member-token (human or agent) | — |
| POST | `/open/v1/tenant/permission-groups` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/permission-groups/{groupId}` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/tenant/permission-groups/{groupId}` | member-only | member-session, member-token | — |
| GET | `/open/v1/tenant/sign-in-policy` | session-only | member-session | — |
| PUT | `/open/v1/tenant/sign-in-policy` | session-only | member-session | — |
| GET | `/open/v1/tenant/work-calendar` | member-only | member-session, member-token (human or agent) | — |
| PUT | `/open/v1/tenant/work-calendar` | member-only | member-session, member-token | — |
| POST | `/open/v1/tenant/work-calendar:preview` | member-only | member-session, member-token | — |

## Workers and operators

| Command | Entry class | Trust boundary |
| --- | --- | --- |
| `ones bench-fast` | benchmark | Explicit benchmark database guard. Seeds S-scale fixtures and runs a short comparison. |
| `ones bench-run` | benchmark | Explicit benchmark database guard. Reads fixture identities and optionally starts a local API. |
| `ones bench-seed` | benchmark | Explicit benchmark database guard. Replaces seeded benchmark content. |
| `ones bench-write` | benchmark | Explicit benchmark database guard. Runs benchmark writes and fixture workers. |
| `ones create-platform-admin` | operator | Operator database write authority. Establishes a personal platform administrator. |
| `ones create-tenant` | operator | Operator database write authority. Bootstraps the owner of an organization. |
| `ones deliver-events` | worker | Runtime database role and signing key. Recheck webhook subscription and channel audience at delivery. With SMTP configured, use the identity key to decrypt queued identity mail and recheck member preferences and visibility before sending notification mail. |
| `ones disable-sso-required` | operator | Operator database write authority. Ends the enforced sign-in of one organization when its service fails. |
| `ones file-lifecycle` | operator | Database read access to upload lifetimes. Prints lifecycle rules for an operator to apply separately. |
| `ones import-holidays` | operator | Operator database write authority and access to the supplied holiday calendar file. |
| `ones inspect-event-pipeline` | operator | Database read access and Kafka metadata access. Contains internal delivery and projection diagnostics. |
| `ones issue-password-setup` | operator | Operator database write authority. Issues a personal or managed account password setup credential. |
| `ones migrate` | operator | Database migration role with authority to own the application schema. |
| `ones project-events` | worker | Runtime database role and Kafka consume authority over the configured internal topic. |
| `ones rebuild-event-projection` | operator | Runtime database role. Rebuild internal activity projections from previously published event rows. |
| `ones relay-events` | worker | Runtime database role and Kafka produce authority over the configured internal topic. |
| `ones relay-messages` | worker | Dedicated relay database role and Kafka produce authority over the destination topics of queued messages. |
| `ones run-automation` | worker | Runtime database role. Run event, deadline, recurring deadline, dwell, collection and metric digest work under current installation and publisher authority. |
| `ones run-file-jobs` | worker | Runtime database role and private object storage. Process authorized multipart sessions, verify content hashes and reclaim unbound files under fenced leases. |
| `ones run-media-jobs` | worker | Runtime database role, private storage and coordinator mTLS certificate. Process approved media recipes under fenced leases without direct runtime access. |
| `ones run-workflow-jobs` | worker | Runtime database role and private object storage. Reconcile cross-project plans, cross-space synchronization, workflow upgrades, type reuse, record imports, background exports, background batches and member node submissions from queue coordinates. |
| `ones search-reindex` | operator | Runtime database role with search-document writes. Rebuild all sources or the named project. |
| `ones seed-demo` | operator | Development database owner or equivalent write role. |
| `ones serve` | service | Runtime database role and HTTP credential registry. Inline workflow workers are optional. |
| `ones set-account-contact` | operator | Operator database write authority. Records a verified personal account contact. |

### Workflow tasks

`ones run-workflow-jobs` and `ones serve` with inline workflow jobs enabled use the same launcher.

| Worker | Trust boundary |
| --- | --- |
| `CleanupExpiredAgentRuns` | Retire expired runtime attempts and time out agent runs in bounded batches |
| `CleanupExpiredMemberSessions` | Delete only expired member sessions using a bounded maintenance batch |
| `CleanupExpiredRecordBatches` | Remove expired batches of work item changes using a bounded maintenance batch |
| `CleanupExpiredRecordExports` | Remove the files of canceled and expired exports, and expired exports, using a bounded maintenance batch |
| `CleanupExpiredRecordImports` | Release expired imports and remove expired preview payloads using a bounded maintenance batch |
| `CleanupOrphanedCommentFiles` | Retire files of deleted or purged comments in bounded batches |
| `NotifyDueWorkItems` | Remind current handlers of open work items that they can read, once for each due date |
| `RunNextCrossProjectNodeStart` | Reconcile plan work against current cross-project scheduling authority |
| `RunNextCrossSpaceSync` | Run approved cross-space synchronization against current grants and queue proof |
| `RunNextInvitationRoles` | Apply accepted organization invitation space and project role grants using the inviter's current rights |
| `RunNextProjectWorkflowUpgrade` | Apply eligible published workflow upgrades using current project state |
| `RunNextRecordBatch` | Change the work items of a due batch in groups with the current access of the member who created it |
| `RunNextRecordExport` | Write the file of a queued export with the current access of its owner. Store it privately under a fenced lease |
| `RunNextRecordImport` | Recheck the originating member or installation, captured application scopes and current project grants for every batch |
| `RunNextRecordNodeIntent` | Revalidate each originating member and exact node attempt before an atomic submission group. Keep waiting and worker diagnostics private. |
| `RunNextStatusSpans` | Derive the time that work items spent in each status from the events of one project. Readers check visibility |
| `RunNextWorkItemTypeReuse` | Retry pending reuse under current source, target and approval state |
