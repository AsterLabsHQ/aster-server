package authz

import "slices"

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
	{"run-workflow-jobs", workerProcess, "Runtime database role. Reconcile cross-project plans, cross-space synchronization, workflow upgrades, type reuse, record imports and member node submissions from queue coordinates."},
	{"run-automation", workerProcess, "Runtime database role. Run event, deadline, recurring deadline, dwell, collection and metric digest work under current installation and publisher authority."},
	{"deliver-events", workerProcess, "Runtime database role and signing key. Recheck webhook subscription and channel audience at delivery."},
	{"relay-events", workerProcess, "Runtime database role and Kafka produce authority over the configured internal topic."},
	{"project-events", workerProcess, "Runtime database role and Kafka consume authority over the configured internal topic."},
	{"inspect-event-pipeline", operator, "Database read access and Kafka metadata access. Contains internal delivery and projection diagnostics."},
	{"rebuild-event-projection", operator, "Runtime database role. Rebuild internal activity projections from previously published event rows."},
	{"migrate", operator, "Database migration role with authority to own the application schema."},
	{"seed-demo", operator, "Development database owner or equivalent write role."},
	{"search-reindex", operator, "Runtime database role with search-document writes. Rebuild all sources or the named project."},
	{"create-tenant", operator, "Operator database write authority. Bootstraps an administrator credential."},
	{"issue-password-setup", operator, "Operator database write authority. Issues a member password setup credential."},
	{"grant-tenant-admin", operator, "Operator database write authority. Grants tenant administrator status."},
	{"grant-platform-admin", operator, "Operator database write authority. Grants platform administrator status."},
	{"import-holidays", operator, "Operator database write authority and access to the supplied holiday calendar file."},
	{"bind-member-oidc", operator, "Operator database write authority. Binds a known member to a validated issuer and subject."},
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
		{"CleanupExpiredRecordImports", "Release expired imports and remove expired preview payloads using a bounded maintenance batch"},
		{"CleanupWorkItemAttachments", "Recycle expired unbound or detached attachment objects in bounded batches"},
		{"RunNextCrossProjectNodeStart", "Reconcile plan work against current cross-project scheduling authority"},
		{"RunNextCrossSpaceSync", "Run approved cross-space synchronization against current grants and queue proof"},
		{"RunNextProjectWorkflowUpgrade", "Apply eligible published workflow upgrades using current project state"},
		{"RunNextRecordImport", "Recheck the originating member or installation, captured application scopes and current project grants for every batch"},
		{"RunNextRecordNodeIntent", "Revalidate each originating member and exact node attempt before an atomic submission group. Keep waiting and worker diagnostics private."},
		{"RunNextWorkItemTypeReuse", "Retry pending reuse under current source, target and approval state"},
	}
}
