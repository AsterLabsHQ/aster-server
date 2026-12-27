package authz

import (
	"slices"
)

type ProcessEntry struct {
	Name     string
	Class    string
	Boundary string
}

const (
	serviceProcess = "service"
	workerProcess  = "worker"
	operator       = "operator"
	benchmark      = "benchmark"
)

var processEntries = []ProcessEntry{
	{"serve", serviceProcess, "Runtime database role and HTTP credential registry. Inline workflow workers are optional."},
	{"run-file-jobs", workerProcess, "Runtime database role and private object storage. Process authorized multipart sessions, verify content hashes and reclaim unbound files under fenced leases."},
	{"run-media-jobs", workerProcess, "Runtime database role, private storage and coordinator mTLS certificate. Process approved media recipes under fenced leases without direct runtime access."},
	{"run-workflow-jobs", workerProcess, "Runtime database role and private object storage. Reconcile cross-project plans, cross-space synchronization, workflow upgrades, type reuse, record imports, background exports, background batches and member node submissions from queue coordinates."},
	{"run-automation", workerProcess, "Runtime database role. Run event, deadline, recurring deadline, dwell, collection and metric digest work under current installation and publisher authority."},
	{"deliver-events", workerProcess, "Runtime database role and signing key. Recheck webhook subscription and channel audience at delivery. With SMTP configured, use the identity key to decrypt queued identity mail and recheck member preferences and visibility before sending notification mail."},
	{"relay-events", workerProcess, "Runtime database role and Kafka produce authority over the configured internal topic."},
	{"relay-messages", workerProcess, "Dedicated relay database role and Kafka produce authority over the destination topics of queued messages."},
	{"project-events", workerProcess, "Runtime database role and Kafka consume authority over the configured internal topic."},
	{"inspect-event-pipeline", operator, "Database read access and Kafka metadata access. Contains internal delivery and projection diagnostics."},
	{"file-lifecycle", operator, "Database read access to upload lifetimes. Prints lifecycle rules for an operator to apply separately."},
	{"rebuild-event-projection", operator, "Runtime database role. Rebuild internal activity projections from previously published event rows."},
	{"migrate", operator, "Database migration role with authority to own the application schema."},
	{"seed-demo", operator, "Development database owner or equivalent write role."},
	{"search-reindex", operator, "Runtime database role with search-document writes. Rebuild all sources or the named project."},
	{"create-tenant", operator, "Operator database write authority. Bootstraps the owner of an organization."},
	{"issue-password-setup", operator, "Operator database write authority. Issues a personal or managed account password setup credential."},
	{"set-account-contact", operator, "Operator database write authority. Records a verified personal account contact."},
	{"create-platform-admin", operator, "Operator database write authority. Establishes a personal platform administrator."},
	{"disable-sso-required", operator, "Operator database write authority. Ends the enforced sign-in of one organization when its service fails."},
	{"import-holidays", operator, "Operator database write authority and access to the supplied holiday calendar file."},
	{"bench-seed", benchmark, "Explicit benchmark database guard. Replaces seeded benchmark content."},
	{"bench-run", benchmark, "Explicit benchmark database guard. Reads fixture identities and optionally starts a local API."},
	{"bench-write", benchmark, "Explicit benchmark database guard. Runs benchmark writes and fixture workers."},
	{"bench-fast", benchmark, "Explicit benchmark database guard. Seeds S-scale fixtures and runs a short comparison."},
}

func ProcessEntries() []ProcessEntry {
	return slices.Clone(processEntries)
}

// WorkflowWorkerEntry describes a callback run by the shared workflow launcher.
type WorkflowWorkerEntry struct {
	Method   string
	Boundary string
}

func WorkflowWorkerEntries() []WorkflowWorkerEntry {
	return []WorkflowWorkerEntry{
		{"CleanupExpiredMemberSessions", "Delete only expired member sessions using a bounded maintenance batch"},
		{"CleanupExpiredAgentRuns", "Retire expired runtime attempts and time out agent runs in bounded batches"},
		{"CleanupExpiredRecordBatches", "Remove expired batches of work item changes using a bounded maintenance batch"},
		{"CleanupExpiredRecordExports", "Remove the files of canceled and expired exports, and expired exports, using a bounded maintenance batch"},
		{"CleanupExpiredRecordImports", "Release expired imports and remove expired preview payloads using a bounded maintenance batch"},
		{"CleanupOrphanedCommentFiles", "Retire files of deleted or purged comments in bounded batches"},
		{"NotifyDueWorkItems", "Remind current handlers of open work items that they can read, once for each due date"},
		{"RunNextCrossProjectNodeStart", "Reconcile plan work against current cross-project scheduling authority"},
		{"RunNextCrossSpaceSync", "Run approved cross-space synchronization against current grants and queue proof"},
		{"RunNextInvitationRoles", "Apply accepted organization invitation space and project role grants using the inviter's current rights"},
		{"RunNextProjectWorkflowUpgrade", "Apply eligible published workflow upgrades using current project state"},
		{"RunNextRecordBatch", "Change the work items of a due batch in groups with the current access of the member who created it"},
		{"RunNextRecordExport", "Write the file of a queued export with the current access of its owner. Store it privately under a fenced lease"},
		{"RunNextRecordImport", "Recheck the originating member or installation, captured application scopes and current project grants for every batch"},
		{"RunNextRecordNodeIntent", "Revalidate each originating member and exact node attempt before an atomic submission group. Keep waiting and worker diagnostics private."},
		{"RunNextStatusSpans", "Derive the time that work items spent in each status from the events of one project. Readers check visibility"},
		{"RunNextWorkItemTypeReuse", "Retry pending reuse under current source, target and approval state"},
	}
}
