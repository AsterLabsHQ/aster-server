package bench

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

const WriteTargetP95Ms = 300.0

// WriteBenchOptions configures `ones bench-write`.
type WriteBenchOptions struct {
	TenantSlug        string        // required for shared fixtures
	Scenarios         []string      // "single_project_50w", "multi_project_200w", or empty for both
	Duration          time.Duration // default 60s
	DrainTimeout      time.Duration // default 120s
	SingleWriters     int           // default 50
	MultiWriters      int           // default 200
	MultiProjectCount int           // default 50
	GitCommit         string
}

// OpLatencyStats reports latency percentiles and counts for a single write operation type.
type OpLatencyStats struct {
	Operation         string  `json:"operation"`
	Succeeded         int64   `json:"succeeded"`
	ExpectedConflicts int64   `json:"expectedConflicts"`
	Deadlocks         int64   `json:"deadlocks"`
	UnexpectedErrors  int64   `json:"unexpectedErrors"`
	P50Ms             float64 `json:"p50Ms"`
	P95Ms             float64 `json:"p95Ms"`
	P99Ms             float64 `json:"p99Ms"`
	AvgMs             float64 `json:"avgMs"`
	MaxMs             float64 `json:"maxMs"`
}

// LockWaitEntry aggregates sampled lock waits from pg_locks + pg_stat_activity.
type LockWaitEntry struct {
	LockType    string `json:"lockType"`
	Mode        string `json:"mode"`
	Relation    string `json:"relation"`
	WaitEvent   string `json:"waitEvent"`
	SampleCount int    `json:"sampleCount"`
	QuerySample string `json:"querySample"`
}

// ReconciliationResult verifies zero backlog and zero lost audit/outbox/notification events.
type ReconciliationResult struct {
	CommittedWrites              int64    `json:"committedWrites"`
	AuditEventsDelta             int64    `json:"auditEventsDelta"`
	OutboxEventsDelta            int64    `json:"outboxEventsDelta"`
	MentionNotificationsExpected int64    `json:"mentionNotificationsExpected"`
	MentionNotificationsDelta    int64    `json:"mentionNotificationsDelta"`
	AutomationRunsDelta          int64    `json:"automationRunsDelta"`
	AutomationNotificationsDelta int64    `json:"automationNotificationsDelta"`
	PendingAutomationOutbox      int64    `json:"pendingAutomationOutbox"`
	PendingNodeIntents           int64    `json:"pendingNodeIntents"`
	PendingChannelDeliveries     int64    `json:"pendingChannelDeliveries"`
	PendingWebhookDeliveries     int64    `json:"pendingWebhookDeliveries"`
	DrainDurationSeconds         float64  `json:"drainDurationSeconds"`
	Reconciled                   bool     `json:"reconciled"`
	Notes                        []string `json:"notes,omitempty"`
}

// WriteScenarioResult holds full results for one concurrent write load scenario.
type WriteScenarioResult struct {
	Name              string               `json:"name"`
	Label             string               `json:"label"`
	Writers           int                  `json:"writers"`
	ProjectCount      int                  `json:"projectCount"`
	DurationSeconds   float64              `json:"durationSeconds"`
	TargetP95Ms       float64              `json:"targetP95Ms"`
	TotalSucceeded    int64                `json:"totalSucceeded"`
	ThroughputOpsPerS float64              `json:"throughputOpsPerS"`
	OverallP50Ms      float64              `json:"overallP50Ms"`
	OverallP95Ms      float64              `json:"overallP95Ms"`
	OverallP99Ms      float64              `json:"overallP99Ms"`
	ExpectedConflicts int64                `json:"expectedConflicts"`
	Deadlocks         int64                `json:"deadlocks"`
	UnexpectedErrors  int64                `json:"unexpectedErrors"`
	SampleErrors      []string             `json:"sampleErrors,omitempty"`
	Operations        []OpLatencyStats     `json:"operations"`
	Reconciliation    ReconciliationResult `json:"reconciliation"`
	TopLockWaits      []LockWaitEntry      `json:"topLockWaits,omitempty"`
	LockSampleScope   string               `json:"lockSampleScope"`
	LockSampleTicks   int                  `json:"lockSampleTicks"`
	Passed            bool                 `json:"passed"`
}

// WriteBenchReport is the structured report written as Markdown + JSON for Step 3.
type WriteBenchReport struct {
	GeneratedAt     time.Time             `json:"generatedAt"`
	GitCommit       string                `json:"gitCommit"`
	Scale           string                `json:"scale"`
	Seed            int64                 `json:"seed"`
	TenantID        string                `json:"tenantId"`
	TenantSlug      string                `json:"tenantSlug"`
	DurationSeconds float64               `json:"durationSeconds"`
	Machine         MachineInfo           `json:"machine"`
	Scenarios       []WriteScenarioResult `json:"scenarios"`
}

type trackedRecord struct {
	id       string
	revision int64
	nodeID   string
	attempt  int
}

type projectWritePool struct {
	mu      sync.Mutex
	records []trackedRecord
}

func (p *projectWritePool) add(rec trackedRecord) {
	p.mu.Lock()
	if len(p.records) < 400 {
		p.records = append(p.records, rec)
	} else {
		// Replace an older entry in round-robin fashion to keep pool bounded.
		p.records[int(rec.revision)%len(p.records)] = rec
	}
	p.mu.Unlock()
}

func (p *projectWritePool) pick(r *rand.Rand) (trackedRecord, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.records) == 0 {
		return trackedRecord{}, false
	}
	return p.records[r.IntN(len(p.records))], true
}

func (p *projectWritePool) updateRevision(id string, rev int64, nodeID string, attempt int) {
	p.mu.Lock()
	for i := range p.records {
		if p.records[i].id == id {
			if rev > p.records[i].revision {
				p.records[i].revision = rev
			}
			if nodeID != "" {
				p.records[i].nodeID = nodeID
				p.records[i].attempt = attempt
			}
			break
		}
	}
	p.mu.Unlock()
}

// RunWriteBench validates that dsn points to ones_bench and executes the concurrent write load tests.
func RunWriteBench(ctx context.Context, dsn string, opts WriteBenchOptions) (WriteBenchReport, error) {
	if err := ValidateDSN(dsn); err != nil {
		return WriteBenchReport{}, err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return WriteBenchReport{}, fmt.Errorf("open benchmark database: %w", err)
	}
	defer db.Close()
	// Keep pool bounded well below Postgres max_connections=100 while serving up to 200 goroutines.
	db.SetMaxOpenConns(48)
	db.SetMaxIdleConns(24)
	db.SetConnMaxLifetime(15 * time.Minute)

	if err := db.PingContext(ctx); err != nil {
		return WriteBenchReport{}, fmt.Errorf("ping benchmark database: %w", err)
	}
	if err := VerifyDatabase(ctx, db); err != nil {
		return WriteBenchReport{}, err
	}
	return runWriteBenchOnDB(ctx, db, opts)
}

func runWriteBenchOnDB(ctx context.Context, db *sql.DB, opts WriteBenchOptions) (WriteBenchReport, error) {
	started := time.Now()
	if opts.Duration <= 0 {
		opts.Duration = 60 * time.Second
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = 120 * time.Second
	}
	if opts.SingleWriters <= 0 {
		opts.SingleWriters = 50
	}
	if opts.MultiWriters <= 0 {
		opts.MultiWriters = 200
	}
	if opts.MultiProjectCount <= 0 {
		opts.MultiProjectCount = 50
	}

	manifest, err := LoadManifest(ctx, db, opts.TenantSlug)
	if err != nil {
		return WriteBenchReport{}, fmt.Errorf("load bench manifest: %w", err)
	}
	machine, err := collectMachineInfo(ctx, db)
	if err != nil {
		return WriteBenchReport{}, fmt.Errorf("collect machine info: %w", err)
	}
	commit := opts.GitCommit
	if commit == "" {
		commit = detectGitCommit()
	}

	// Ensure automation_rule_progress rows exist for every seeded active rule so RunNextAutomation runs cleanly.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO automation_rule_progress (tenant_id, project_id, rule_id, rule_revision, last_position)
		SELECT rule.tenant_id, rule.project_id, rule.id, rule.current_revision,
			COALESCE((SELECT relay.stream_sequence FROM event_relay_queue relay
				JOIN event_outbox event ON (event.tenant_id, event.project_id, event.event_id) =
					(relay.tenant_id, relay.scope_id, relay.event_id)
				WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id) = (rule.tenant_id, 'project', rule.project_id)
					AND event.customer_visible ORDER BY relay.stream_sequence DESC LIMIT 1), 0)
		FROM automation_rules rule
		WHERE rule.tenant_id = $1 AND rule.deleted_at IS NULL
		ON CONFLICT DO NOTHING`, manifest.TenantID); err != nil {
		return WriteBenchReport{}, fmt.Errorf("ensure automation rule progress: %w", err)
	}

	type writeSpec struct {
		name       string
		label      string
		writers    int
		projectIDs []string
	}
	multiN := min(opts.MultiProjectCount, len(manifest.ProjectIDs))
	allSpecs := []writeSpec{
		{
			name:       "single_project_50w",
			label:      fmt.Sprintf("%d 并发写入者（单项目 %s）", opts.SingleWriters, manifest.LargestProjectID),
			writers:    opts.SingleWriters,
			projectIDs: []string{manifest.LargestProjectID},
		},
		{
			name:       "multi_project_200w",
			label:      fmt.Sprintf("%d 并发写入者（分散 %d 个项目）", opts.MultiWriters, multiN),
			writers:    opts.MultiWriters,
			projectIDs: manifest.ProjectIDs[:multiN],
		},
	}

	want := make(map[string]bool)
	for _, s := range opts.Scenarios {
		s = strings.TrimSpace(s)
		if s == "all" || s == "*" {
			want = nil
			break
		}
		if s != "" {
			want[s] = true
		}
	}

	var results []WriteScenarioResult
	for _, spec := range allSpecs {
		if len(want) > 0 && !want[spec.name] {
			continue
		}
		res, err := executeWriteScenario(ctx, db, manifest, spec.name, spec.label, spec.writers, spec.projectIDs, opts.Duration, opts.DrainTimeout)
		if err != nil {
			return WriteBenchReport{}, fmt.Errorf("write scenario %s: %w", spec.name, err)
		}
		results = append(results, res)
	}

	return WriteBenchReport{
		GeneratedAt:     time.Now().UTC(),
		GitCommit:       commit,
		Scale:           manifest.ScaleName,
		Seed:            manifest.Seed,
		TenantID:        manifest.TenantID,
		TenantSlug:      manifest.TenantSlug,
		DurationSeconds: time.Since(started).Seconds(),
		Machine:         machine,
		Scenarios:       results,
	}, nil
}

type writeCountersSnapshot struct {
	auditEvents          int64
	outboxEvents         int64
	mentionNotifications int64
	automationRuns       int64
	automationNotifs     int64
}

func snapshotWriteCounters(ctx context.Context, db *sql.DB, tenantID string, projectIDs []string) (writeCountersSnapshot, error) {
	var snap writeCountersSnapshot
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = ANY($2::text[])`,
		tenantID, projectIDs).Scan(&snap.auditEvents); err != nil {
		return snap, err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = ANY($2::text[])`,
		tenantID, projectIDs).Scan(&snap.outboxEvents); err != nil {
		return snap, err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM member_comment_mention_notifications WHERE tenant_id = $1 AND project_id = ANY($2::text[])`,
		tenantID, projectIDs).Scan(&snap.mentionNotifications); err != nil {
		return snap, err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM automation_runs WHERE tenant_id = $1 AND project_id = ANY($2::text[])`,
		tenantID, projectIDs).Scan(&snap.automationRuns); err != nil {
		return snap, err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM member_automation_notifications WHERE tenant_id = $1 AND project_id = ANY($2::text[])`,
		tenantID, projectIDs).Scan(&snap.automationNotifs); err != nil {
		return snap, err
	}
	return snap, nil
}

// Read all four counters in one PostgreSQL snapshot. Completing a node intent
// can enqueue automation in the same commit. Separate reads could miss both
// and stop workers early. Tenant-wide delivery counts include future retries.
func countPendingBacklog(ctx context.Context, db *sql.DB, tenantID string, projectIDs []string) (pendingAuto, pendingChan, pendingWebhook, pendingNodeIntents int64, err error) {
	err = db.QueryRowContext(ctx, `
		SELECT count(*),
			(SELECT count(*) FROM notification_channel_deliveries
			 WHERE tenant_id = $1 AND status IN ('pending','retrying','leased')),
			(SELECT count(*) FROM event_webhook_deliveries
			 WHERE tenant_id = $1 AND status IN ('pending','retrying','leased')),
			(SELECT count(*) FROM record_node_intents
			 WHERE tenant_id = $1 AND project_id = ANY($2::text[]) AND state = 'pending')
		FROM automation_rules rule
		JOIN automation_rule_revisions r ON (r.tenant_id, r.project_id, r.rule_id, r.revision)
			= (rule.tenant_id, rule.project_id, rule.id, rule.current_revision)
			AND rule.deleted_at IS NULL AND r.enabled
			AND r.trigger_event_type NOT IN ('work_item.date_reached', 'work_item.dwell_elapsed', 'automation.collection_scheduled', 'automation.recurring_scheduled')
		JOIN automation_rule_progress progress ON (progress.tenant_id, progress.project_id, progress.rule_id, progress.rule_revision)
			= (r.tenant_id, r.project_id, r.rule_id, r.revision)
		JOIN event_outbox event ON (event.tenant_id, event.project_id, event.event_type)
			= (r.tenant_id, r.project_id, r.trigger_event_type)
			AND event.customer_visible
		JOIN event_relay_queue relay ON
			(relay.tenant_id, relay.scope_kind, relay.scope_id, relay.event_id) =
			(event.tenant_id, 'project', event.project_id, event.event_id)
			AND relay.stream_sequence > progress.last_position
		JOIN audit_events audit ON audit.id = event.event_id
		WHERE rule.tenant_id = $1 AND rule.project_id = ANY($2::text[])
			AND `+outbox.EventOriginSQL+`
			AND (r.trigger_event_type <> 'work_item.created'
				OR COALESCE((r.trigger->>'includeImported')::boolean, false)
				OR COALESCE(audit.details->>'origin', '') <> 'import')`,
		tenantID, projectIDs).Scan(&pendingAuto, &pendingChan, &pendingWebhook, &pendingNodeIntents)
	return pendingAuto, pendingChan, pendingWebhook, pendingNodeIntents, err
}

type opBucket struct {
	mu                sync.Mutex
	latenciesMs       []float64
	succeeded         int64
	expectedConflicts int64
	deadlocks         int64
	unexpectedErrors  int64
	sampleErrors      []string
}

func (b *opBucket) recordSuccess(d time.Duration) {
	ms := float64(d.Microseconds()) / 1000.0
	b.mu.Lock()
	b.succeeded++
	b.latenciesMs = append(b.latenciesMs, ms)
	b.mu.Unlock()
}

func (b *opBucket) recordError(err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		b.mu.Lock()
		b.deadlocks++
		if len(b.sampleErrors) < 5 {
			b.sampleErrors = append(b.sampleErrors, "DEADLOCK: "+err.Error())
		}
		b.mu.Unlock()
		return
	}
	var domainErr *errs.Error
	if errors.As(err, &domainErr) && domainErr.Status == 409 {
		b.mu.Lock()
		b.expectedConflicts++
		b.mu.Unlock()
		return
	}
	b.mu.Lock()
	b.unexpectedErrors++
	if len(b.sampleErrors) < 10 {
		b.sampleErrors = append(b.sampleErrors, err.Error())
	}
	b.mu.Unlock()
}

func (b *opBucket) stats(name string) OpLatencyStats {
	b.mu.Lock()
	lats := slices.Clone(b.latenciesMs)
	s := OpLatencyStats{
		Operation:         name,
		Succeeded:         b.succeeded,
		ExpectedConflicts: b.expectedConflicts,
		Deadlocks:         b.deadlocks,
		UnexpectedErrors:  b.unexpectedErrors,
	}
	b.mu.Unlock()
	if len(lats) > 0 {
		slices.Sort(lats)
		s.P50Ms = percentile(lats, 50)
		s.P95Ms = percentile(lats, 95)
		s.P99Ms = percentile(lats, 99)
		s.MaxMs = lats[len(lats)-1]
		var sum float64
		for _, v := range lats {
			sum += v
		}
		s.AvgMs = sum / float64(len(lats))
	}
	return s
}

func executeWriteScenario(ctx context.Context, db *sql.DB, m Manifest, name, label string, writers int, projectIDs []string, duration, drainTimeout time.Duration) (WriteScenarioResult, error) {
	automations := projectproviders.NewAutomationService(db)

	// Drain any leftover automation events before taking baseline counters.
	for i := 0; i < 200; i++ {
		progressed, err := automations.RunNextAutomation(ctx)
		if err != nil || !progressed {
			break
		}
	}

	txManager := platformdb.NewTxManager(db)
	workItems := providers.NewWorkItemService(txManager, providers.NewCrossSpaceService(db).Hooks())
	nodeCompletion := nodecomplete.New(txManager, workItems)
	adminWorkItemActor := m.Admin

	// Pre-seed per-project writable pools with a few freshly created requirement-node-flow records
	// so writers can immediately update, transition nodes, and comment from t=0 without empty pools.
	pools := make(map[string]*projectWritePool, len(projectIDs))
	for _, pid := range projectIDs {
		pool := &projectWritePool{}
		pools[pid] = pool
		// Seed 3 active node-flow records per project before snapshot so baseline counters are clean.
		for j := 0; j < 3; j++ {
			rec, err := workItems.CreateRecord(ctx, adminWorkItemActor, pid, workitembiz.CreateWorkItemInput{
				TypeID:     "requirement",
				WorkflowID: "requirement-node-flow",
				Title:      fmt.Sprintf("Write Bench Seed %s-%d", pid, j),
				Values: map[string]json.RawMessage{
					"requirement_priority": json.RawMessage(`"normal"`),
					"requirement_category": json.RawMessage(`"feature"`),
					"requirement_score":    json.RawMessage(`500`),
				},
				AssigneeIDs: []string{m.Admin.MemberID()},
				RoleAssignments: map[string][]string{
					"requirement-planner":   {m.Admin.MemberID()},
					"requirement-developer": {m.RestrictedMember.MemberID()},
				},
			}, "")
			if err != nil {
				return WriteScenarioResult{}, fmt.Errorf("pre-seed record in %s: %w", pid, err)
			}
			pool.add(trackedRecord{id: rec.ID, revision: rec.Revision, nodeID: "plan", attempt: 1})
		}
	}
	// Drain automation events generated by the pre-seed records before snapshotting baseline.
	for i := 0; i < len(projectIDs)*10; i++ {
		progressed, err := automations.RunNextAutomation(ctx)
		if err != nil || !progressed {
			break
		}
	}

	beforeSnap, err := snapshotWriteCounters(ctx, db, m.TenantID, projectIDs)
	if err != nil {
		return WriteScenarioResult{}, fmt.Errorf("snapshot before counters: %w", err)
	}

	buckets := map[string]*opBucket{
		"create_record":   {},
		"update_record":   {},
		"node_submission": {},
		"comment_mention": {},
	}
	var mentionExpected atomic.Int64

	// Start background workers (automation execution + notification delivery) and pg_locks sampler.
	workerCtx, stopWorkers := context.WithCancel(ctx)
	var workerWG sync.WaitGroup

	// 2 automation worker goroutines
	planningSvc := providers.NewPlanningService(txManager, nil)
	planningSvc.BindWorkItemWriter(workItems.Writer())
	for w := 0; w < 2; w++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for workerCtx.Err() == nil {
				advanced, err := automations.RunNextAutomation(workerCtx)
				if err != nil && workerCtx.Err() == nil {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				advancedJob, _ := planningSvc.RunNextCrossProjectNodeStart(workerCtx)
				advancedIntent, _ := nodeCompletion.RunNextRecordNodeIntent(workerCtx)
				if !advanced && !advancedJob && !advancedIntent {
					select {
					case <-workerCtx.Done():
					case <-time.After(25 * time.Millisecond):
					}
				}
			}
		}()
	}

	// Notification & webhook delivery worker goroutine
	channels := projectproviders.NewNotificationService(txManager, notification.ChannelConfig{}, planning.LoadRegionalHolidayLookupTx, workItems.Pipeline())
	channelSender := notification.NewNotificationChannelSender()
	platform := openplatform.NewService(txManager)
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		for workerCtx.Err() == nil {
			chanAdv, _ := channels.RunNextNotificationChannelDelivery(workerCtx, channelSender)
			job, _ := platform.LeaseWebhookDelivery(workerCtx)
			if !chanAdv && job == nil {
				select {
				case <-workerCtx.Done():
				case <-time.After(50 * time.Millisecond):
				}
			}
		}
	}()

	// Lock wait sampler goroutine (samples pg_locks + pg_stat_activity every 100ms)
	samplerCtx, stopSampler := context.WithCancel(ctx)
	type lockKey struct {
		lockType, mode, relation, waitEvent, query string
	}
	var lockMu sync.Mutex
	lockCounts := make(map[lockKey]int)
	var lockTicks int
	var samplerWG sync.WaitGroup
	samplerWG.Add(1)
	go func() {
		defer samplerWG.Done()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-samplerCtx.Done():
				return
			case <-ticker.C:
				rows, err := db.QueryContext(samplerCtx, `
					SELECT COALESCE(l.locktype, ''), COALESCE(l.mode, ''),
						COALESCE(l.relation::regclass::text, ''), COALESCE(a.wait_event, ''),
						left(regexp_replace(COALESCE(a.query, ''), '\s+', ' ', 'g'), 180)
					FROM pg_stat_activity a
					LEFT JOIN pg_locks l ON l.pid = a.pid AND NOT l.granted
					WHERE a.datname = current_database()
					  AND a.pid <> pg_backend_pid()
					  AND (a.wait_event_type = 'Lock' OR l.granted IS FALSE)`)
				if err != nil {
					continue
				}
				lockMu.Lock()
				lockTicks++
				for rows.Next() {
					var k lockKey
					if scanErr := rows.Scan(&k.lockType, &k.mode, &k.relation, &k.waitEvent, &k.query); scanErr == nil {
						lockCounts[k]++
					}
				}
				lockMu.Unlock()
				rows.Close()
			}
		}
	}()

	// Run concurrent writers for `duration`.
	runStarted := time.Now()
	loadDeadline := runStarted.Add(duration)
	var writerWG sync.WaitGroup

	for w := 0; w < writers; w++ {
		writerWG.Add(1)
		go func(workerID int) {
			defer writerWG.Done()
			rng := rand.New(rand.NewPCG(uint64(workerID+1), uint64(workerID+1)*0x9e3779b97f4a7c15))
			pid := projectIDs[workerID%len(projectIDs)]
			pool := pools[pid]
			actor := m.Admin
			mentionTarget := m.RestrictedMember.MemberID()
			if workerID%2 == 1 {
				actor = m.RestrictedMember
				mentionTarget = m.Admin.MemberID()
			}
			workItemActor := actor
			seq := 0
			for time.Now().Before(loadDeadline) && ctx.Err() == nil {
				seq++
				roll := rng.IntN(100)
				switch {
				case roll < 25:
					// Create work item (admin creates node-flow requirements with role assignments;
					// regular editor creates status-flow requirements without admin-only role overrides).
					createInput := workitembiz.CreateWorkItemInput{
						TypeID: "requirement",
						Title:  fmt.Sprintf("Load W%d-%d", workerID, seq),
						Values: map[string]json.RawMessage{
							"requirement_priority": json.RawMessage(`"high"`),
							"requirement_category": json.RawMessage(`"feature"`),
							"requirement_score":    json.RawMessage(fmt.Sprintf("%d", 100+rng.IntN(900))),
						},
						AssigneeIDs: []string{m.Admin.MemberID()},
					}
					isNodeRec := actor.MemberID() == m.Admin.MemberID()
					if isNodeRec {
						createInput.WorkflowID = "requirement-node-flow"
						createInput.RoleAssignments = map[string][]string{
							"requirement-planner":   {m.Admin.MemberID()},
							"requirement-developer": {m.RestrictedMember.MemberID()},
						}
					}
					t0 := time.Now()
					rec, err := workItems.CreateRecord(ctx, workItemActor, pid, createInput, "")
					d := time.Since(t0)
					if err != nil {
						buckets["create_record"].recordError(err)
					} else {
						buckets["create_record"].recordSuccess(d)
						if isNodeRec {
							pool.add(trackedRecord{id: rec.ID, revision: rec.Revision, nodeID: "plan", attempt: 1})
						}
					}

				case roll < 55:
					// Update fields on an existing record
					rec, ok := pool.pick(rng)
					if !ok {
						continue
					}
					scoreRaw := json.RawMessage(fmt.Sprintf("%d", 100+rng.IntN(900)))
					t0 := time.Now()
					updated, err := workItems.UpdateRecord(ctx, workItemActor, pid, rec.id, workitemdata.RecordValuesUpdateInput{
						Revision: rec.revision,
						Values: map[string]json.RawMessage{
							"requirement_score": scoreRaw,
						},
					})
					d := time.Since(t0)
					if err != nil {
						buckets["update_record"].recordError(err)
						// Refresh latest revision on stale_revision conflict so pool stays fresh.
						if latest, rErr := workItems.Record(ctx, m.Admin, pid, rec.id); rErr == nil {
							pool.updateRevision(rec.id, latest.Revision, "", 0)
						}
					} else {
						buckets["update_record"].recordSuccess(d)
						pool.updateRevision(rec.id, updated.Revision, "", 0)
					}

				case roll < 75:
					// Node flow transition (plan -> implement confirm, or implement -> plan return)
					rec, ok := pool.pick(rng)
					if !ok {
						continue
					}
					nodeActor := m.Admin
					nodeInput := workitemmodel.RecordNodeActionInput{
						Attempt: rec.attempt,
						Action:  "confirm",
					}
					if rec.nodeID == "implement" {
						nodeActor = m.RestrictedMember
						nodeInput.Action = "return"
						nodeInput.TargetNodeID = "plan"
						nodeInput.Reason = "bench return"
					}
					// The precondition belongs to the acting member, so resolve
					// the current round for that member outside the write timer.
					nodeWorkItemActor := nodeActor
					nodeFlow, err := workItems.RecordNodeSubmissionFlow(ctx, nodeWorkItemActor, pid, rec.id)
					if err != nil {
						buckets["node_submission"].recordError(err)
						continue
					}
					for _, node := range nodeFlow.Nodes {
						if node.NodeID == rec.nodeID && node.Attempt == rec.attempt {
							nodeInput.Revision = node.SubmissionRevision
							break
						}
					}
					if !nodeInput.Revision.Valid() {
						for _, attempt := range nodeFlow.Attempts {
							if attempt.InvalidatedAt == nil && attempt.State == "active" {
								pool.updateRevision(rec.id, nodeFlow.Revision, attempt.NodeID, attempt.Attempt)
							}
						}
						continue
					}
					// This bucket measures admission. The workflow worker runs
					// independently, so the receipt supplies no record revision.
					t0 := time.Now()
					_, err = workItems.EnqueueRecordNodeIntent(ctx, nodeWorkItemActor, pid, rec.id, rec.nodeID,
						rec.id+"."+string(nodeInput.Revision), nodeInput)
					duration := time.Since(t0)
					if err != nil {
						buckets["node_submission"].recordError(err)
					} else {
						buckets["node_submission"].recordSuccess(duration)
					}

				default:
					// Comment with @mention (author != mentionTarget => always creates mention notification)
					rec, ok := pool.pick(rng)
					if !ok {
						continue
					}
					commentSubject := actor.Subject
					commentActor := workitembiz.Actor{Subject: commentSubject, RequestID: actor.RequestID}
					t0 := time.Now()
					_, err := workItems.CreateRecordComment(ctx, commentActor, pid, rec.id, workitembiz.CreateRecordCommentInput{
						Body:             fmt.Sprintf("Load test comment W%d-%d @%s", workerID, seq, mentionTarget),
						MentionMemberIDs: []string{mentionTarget},
					}, "")
					d := time.Since(t0)
					if err != nil {
						buckets["comment_mention"].recordError(err)
					} else {
						buckets["comment_mention"].recordSuccess(d)
						mentionExpected.Add(1)
					}
				}
			}
		}(w)
	}

	writerWG.Wait()
	actualDuration := time.Since(runStarted)

	stopSampler()
	samplerWG.Wait()

	// Drain background automation and delivery workers until zero pending backlog or drainTimeout.
	drainStart := time.Now()
	drainDeadline := drainStart.Add(drainTimeout)
	var pendingAuto, pendingChan, pendingWebhook, pendingNodeIntents int64
	for time.Now().Before(drainDeadline) && ctx.Err() == nil {
		pendingAuto, pendingChan, pendingWebhook, pendingNodeIntents, err = countPendingBacklog(ctx, db, m.TenantID, projectIDs)
		if err != nil {
			break
		}
		if pendingAuto == 0 && pendingChan == 0 && pendingWebhook == 0 && pendingNodeIntents == 0 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	drainDur := time.Since(drainStart)

	stopWorkers()
	workerWG.Wait()
	if err != nil {
		return WriteScenarioResult{}, fmt.Errorf("sample pending backlog: %w", err)
	}

	afterSnap, err := snapshotWriteCounters(ctx, db, m.TenantID, projectIDs)
	if err != nil {
		return WriteScenarioResult{}, fmt.Errorf("snapshot after counters: %w", err)
	}
	pendingAuto, pendingChan, pendingWebhook, pendingNodeIntents, err = countPendingBacklog(ctx, db, m.TenantID, projectIDs)
	if err != nil {
		return WriteScenarioResult{}, fmt.Errorf("count final pending backlog: %w", err)
	}

	// Aggregate per-op and overall statistics.
	opOrder := []string{"create_record", "update_record", "node_submission", "comment_mention"}
	ops := make([]OpLatencyStats, 0, len(opOrder))
	var allLats []float64
	var totalOK, totalConflicts, totalDeadlocks, totalUnexpected int64
	var nodeAdmissions int64
	var sampleErrs []string

	for _, opName := range opOrder {
		b := buckets[opName]
		st := b.stats(opName)
		ops = append(ops, st)
		totalOK += st.Succeeded
		if opName == "node_submission" {
			nodeAdmissions = st.Succeeded
		}
		totalConflicts += st.ExpectedConflicts
		totalDeadlocks += st.Deadlocks
		totalUnexpected += st.UnexpectedErrors

		b.mu.Lock()
		allLats = append(allLats, b.latenciesMs...)
		for _, se := range b.sampleErrors {
			if len(sampleErrs) < 10 {
				sampleErrs = append(sampleErrs, fmt.Sprintf("[%s] %s", opName, se))
			}
		}
		b.mu.Unlock()
	}

	var p50, p95, p99 float64
	if len(allLats) > 0 {
		slices.Sort(allLats)
		p50 = percentile(allLats, 50)
		p95 = percentile(allLats, 95)
		p99 = percentile(allLats, 99)
	}

	auditDelta := afterSnap.auditEvents - beforeSnap.auditEvents
	outboxDelta := afterSnap.outboxEvents - beforeSnap.outboxEvents
	mentionDelta := afterSnap.mentionNotifications - beforeSnap.mentionNotifications
	autoRunsDelta := afterSnap.automationRuns - beforeSnap.automationRuns
	autoNotifsDelta := afterSnap.automationNotifs - beforeSnap.automationNotifs

	var nodeApplied int64
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM record_node_intents
        WHERE tenant_id=$1 AND project_id=ANY($2::text[]) AND accepted_at >= $3 AND state='applied'`,
		m.TenantID, projectIDs, runStarted).Scan(&nodeApplied)
	if err != nil {
		return WriteScenarioResult{}, fmt.Errorf("count committed node submissions: %w", err)
	}
	expectedCommitted := totalOK - nodeAdmissions + nodeApplied
	var reconNotes []string
	reconciled := true
	if auditDelta < expectedCommitted {
		reconciled = false
		reconNotes = append(reconNotes, fmt.Sprintf("audit_events delta (%d) < committed writes (%d)", auditDelta, expectedCommitted))
	}
	if outboxDelta < expectedCommitted {
		reconciled = false
		reconNotes = append(reconNotes, fmt.Sprintf("event_outbox delta (%d) < committed writes (%d)", outboxDelta, expectedCommitted))
	}
	if mentionDelta != mentionExpected.Load() {
		reconciled = false
		reconNotes = append(reconNotes, fmt.Sprintf("mention notifications delta (%d) != expected (%d)", mentionDelta, mentionExpected.Load()))
	}
	if pendingNodeIntents > 0 {
		reconciled = false
		reconNotes = append(reconNotes, fmt.Sprintf("pending node submission backlog = %d", pendingNodeIntents))
	}
	if pendingAuto > 0 {
		reconciled = false
		reconNotes = append(reconNotes, fmt.Sprintf("pending automation outbox backlog = %d", pendingAuto))
	}
	if pendingChan > 0 || pendingWebhook > 0 {
		reconciled = false
		reconNotes = append(reconNotes, fmt.Sprintf("pending deliveries: channel=%d webhook=%d", pendingChan, pendingWebhook))
	}

	// Build Top 10 lock waits list.
	lockMu.Lock()
	var topLocks []LockWaitEntry
	for k, cnt := range lockCounts {
		topLocks = append(topLocks, LockWaitEntry{
			LockType:    k.lockType,
			Mode:        k.mode,
			Relation:    k.relation,
			WaitEvent:   k.waitEvent,
			SampleCount: cnt,
			QuerySample: k.query,
		})
	}
	ticks := lockTicks
	lockMu.Unlock()
	slices.SortFunc(topLocks, func(a, b LockWaitEntry) int {
		if a.SampleCount > b.SampleCount {
			return -1
		}
		if a.SampleCount < b.SampleCount {
			return 1
		}
		return strings.Compare(a.QuerySample, b.QuerySample)
	})
	if len(topLocks) > 10 {
		topLocks = topLocks[:10]
	}

	passed := totalDeadlocks == 0 && totalUnexpected == 0 && p95 <= WriteTargetP95Ms && reconciled

	return WriteScenarioResult{
		Name:              name,
		Label:             label,
		Writers:           writers,
		ProjectCount:      len(projectIDs),
		DurationSeconds:   actualDuration.Seconds(),
		TargetP95Ms:       WriteTargetP95Ms,
		TotalSucceeded:    totalOK,
		ThroughputOpsPerS: float64(totalOK) / actualDuration.Seconds(),
		OverallP50Ms:      p50,
		OverallP95Ms:      p95,
		OverallP99Ms:      p99,
		ExpectedConflicts: totalConflicts,
		Deadlocks:         totalDeadlocks,
		UnexpectedErrors:  totalUnexpected,
		SampleErrors:      sampleErrs,
		Operations:        ops,
		Reconciliation: ReconciliationResult{
			CommittedWrites:              totalOK,
			AuditEventsDelta:             auditDelta,
			OutboxEventsDelta:            outboxDelta,
			MentionNotificationsExpected: mentionExpected.Load(),
			MentionNotificationsDelta:    mentionDelta,
			AutomationRunsDelta:          autoRunsDelta,
			AutomationNotificationsDelta: autoNotifsDelta,
			PendingAutomationOutbox:      pendingAuto,
			PendingNodeIntents:           pendingNodeIntents,
			PendingChannelDeliveries:     pendingChan,
			PendingWebhookDeliveries:     pendingWebhook,
			DrainDurationSeconds:         drainDur.Seconds(),
			Reconciled:                   reconciled,
			Notes:                        reconNotes,
		},
		TopLockWaits:    topLocks,
		LockSampleScope: "database",
		LockSampleTicks: ticks,
		Passed:          passed,
	}, nil
}
