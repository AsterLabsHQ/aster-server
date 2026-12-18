package bench

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

const (
	sq6Single = "single_project_50w"
	sq6Multi  = "multi_project_200w"
)

var sq6CustomerEvents = []string{
	"work_item.created", "work_item.updated", eventmodel.RecordAssigneesChangedEvent, eventmodel.RecordCommentMentionedEvent,
}

type SQ6SignoffReport struct {
	GitCommit         string            `json:"gitCommit"`
	Seed              int64             `json:"seed"`
	DatasetChecksum   string            `json:"datasetChecksum"`
	Scenario          string            `json:"scenario"`
	Volume            SQ6RecordVolume   `json:"volume"`
	ProjectsExercised int               `json:"projectsExercised"`
	Workers           int               `json:"workers"`
	Machine           MachineInfo       `json:"machine"`
	LoadSeconds       float64           `json:"loadSeconds"`
	DrainSeconds      float64           `json:"drainSeconds"`
	ReadOpsPerSecond  float64           `json:"readOpsPerSecond"`
	WriteOpsPerSecond float64           `json:"writeOpsPerSecond"`
	Read              OpLatencyStats    `json:"read"`
	Write             OpLatencyStats    `json:"write"`
	Operations        []OpLatencyStats  `json:"operations"`
	PoolWaitCount     int64             `json:"poolWaitCount"`
	PoolWaitSeconds   float64           `json:"poolWaitSeconds"`
	PGDeadlocks       int64             `json:"pgDeadlocks"`
	LockSampleTicks   int               `json:"lockSampleTicks"`
	TopLockWaits      []LockWaitEntry   `json:"topLockWaits"`
	SampleErrors      []string          `json:"sampleErrors,omitempty"`
	WorkerErrors      []string          `json:"workerErrors,omitempty"`
	Reconciliation    sq6Reconciliation `json:"reconciliation"`
	Passed            bool              `json:"passed"`
}

// RunSQ6Signoff runs one mixed workload against a fresh clone of the sealed
// SQ-6 fixture. The legacy write benchmark keeps its own workload and report.
func RunSQ6Signoff(ctx context.Context, dsn string, opts WriteBenchOptions) (SQ6SignoffReport, error) {
	if err := ValidateDSN(dsn); err != nil {
		return SQ6SignoffReport{}, err
	}
	if len(opts.Scenarios) != 1 || (opts.Scenarios[0] != sq6Single && opts.Scenarios[0] != sq6Multi) {
		return SQ6SignoffReport{}, errors.New("SQ-6 sign-off requires exactly one scenario per fresh fixture clone")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return SQ6SignoffReport{}, err
	}
	defer db.Close()
	db.SetMaxOpenConns(48)
	db.SetMaxIdleConns(24)
	db.SetConnMaxLifetime(15 * time.Minute)
	if err := VerifyDatabase(ctx, db); err != nil {
		return SQ6SignoffReport{}, err
	}
	observer, err := sql.Open("pgx", dsn)
	if err != nil {
		return SQ6SignoffReport{}, err
	}
	defer observer.Close()
	observer.SetMaxOpenConns(1)

	manifest, err := LoadManifest(ctx, db, opts.TenantSlug)
	if err != nil {
		return SQ6SignoffReport{}, err
	}
	volumes, err := LoadSQ6FixtureVolumes(ctx, db, manifest)
	if err != nil {
		return SQ6SignoffReport{}, err
	}
	checksum, err := computeDatasetChecksum(ctx, db, manifest.TenantID)
	if err != nil {
		return SQ6SignoffReport{}, err
	}
	machine, err := collectMachineInfo(ctx, db)
	if err != nil {
		return SQ6SignoffReport{}, err
	}
	scenario := opts.Scenarios[0]
	projectIDs := []string{manifest.LargestProjectID}
	volume, workers := volumes.SingleProject, opts.SingleWriters
	if scenario == sq6Multi {
		projectIDs = manifest.ProjectIDs
		volume, workers = volumes.MultiProject, opts.MultiWriters
		if opts.MultiProjectCount != 0 && opts.MultiProjectCount != len(projectIDs) {
			return SQ6SignoffReport{}, errors.New("multi_project_200w must exercise the entire fixture")
		}
	}
	report, err := executeSQ6Mixed(ctx, db, observer, manifest, projectIDs, scenario, workers, opts.Duration, opts.DrainTimeout)
	report.Seed, report.Volume, report.DatasetChecksum, report.Machine = manifest.Seed, volume, checksum, machine
	report.GitCommit = opts.GitCommit
	if report.GitCommit == "" {
		report.GitCommit = detectGitCommit()
	}
	return report, err
}

type sq6Load struct {
	workItems  *workitemdata.Service
	query      *queryworkitem.Service
	manifest   Manifest
	topics     map[string]sq6ProjectTargets
	scopes     []string
	requests   atomic.Int64
	operations map[string]*opBucket
	read       *opBucket
	write      *opBucket
}

type sq6ProjectTargets struct {
	readIDs []string
	ruleID  string
}

var sq6OperationNames = []string{
	"list_work_items", "get_work_item", "create_work_item", "update_title", "assign_member", "comment_mention",
}

func executeSQ6Mixed(ctx context.Context, db, observer *sql.DB, manifest Manifest, projectIDs []string, scenario string, workers int,
	duration, drainTimeout time.Duration,
) (SQ6SignoffReport, error) {
	if workers < len(projectIDs) || duration <= 0 || drainTimeout <= 0 {
		return SQ6SignoffReport{}, errors.New("SQ-6 requires workers for every project and positive load and drain times")
	}
	report := SQ6SignoffReport{Scenario: scenario, Workers: workers}
	topics, err := loadSQ6Targets(ctx, db, manifest.TenantID, projectIDs)
	if err != nil {
		return report, err
	}
	delivery, err := prepareSQ6Delivery(ctx, db, manifest, projectIDs, sq6CustomerEvents)
	if err != nil {
		return report, err
	}
	checkpoint, err := takeSQ6Checkpoint(ctx, db, manifest.TenantID, projectIDs)
	if err != nil {
		return report, err
	}
	beforeDeadlocks, err := sq6Deadlocks(ctx, observer)
	if err != nil {
		return report, err
	}

	tx := platformdb.NewTxManager(db)
	load := sq6Load{
		workItems: providers.NewWorkItemService(tx, providers.NewCrossSpaceService(db).Hooks()),
		query:     queryworkitem.NewService(tx), manifest: manifest, topics: topics, scopes: projectIDs,
		operations: make(map[string]*opBucket, len(sq6OperationNames)), read: &opBucket{}, write: &opBucket{},
	}
	for _, name := range sq6OperationNames {
		load.operations[name] = &opBucket{}
	}
	runtime, stopRuntime := context.WithCancel(ctx)
	defer stopRuntime()
	automations := projectproviders.NewAutomationService(db)
	workersDone := make(chan error, 3)
	go func() { workersDone <- delivery.Run(runtime) }()
	for range 2 {
		go func() { workersDone <- sq6RunAutomation(runtime, automations.RunNextAutomation) }()
	}
	observerCtx, stopObserver := context.WithCancel(ctx)
	defer stopObserver()
	lockSamples := make(chan sq6LockSamples, 1)
	go func() { lockSamples <- sampleSQ6Locks(observerCtx, observer) }()

	poolBefore := db.Stats()
	started := time.Now()
	deadline := started.Add(duration)
	loadCtx, stopLoad := context.WithDeadline(ctx, deadline.Add(30*time.Second))
	expected, covered := load.run(loadCtx, workers, deadline)
	stopLoad()
	report.LoadSeconds = time.Since(started).Seconds()
	report.ProjectsExercised = len(covered)
	poolAfter := db.Stats()
	report.PoolWaitCount = poolAfter.WaitCount - poolBefore.WaitCount
	report.PoolWaitSeconds = (poolAfter.WaitDuration - poolBefore.WaitDuration).Seconds()
	stopObserver()
	samples := <-lockSamples
	report.LockSampleTicks, report.TopLockWaits = samples.ticks, samples.waits
	if samples.err != nil {
		report.WorkerErrors = append(report.WorkerErrors, samples.err.Error())
	}

	drainCtx, endDrain := context.WithTimeout(ctx, drainTimeout)
	defer endDrain()
	drainStarted := time.Now()
	drainErr := drainSQ6Automation(drainCtx, db, manifest.TenantID, projectIDs)
	deliveryEvidence, deliveryErr := delivery.Drain(drainCtx)
	report.DrainSeconds = time.Since(drainStarted).Seconds()
	stopRuntime()
	for range 3 {
		if err := <-workersDone; err != nil {
			report.WorkerErrors = append(report.WorkerErrors, err.Error())
		}
	}
	for _, err := range []error{drainErr, deliveryErr} {
		if err != nil {
			report.WorkerErrors = append(report.WorkerErrors, err.Error())
		}
	}
	afterDeadlocks, err := sq6Deadlocks(ctx, observer)
	if err != nil {
		return report, err
	}
	report.PGDeadlocks = afterDeadlocks - beforeDeadlocks
	for _, name := range sq6OperationNames {
		bucket := load.operations[name]
		report.Operations = append(report.Operations, bucket.stats(name))
		for _, failure := range bucket.sampleErrors {
			report.SampleErrors = append(report.SampleErrors, fmt.Sprintf("%s: %s", name, failure))
		}
	}
	report.Read, report.Write = load.read.stats("read"), load.write.stats("write")
	report.ReadOpsPerSecond = float64(report.Read.Succeeded) / report.LoadSeconds
	report.WriteOpsPerSecond = float64(report.Write.Succeeded) / report.LoadSeconds
	reconciliation, err := reconcileSQ6(ctx, db, manifest.TenantID, projectIDs, checkpoint, expected, deliveryEvidence)
	report.Reconciliation = reconciliation
	if err != nil {
		return report, err
	}
	report.Passed = report.ProjectsExercised == len(projectIDs) && report.LockSampleTicks > 0 && report.PGDeadlocks == 0 && len(report.WorkerErrors) == 0 && reconciliation.Reconciled
	for _, op := range report.Operations {
		report.Passed = report.Passed && op.Succeeded > 0 && op.Deadlocks == 0 && op.UnexpectedErrors == 0
	}
	return report, nil
}

func loadSQ6Targets(ctx context.Context, db *sql.DB, tenantID string, projectIDs []string) (map[string]sq6ProjectTargets, error) {
	targets := make(map[string]sq6ProjectTargets, len(projectIDs))
	for _, projectID := range projectIDs {
		var target sq6ProjectTargets
		var readIDs []byte
		err := db.QueryRowContext(ctx, `SELECT array_to_json(ARRAY(SELECT id::text FROM records r
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND archived_at IS NULL AND deleted_at IS NULL
			ORDER BY r.id LIMIT 32)),
			(SELECT current.rule_id FROM automation_rules rule JOIN automation_rule_revisions current
			 ON (current.tenant_id,current.project_id,current.rule_id,current.revision) =
                (rule.tenant_id,rule.project_id,rule.id,rule.current_revision)
			 WHERE (rule.tenant_id,rule.project_id)=($1,$2) AND rule.deleted_at IS NULL AND current.enabled
			 AND current.revision=1 AND current.trigger_event_type='work_item.assignees_changed'
			 AND current.rule_id LIKE 'rule-assign-%')`,
			tenantID, projectID).Scan(&readIDs, &target.ruleID)
		if err != nil {
			return nil, fmt.Errorf("load targets of %s: %w", projectID, err)
		}
		if err := json.Unmarshal(readIDs, &target.readIDs); err != nil {
			return nil, err
		}
		if len(target.readIDs) == 0 {
			return nil, fmt.Errorf("SQ-6 fixture project %s has no active read targets", projectID)
		}
		targets[projectID] = target
	}
	return targets, nil
}

func (l *sq6Load) run(ctx context.Context, workers int, deadline time.Time) ([]sq6ExpectedEffect, map[string]bool) {
	type outcome struct {
		projectID string
		effects   []sq6ExpectedEffect
	}
	done := make(chan outcome, workers)
	for worker := range workers {
		go func() {
			projectID := l.scopes[worker%len(l.scopes)]
			target := l.topics[projectID]
			var result outcome
			for iteration := 0; ctx.Err() == nil && time.Now().Before(deadline); iteration++ {
				l.readIteration(ctx, projectID, target.readIDs[(worker+iteration)%len(target.readIDs)], worker)
				result.effects = l.writeIteration(ctx, projectID, target.ruleID, result.effects)
			}
			if len(result.effects) > 0 {
				result.projectID = projectID
			}
			done <- result
		}()
	}
	var effects []sq6ExpectedEffect
	covered := make(map[string]bool)
	for range workers {
		result := <-done
		effects = append(effects, result.effects...)
		if result.projectID != "" {
			covered[result.projectID] = true
		}
	}
	return effects, covered
}

func (l *sq6Load) measure(name string, read bool, started time.Time, err error) {
	total := l.write
	if read {
		total = l.read
	}
	elapsed := time.Since(started)
	for _, bucket := range []*opBucket{total, l.operations[name]} {
		if err == nil {
			bucket.recordSuccess(elapsed)
			continue
		}
		var pgErr *pgconn.PgError
		bucket.mu.Lock()
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			bucket.deadlocks++
		} else {
			bucket.unexpectedErrors++
		}
		if len(bucket.sampleErrors) < 5 {
			bucket.sampleErrors = append(bucket.sampleErrors, err.Error())
		}
		bucket.mu.Unlock()
	}
}

func (l *sq6Load) readIteration(ctx context.Context, projectID, recordID string, worker int) {
	actor := l.manifest.Admin
	if worker%2 != 0 {
		actor = l.manifest.RestrictedMember
	}
	start := time.Now()
	_, err := l.query.QueryRecords(ctx, workitemquery.MemberCaller(actor.Subject), projectID,
		workitemquery.RecordQueryInput{TypeIDs: []string{"requirement"}, Limit: 25})
	l.measure("list_work_items", true, start, err)
	start = time.Now()
	_, err = l.workItems.Record(ctx, l.manifest.Admin, projectID, recordID)
	l.measure("get_work_item", true, start, err)
}

func (l *sq6Load) writeIteration(ctx context.Context, projectID, ruleID string, effects []sq6ExpectedEffect) []sq6ExpectedEffect {
	request := fmt.Sprintf("sq6-%d", l.requests.Add(1))
	actor := l.manifest.Admin
	actor.RequestID = request + "-create"
	start := time.Now()
	record, err := l.workItems.CreateRecord(ctx, actor, projectID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", WorkflowID: "requirement-flow", Title: "SQ6 " + request,
		Values: map[string]json.RawMessage{
			"requirement_priority": json.RawMessage(`"normal"`),
			"requirement_category": json.RawMessage(`"feature"`),
			"requirement_score":    json.RawMessage(`500`),
		},
		TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
	}, "")
	l.measure("create_work_item", false, start, err)
	if err != nil {
		return effects
	}
	effects = append(effects, sq6ExpectedEffect{ProjectID: projectID, RequestID: actor.RequestID, Type: "work_item.created", ResourceID: record.ID})
	actor.RequestID = request + "-title"
	title := "SQ6 updated " + request
	start = time.Now()
	updated, err := l.workItems.UpdateRecord(ctx, actor, projectID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Title: &title})
	l.measure("update_title", false, start, err)
	if err == nil {
		effects = append(effects, sq6ExpectedEffect{ProjectID: projectID, RequestID: actor.RequestID, Type: "work_item.updated", ResourceID: record.ID})
		record = updated
	}

	recipient := l.manifest.RestrictedMember.MemberID()
	actor.RequestID = request + "-assignment"
	start = time.Now()
	_, err = l.workItems.UpdateRecord(ctx, actor, projectID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, AssigneeIDs: []string{recipient}})
	l.measure("assign_member", false, start, err)
	if err == nil {
		effects = append(effects, sq6ExpectedEffect{
			ProjectID: projectID, RequestID: actor.RequestID, Type: eventmodel.RecordAssigneesChangedEvent, ResourceID: record.ID,
			RuleID: ruleID, RuleRevision: 1, AutomationRecipient: recipient,
		})
	}

	actor.RequestID = request + "-comment"
	start = time.Now()
	comment, err := l.workItems.CreateRecordComment(ctx, actor, projectID, record.ID,
		workitemmodel.CreateRecordCommentInput{Body: "SQ6 comment " + request + " @" + recipient, MentionMemberIDs: []string{recipient}}, "")
	l.measure("comment_mention", false, start, err)
	if err == nil {
		effects = append(effects,
			sq6ExpectedEffect{ProjectID: projectID, RequestID: actor.RequestID, Type: "work_item.comment_created", ResourceID: comment.ID},
			sq6ExpectedEffect{ProjectID: projectID, RequestID: actor.RequestID, Type: eventmodel.RecordCommentMentionedEvent, ResourceID: record.ID, MentionRecipient: recipient},
		)
	}
	return effects
}

func sq6RunAutomation(ctx context.Context, run func(context.Context) (bool, error)) error {
	for ctx.Err() == nil {
		worked, err := run(ctx)
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("SQ-6 event automation: %w", err)
		}
		if !worked {
			select {
			case <-ctx.Done():
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	return nil
}

func drainSQ6Automation(ctx context.Context, db *sql.DB, tenantID string, projectIDs []string) error {
	for {
		pending, _, _, _, err := countPendingBacklog(ctx, db, tenantID, projectIDs)
		if err != nil {
			return fmt.Errorf("SQ-6 check pending automation: %w", err)
		}
		if pending == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("SQ-6 drain has %d pending automation events: %w", pending, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func sq6Deadlocks(ctx context.Context, db *sql.DB) (int64, error) {
	var count int64
	err := db.QueryRowContext(ctx, `SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&count)
	return count, err
}

type sq6LockSamples struct {
	ticks int
	waits []LockWaitEntry
	err   error
}

func sampleSQ6Locks(ctx context.Context, db *sql.DB) sq6LockSamples {
	type lockKey struct{ kind, mode, relation, wait, query string }
	results := sq6LockSamples{}
	counts := make(map[lockKey]int)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			continue
		case <-ticker.C:
		}
		rows, err := db.QueryContext(ctx, `SELECT COALESCE(l.locktype,''), COALESCE(l.mode,''),
			COALESCE(l.relation::regclass::text,''), COALESCE(a.wait_event,''),
			left(regexp_replace(COALESCE(a.query,''), '\s+', ' ', 'g'), 180)
			FROM pg_stat_activity a LEFT JOIN pg_locks l ON l.pid=a.pid AND NOT l.granted
			WHERE a.datname=current_database() AND a.pid<>pg_backend_pid()
			  AND (a.wait_event_type='Lock' OR l.granted IS FALSE)`)
		if err != nil {
			if ctx.Err() == nil {
				results.err = err
			}
			break
		}
		results.ticks++
		for rows.Next() {
			var key lockKey
			if err = rows.Scan(&key.kind, &key.mode, &key.relation, &key.wait, &key.query); err != nil {
				break
			}
			counts[key]++
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil && ctx.Err() == nil {
			results.err = err
			break
		}
	}
	for key, count := range counts {
		results.waits = append(results.waits, LockWaitEntry{
			LockType: key.kind, Mode: key.mode, Relation: key.relation, WaitEvent: key.wait, QuerySample: key.query, SampleCount: count,
		})
	}
	slices.SortFunc(results.waits, func(a, b LockWaitEntry) int {
		if a.SampleCount != b.SampleCount {
			return b.SampleCount - a.SampleCount
		}
		if a.QuerySample < b.QuerySample {
			return -1
		}
		if a.QuerySample > b.QuerySample {
			return 1
		}
		return 0
	})
	results.waits = results.waits[:min(10, len(results.waits))]
	return results
}
