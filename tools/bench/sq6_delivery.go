package bench

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	eventbusdata "github.com/AsterLabsHQ/aster-server/internal/data/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

const (
	sq6MaxDeliveryEvents = 1_000_000
	sq6PullPageSize      = 20
	sq6MaxPullWorkers    = 8
	sq6MaxRelayWorkers   = 4
	sq6MaxWebhookWorkers = 4
)

type sq6DeliveryEvent struct {
	ProjectID string
	EventID   string
	Sequence  int64
}

type sq6DeliveryEvidence struct {
	BaselineSequence map[string]int64
	CutoffSequence   map[string]int64
	PullAckSequence  map[string]int64
	WebhookProgress  map[string]int64
	Relay            []sq6DeliveryEvent
	RelayPublished   []sq6DeliveryEvent
	Pull             []sq6DeliveryEvent
	Webhook          []sq6DeliveryEvent
	WebhookDelivered []sq6DeliveryEvent
	RelayPending     int64
	WebhookPending   int64
	Anomalies        []string
	AnomalyCount     int64
}

type sq6DeliveryProject struct {
	id, pullID, webhookID, endpoint string
	baseline                        int64
	cursor                          string // Only the pull worker updates it.
	secret                          []byte
}

type sq6Stream struct {
	tenantID, kind, scopeID string
}

type sq6Delivery struct {
	db               *sql.DB
	service          *openplatform.Service
	relay            *outbox.Service
	actor            openplatformbiz.EventActor
	tenantID         string
	projects         []sq6DeliveryProject
	byEndpoint       map[string]int
	eventTypes       map[string]bool
	streamBaselines  map[sq6Stream]int64
	BaselineSequence map[string]int64
	masterKey        [32]byte
	mu               sync.Mutex
	observed         map[string]*sq6SinkReceipts
	pullEmptyAfter   map[string]time.Time
	anomalies        []string
	anomalyCount     int64
}

type sq6SinkReceipt struct {
	event      sq6DeliveryEvent
	deliveryID string
}

type sq6EventIdentity struct {
	projectID, eventID string
}

type sq6SinkReceipts struct {
	rows []sq6SinkReceipt
	seen map[sq6EventIdentity]bool
	last map[string]sq6SinkReceipt
}

func prepareSQ6Delivery(ctx context.Context, db *sql.DB, manifest Manifest, projectIDs, eventTypes []string) (*sq6Delivery, error) {
	if len(projectIDs) == 0 || len(eventTypes) == 0 {
		return nil, errors.New("SQ-6 delivery requires projects and event types")
	}
	manager := platformdb.NewTxManager(db)
	d := &sq6Delivery{
		db: db, service: openplatform.NewService(manager), relay: outbox.NewService(manager),
		actor: openplatformbiz.EventActor{Subject: manifest.App.Subject, Bearer: manifest.App.Bearer}, tenantID: manifest.TenantID,
		byEndpoint: make(map[string]int, len(projectIDs)), eventTypes: make(map[string]bool, len(eventTypes)),
		BaselineSequence: make(map[string]int64, len(projectIDs)), streamBaselines: make(map[sq6Stream]int64),
		pullEmptyAfter: make(map[string]time.Time, len(projectIDs)),
		observed: map[string]*sq6SinkReceipts{
			"relay":   {seen: make(map[sq6EventIdentity]bool), last: make(map[string]sq6SinkReceipt)},
			"pull":    {seen: make(map[sq6EventIdentity]bool), last: make(map[string]sq6SinkReceipt)},
			"webhook": {seen: make(map[sq6EventIdentity]bool), last: make(map[string]sq6SinkReceipt)},
		},
	}
	if _, err := rand.Read(d.masterKey[:]); err != nil {
		return nil, err
	}
	for _, eventType := range eventTypes {
		d.eventTypes[eventType] = true
	}
	for _, projectID := range projectIDs {
		if _, exists := d.BaselineSequence[projectID]; exists {
			return nil, fmt.Errorf("duplicate SQ-6 delivery project %s", projectID)
		}
		project, err := d.prepareProject(ctx, projectID, eventTypes)
		if err != nil {
			return nil, fmt.Errorf("prepare SQ-6 delivery for %s: %w", projectID, err)
		}
		d.byEndpoint[project.endpoint] = len(d.projects)
		d.projects = append(d.projects, project)
		d.BaselineSequence[projectID] = project.baseline
	}
	rows, err := db.QueryContext(ctx, `SELECT tenant_id, scope_kind, scope_id, last_sequence FROM event_relay_streams`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var stream sq6Stream
		var sequence int64
		if err := rows.Scan(&stream.tenantID, &stream.kind, &stream.scopeID, &sequence); err != nil {
			return nil, err
		}
		d.streamBaselines[stream] = sequence
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for project, baseline := range d.BaselineSequence {
		if d.streamBaselines[sq6Stream{d.tenantID, eventbus.ProjectScope, project}] != baseline {
			return nil, fmt.Errorf("SQ-6 delivery project %s changed during subscription setup", project)
		}
	}
	return d, nil
}

func (d *sq6Delivery) prepareProject(ctx context.Context, projectID string, eventTypes []string) (sq6DeliveryProject, error) {
	p := sq6DeliveryProject{id: projectID, endpoint: fmt.Sprintf("https://sq6-sink.example.test/%d", len(d.projects))}
	input := openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: d.actor.Subject.InstallationID(), ProjectID: projectID, EventTypes: eventTypes,
	}
	pull, err := d.service.CreateEventSubscription(ctx, d.actor, input)
	if err != nil {
		return p, err
	}
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return p, err
	}
	input.EndpointURL, input.SigningSeed = p.endpoint, seed[:]
	hook, err := d.service.CreateEventSubscription(ctx, d.actor, input)
	if err != nil {
		return p, err
	}
	verification, err := d.service.PrepareWebhookVerification(ctx, d.actor, hook.ID)
	if err != nil {
		return p, err
	}
	// The receiver is process-local, so use the same verified transition as the HTTP handler without a DNS request.
	hook, err = d.service.ActivateVerifiedWebhook(ctx, d.actor, verification)
	if err != nil {
		return p, err
	}
	p.pullID, p.webhookID = pull.ID, hook.ID
	p.secret = webhook.DeriveSecret(d.masterKey[:], verification.SubscriptionID, verification.SigningSeed)
	checkpoint, err := d.service.EventSubscriptionCheckpoint(ctx, d.actor, pull.ID)
	if err != nil || checkpoint.Cursor == "" {
		return p, errors.Join(err, errors.New("obtain SQ-6 pull checkpoint"))
	}
	p.cursor = checkpoint.Cursor
	var webhookStart, currentTail int64
	err = d.db.QueryRowContext(ctx, `SELECT pull.start_sequence, w.start_sequence, COALESCE(s.last_sequence, 0)
		FROM event_subscriptions pull
		JOIN event_subscriptions w ON w.tenant_id = pull.tenant_id AND w.project_id = pull.project_id
		LEFT JOIN event_relay_streams s ON (s.tenant_id, s.scope_kind, s.scope_id) = (pull.tenant_id, 'project', pull.project_id)
		WHERE pull.tenant_id = $1 AND pull.id = $2 AND w.id = $3 AND pull.state = 'active' AND w.state = 'active'`,
		d.tenantID, pull.ID, hook.ID).Scan(&p.baseline, &webhookStart, &currentTail)
	if err == nil && (p.baseline != webhookStart || p.baseline != currentTail) {
		err = errors.New("project stream advanced while the pull checkpoint and webhook were registered")
	}
	return p, err
}

func (d *sq6Delivery) Run(ctx context.Context) error {
	group, workerCtx := errgroup.WithContext(ctx)
	for range min(len(d.projects), sq6MaxRelayWorkers) {
		group.Go(func() error {
			// LeaseEventRelay makes only the oldest unpublished event in each stream claimable.
			return eventbusdata.RunRelay(workerCtx, sq6RelayQueue{owner: d, runCtx: workerCtx}, d)
		})
	}
	for range min(len(d.projects), sq6MaxWebhookWorkers) {
		group.Go(func() error {
			return d.runWorker(workerCtx, "webhook", func(ctx context.Context) (bool, error) {
				return d.service.DeliverNextWebhook(ctx, d, d.masterKey[:])
			})
		})
	}
	shards := min(len(d.projects), sq6MaxPullWorkers)
	for shard := range shards {
		group.Go(func() error {
			return d.runPullShard(workerCtx, shard, shards)
		})
	}
	return group.Wait()
}

func (d *sq6Delivery) runWorker(ctx context.Context, lane string, next func(context.Context) (bool, error)) error {
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		worked, err := next(attempt)
		cancel()
		if err != nil && ctx.Err() == nil {
			d.report("%s worker: %v", lane, err)
			return fmt.Errorf("SQ-6 %s worker: %w", lane, err)
		}
		if !worked {
			select {
			case <-ctx.Done():
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	return nil
}

func (d *sq6Delivery) runPullShard(ctx context.Context, shard, shards int) error {
	index, idle := shard, 0
	projectCount := (len(d.projects)-shard-1)/shards + 1
	return d.runWorker(ctx, "pull", func(ctx context.Context) (bool, error) {
		p := &d.projects[index]
		index += shards
		if index >= len(d.projects) {
			index = shard
		}
		worked, err := d.pullNext(ctx, p)
		if worked {
			idle = 0
		} else {
			idle++
		}
		return idle < projectCount, err
	})
}

func (d *sq6Delivery) pullNext(ctx context.Context, p *sq6DeliveryProject) (bool, error) {
	started := time.Now()
	page, err := d.service.EventSubscriptionEvents(ctx, d.actor, p.pullID, openplatformbiz.EventFeedQuery{Cursor: p.cursor, Limit: sq6PullPageSize})
	if err != nil {
		return false, fmt.Errorf("project %s: %w", p.id, err)
	}
	if page.NextCursor == "" || (len(page.Items) > 0 && page.NextCursor == p.cursor) || (page.HasMore && len(page.Items) != sq6PullPageSize) {
		return false, fmt.Errorf("unexpected cursor or pagination for project %s", p.id)
	}
	for _, event := range page.Items {
		if err := d.validateCustomerEvent(p.id, event); err != nil {
			return false, err
		}
	}
	// Use the exact opaque NextCursor acknowledged by this consumer, including on the final page.
	p.cursor = page.NextCursor
	if len(page.Items) == 0 {
		d.mu.Lock()
		d.pullEmptyAfter[p.id] = started
		d.mu.Unlock()
		return false, nil
	}
	for _, event := range page.Items {
		d.record("pull", sq6SinkReceipt{event: sq6DeliveryEvent{ProjectID: p.id, EventID: event.ID}})
	}
	return true, nil
}

func (d *sq6Delivery) validateCustomerEvent(projectID string, event openplatformbiz.SubscriptionEvent) error {
	if event.TenantID != d.tenantID || event.ProjectID != projectID || event.ID == "" || !d.eventTypes[event.Type] {
		return fmt.Errorf("unexpected SQ-6 customer event identity %q/%q/%q (%s)", event.TenantID, event.ProjectID, event.ID, event.Type)
	}
	return nil
}

func (d *sq6Delivery) Publish(_ context.Context, event eventbus.Event) error {
	stream := sq6Stream{event.TenantID, event.ScopeKind, event.ScopeID}
	if event.Sequence <= d.streamBaselines[stream] {
		return nil // Drain any setup events without counting them as measurements.
	}
	if _, selected := d.BaselineSequence[event.ScopeID]; event.TenantID != d.tenantID || event.ScopeKind != eventbus.ProjectScope || !selected {
		err := fmt.Errorf("unexpected SQ-6 relay stream %s after setup", event.Key())
		d.report("%v", err)
		return err
	}
	d.record("relay", sq6SinkReceipt{event: sq6DeliveryEvent{event.ScopeID, event.EventID, event.Sequence}})
	return nil
}

func (d *sq6Delivery) Send(_ context.Context, endpoint, deliveryID string, secret, payload []byte) (int, time.Duration, error) {
	index, ok := d.byEndpoint[endpoint]
	var event openplatformbiz.SubscriptionEvent
	err := json.Unmarshal(payload, &event)
	if err == nil {
		if !ok || deliveryID == "" || subtle.ConstantTimeCompare(secret, d.projects[index].secret) != 1 {
			err = errors.New("unexpected SQ-6 webhook endpoint, receipt ID or signing identity")
		} else {
			err = d.validateCustomerEvent(d.projects[index].id, event)
		}
	}
	if err != nil {
		d.report("webhook receiver: %v", err)
		return 0, 0, err
	}
	d.record("webhook", sq6SinkReceipt{
		event: sq6DeliveryEvent{ProjectID: event.ProjectID, EventID: event.ID}, deliveryID: deliveryID,
	})
	return http.StatusNoContent, 0, nil
}

func (d *sq6Delivery) record(lane string, receipt sq6SinkReceipt) {
	d.mu.Lock()
	defer d.mu.Unlock()
	sink := d.observed[lane]
	event := receipt.event
	key := sq6EventIdentity{event.ProjectID, event.EventID}
	if sink.seen[key] {
		d.reportLocked("%s duplicate event %s/%s", lane, event.ProjectID, event.EventID)
		return
	}
	if len(sink.rows) == sq6MaxDeliveryEvents {
		d.reportLocked("%s observation limit exceeded (%d unique events)", lane, sq6MaxDeliveryEvents)
		return
	}
	if event.Sequence > 0 && event.Sequence <= sink.last[event.ProjectID].event.Sequence {
		d.reportLocked("%s out-of-order event %s/%s at %d", lane, event.ProjectID, event.EventID, event.Sequence)
	}
	sink.rows = append(sink.rows, receipt)
	sink.seen[key] = true
	sink.last[event.ProjectID] = receipt
}

func (d *sq6Delivery) report(format string, args ...any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reportLocked(format, args...)
}

func (d *sq6Delivery) reportLocked(format string, args ...any) {
	d.anomalyCount++
	if len(d.anomalies) < 32 {
		d.anomalies = append(d.anomalies, fmt.Sprintf(format, args...))
	}
}

type sq6RelayQueue struct {
	owner  *sq6Delivery
	runCtx context.Context
}

func (q sq6RelayQueue) LeaseEventRelay(ctx context.Context) (*eventbus.Lease, error) {
	lease, err := q.owner.relay.LeaseEventRelay(ctx)
	if err != nil && q.runCtx.Err() == nil {
		q.owner.report("relay claim: %v", err)
	}
	return lease, err
}

func (q sq6RelayQueue) CompleteEventRelay(ctx context.Context, lease eventbus.Lease) (bool, error) {
	ok, err := q.owner.relay.CompleteEventRelay(ctx, lease)
	if (!ok || err != nil) && q.runCtx.Err() == nil {
		q.owner.report("relay complete %s changed=%t: %v", lease.Event.EventID, ok, err)
	}
	return ok, err
}

func (q sq6RelayQueue) RetryEventRelay(ctx context.Context, lease eventbus.Lease) (bool, error) {
	ok, err := q.owner.relay.RetryEventRelay(ctx, lease)
	q.owner.report("relay retry %s changed=%t: %v", lease.Event.EventID, ok, err)
	return ok, err
}

func (q sq6RelayQueue) BlockEventRelay(ctx context.Context, lease eventbus.Lease) (bool, error) {
	ok, err := q.owner.relay.BlockEventRelay(ctx, lease)
	q.owner.report("relay blocked %s changed=%t: %v", lease.Event.EventID, ok, err)
	return ok, err
}

type sq6DrainState struct {
	tail, webhookProgress        int64
	relayPending, webhookPending int64
	relayBlocked, webhookFailed  int64
}

func (d *sq6Delivery) progress(ctx context.Context) (map[string]sq6DrainState, error) {
	projects, pulls, hooks, baselines := d.projectArrays()
	rows, err := d.db.QueryContext(ctx, `SELECT target.project_id, COALESCE(stream.last_sequence, 0),
		COALESCE(progress.position, target.baseline), relay.pending, web.pending, relay.blocked, web.failed
		FROM unnest($2::text[], $3::text[], $4::text[], $5::bigint[]) target(project_id, pull_id, webhook_id, baseline)
		JOIN event_subscriptions pull ON (pull.tenant_id, pull.id, pull.project_id) = ($1, target.pull_id, target.project_id)
		LEFT JOIN event_relay_streams stream ON (stream.tenant_id, stream.scope_kind, stream.scope_id) = ($1, 'project', target.project_id)
		LEFT JOIN event_webhook_dispatch_progress progress ON (progress.tenant_id, progress.subscription_id) = ($1, target.webhook_id)
		CROSS JOIN LATERAL (
			SELECT count(*) AS pending, count(*) FILTER (WHERE q.blocked_at IS NOT NULL) AS blocked
			FROM event_relay_queue q WHERE (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', target.project_id)
			AND q.published_at IS NULL AND q.stream_sequence > target.baseline
		) relay
		CROSS JOIN LATERAL (
			SELECT count(*) FILTER (WHERE w.status IN ('pending', 'retrying', 'leased')) AS pending,
			count(*) FILTER (WHERE w.status IN ('failed', 'canceled')) AS failed
			FROM event_webhook_deliveries w WHERE (w.tenant_id, w.subscription_id) = ($1, target.webhook_id)
			AND w.status <> 'delivered'
		) web`, d.tenantID, projects, pulls, hooks, baselines)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	progress := make(map[string]sq6DrainState, len(projects))
	for rows.Next() {
		var projectID string
		var state sq6DrainState
		if err := rows.Scan(&projectID, &state.tail, &state.webhookProgress,
			&state.relayPending, &state.webhookPending, &state.relayBlocked, &state.webhookFailed); err != nil {
			return nil, err
		}
		progress[projectID] = state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(progress) != len(projects) {
		return nil, errors.New("SQ-6 delivery subscription missing from progress query")
	}
	return progress, nil
}

func (d *sq6Delivery) projectArrays() (projects, pulls, hooks []string, baselines []int64) {
	for _, p := range d.projects {
		projects = append(projects, p.id)
		pulls = append(pulls, p.pullID)
		hooks = append(hooks, p.webhookID)
		baselines = append(baselines, p.baseline)
	}
	return
}

func (d *sq6Delivery) ready(progress map[string]sq6DrainState, cutoffObserved time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.anomalyCount != 0 {
		return false, fmt.Errorf("%d SQ-6 delivery anomalies: %s", d.anomalyCount, d.anomalies[0])
	}
	ready := true
	for projectID, state := range progress {
		if state.relayBlocked != 0 || state.webhookFailed != 0 {
			return false, fmt.Errorf("project %s has %d blocked relay rows and %d failed or canceled webhooks", projectID, state.relayBlocked, state.webhookFailed)
		}
		// A feed can acknowledge only a visible event. An empty page whose request
		// began after the raw cutoff proves the consumer reached any filtered tail.
		if state.relayPending != 0 || state.webhookPending != 0 || state.webhookProgress != state.tail ||
			d.pullEmptyAfter[projectID].Before(cutoffObserved) {
			ready = false
		}
	}
	return ready, nil
}

// Drain is called after foreground writers and automation have stopped. The two
// equal, ready snapshots also guard against an event finishing during the first read.
func (d *sq6Delivery) Drain(ctx context.Context) (sq6DeliveryEvidence, error) {
	var previous, cutoff map[string]sq6DrainState
	var cutoffObserved time.Time
	var drainErr error
	for ctx.Err() == nil {
		progress, err := d.progress(ctx)
		if err != nil {
			drainErr = err
			break
		}
		if !maps.EqualFunc(cutoff, progress, func(a, b sq6DrainState) bool { return a.tail == b.tail }) {
			cutoff, cutoffObserved = progress, time.Now()
		}
		ready, err := d.ready(progress, cutoffObserved)
		if err != nil {
			drainErr = err
			break
		}
		if ready && maps.Equal(previous, progress) {
			evidence, err := d.Evidence(ctx)
			if err != nil {
				return evidence, err
			}
			if evidence.RelayPending == 0 && evidence.WebhookPending == 0 && maps.EqualFunc(progress, evidence.CutoffSequence,
				func(state sq6DrainState, sequence int64) bool { return state.tail == sequence }) {
				evidence.checkSettledReceipts()
				if evidence.AnomalyCount == 0 {
					return evidence, nil
				}
			}
			if evidence.AnomalyCount != 0 {
				return evidence, fmt.Errorf("%d SQ-6 delivery evidence anomalies: %s", evidence.AnomalyCount, evidence.Anomalies[0])
			}
		}
		previous = nil
		if ready {
			previous = progress
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	if drainErr == nil {
		drainErr = ctx.Err()
	}
	inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	evidence, err := d.Evidence(inspect)
	return evidence, fmt.Errorf("drain SQ-6 delivery: %w", errors.Join(drainErr, err))
}

func (d *sq6Delivery) Evidence(ctx context.Context) (sq6DeliveryEvidence, error) {
	evidence := sq6DeliveryEvidence{
		BaselineSequence: maps.Clone(d.BaselineSequence), CutoffSequence: make(map[string]int64, len(d.projects)),
		PullAckSequence: make(map[string]int64, len(d.projects)), WebhookProgress: make(map[string]int64, len(d.projects)),
	}
	progress, err := d.progress(ctx)
	if err != nil {
		return evidence, err
	}
	var cutoffs []int64
	for _, p := range d.projects {
		state := progress[p.id]
		evidence.CutoffSequence[p.id] = state.tail
		evidence.PullAckSequence[p.id] = p.baseline
		evidence.WebhookProgress[p.id] = state.webhookProgress
		evidence.RelayPending += state.relayPending
		evidence.WebhookPending += state.webhookPending
		cutoffs = append(cutoffs, state.tail)
		if state.relayBlocked != 0 || state.webhookFailed != 0 {
			evidence.note("project %s has %d blocked relay rows and %d failed or canceled webhooks", p.id, state.relayBlocked, state.webhookFailed)
		}
	}
	sequences, err := d.collectRelay(ctx, &evidence, cutoffs)
	if err != nil {
		return evidence, err
	}
	deliveries, err := d.collectWebhooks(ctx, &evidence, sequences)
	if err != nil {
		return evidence, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, anomaly := range d.anomalies {
		if len(evidence.Anomalies) < 32 {
			evidence.Anomalies = append(evidence.Anomalies, anomaly)
		}
	}
	evidence.AnomalyCount += d.anomalyCount
	evidence.Relay = evidence.resolveReceipts("relay", d.observed["relay"].rows, sequences, nil)
	evidence.Pull = evidence.resolveReceipts("pull", d.observed["pull"].rows, sequences, nil)
	evidence.Webhook = evidence.resolveReceipts("webhook", d.observed["webhook"].rows, sequences, deliveries)
	return evidence, nil
}

func (d *sq6Delivery) collectRelay(ctx context.Context, evidence *sq6DeliveryEvidence, cutoffs []int64) (map[sq6EventIdentity]int64, error) {
	projects, _, _, baselines := d.projectArrays()
	rows, err := d.db.QueryContext(ctx, `SELECT q.scope_id, q.event_id, q.stream_sequence, q.published_at IS NOT NULL, q.attempt_count
		FROM unnest($2::text[], $3::bigint[], $4::bigint[]) target(project_id, baseline, cutoff)
		JOIN event_relay_queue q ON (q.tenant_id, q.scope_kind, q.scope_id) = ($1, 'project', target.project_id)
		AND q.stream_sequence > target.baseline AND q.stream_sequence <= target.cutoff
		ORDER BY q.scope_id, q.stream_sequence LIMIT $5`, d.tenantID, projects, baselines, cutoffs, sq6MaxDeliveryEvents+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sequences := make(map[sq6EventIdentity]int64)
	for rows.Next() {
		if len(sequences) == sq6MaxDeliveryEvents {
			return nil, fmt.Errorf("SQ-6 durable relay evidence exceeded %d rows", sq6MaxDeliveryEvents)
		}
		var event sq6DeliveryEvent
		var published bool
		var attempts int
		if err := rows.Scan(&event.ProjectID, &event.EventID, &event.Sequence, &published, &attempts); err != nil {
			return nil, err
		}
		key := sq6EventIdentity{event.ProjectID, event.EventID}
		if _, duplicate := sequences[key]; duplicate {
			evidence.note("duplicate relay row %s/%s", event.ProjectID, event.EventID)
		}
		sequences[key] = event.Sequence
		if published {
			if attempts != 1 {
				evidence.note("published relay row %s/%s took %d attempts", event.ProjectID, event.EventID, attempts)
			}
			evidence.RelayPublished = append(evidence.RelayPublished, event)
		}
	}
	return sequences, rows.Err()
}

func (d *sq6Delivery) collectWebhooks(ctx context.Context, evidence *sq6DeliveryEvidence, sequences map[sq6EventIdentity]int64) (map[sq6EventIdentity]string, error) {
	projects, _, hooks, _ := d.projectArrays()
	rows, err := d.db.QueryContext(ctx, `SELECT target.project_id, w.event_id, w.id, w.status, w.attempt_count,
		COALESCE(w.last_status_code, 0), w.finished_at IS NOT NULL, w.outbox_position, COALESCE(q.outbox_position, 0)
		FROM unnest($2::text[], $3::text[]) target(project_id, webhook_id)
		JOIN event_webhook_deliveries w ON (w.tenant_id, w.subscription_id) = ($1, target.webhook_id)
		LEFT JOIN event_relay_queue q ON (q.tenant_id, q.scope_kind, q.scope_id, q.event_id) = (w.tenant_id, 'project', target.project_id, w.event_id)
		ORDER BY target.project_id, w.outbox_position LIMIT $4`, d.tenantID, projects, hooks, sq6MaxDeliveryEvents+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deliveries := make(map[sq6EventIdentity]string)
	for count := 1; rows.Next(); count++ {
		if count > sq6MaxDeliveryEvents {
			return nil, fmt.Errorf("SQ-6 durable webhook evidence exceeded %d rows", sq6MaxDeliveryEvents)
		}
		var key sq6EventIdentity
		var id, status string
		var attempts, lastCode int
		var finished bool
		var webhookPosition, relayPosition int64
		if err := rows.Scan(&key.projectID, &key.eventID, &id, &status, &attempts, &lastCode, &finished, &webhookPosition, &relayPosition); err != nil {
			return nil, err
		}
		if status != "delivered" {
			continue
		}
		sequence := sequences[key]
		if sequence == 0 || webhookPosition != relayPosition || attempts != 1 || lastCode != http.StatusNoContent || !finished {
			evidence.note("webhook delivery %s/%s invalid terminal receipt (sequence=%d attempt=%d status=%d finished=%t position=%d relay=%d)",
				key.projectID, key.eventID, sequence, attempts, lastCode, finished, webhookPosition, relayPosition)
		}
		if _, duplicate := deliveries[key]; duplicate {
			evidence.note("duplicate terminal webhook delivery %s/%s", key.projectID, key.eventID)
		}
		deliveries[key] = id
		evidence.WebhookDelivered = append(evidence.WebhookDelivered, sq6DeliveryEvent{key.projectID, key.eventID, sequence})
	}
	return deliveries, rows.Err()
}

func (e *sq6DeliveryEvidence) resolveReceipts(lane string, rows []sq6SinkReceipt, sequences map[sq6EventIdentity]int64, deliveries map[sq6EventIdentity]string) []sq6DeliveryEvent {
	result := make([]sq6DeliveryEvent, 0, len(rows))
	last := make(map[string]int64)
	for _, receipt := range rows {
		event := receipt.event
		key := sq6EventIdentity{event.ProjectID, event.EventID}
		canonical := sequences[key]
		if canonical == 0 || (event.Sequence != 0 && event.Sequence != canonical) {
			e.note("%s event %s/%s observed sequence %d, relay sequence %d", lane, event.ProjectID, event.EventID, event.Sequence, canonical)
		}
		event.Sequence = canonical
		if lane == "pull" {
			if canonical <= last[event.ProjectID] {
				e.note("pull received out-of-order event %s/%s at %d", event.ProjectID, event.EventID, canonical)
			}
			e.PullAckSequence[event.ProjectID] = canonical
		}
		if lane == "webhook" && receipt.deliveryID != deliveries[key] {
			e.note("webhook receiver %s/%s did not match its durable delivery ID", event.ProjectID, event.EventID)
		}
		last[event.ProjectID] = canonical
		result = append(result, event)
	}
	return result
}

func (e *sq6DeliveryEvidence) note(format string, args ...any) {
	e.AnomalyCount++
	if len(e.Anomalies) < 32 {
		e.Anomalies = append(e.Anomalies, fmt.Sprintf(format, args...))
	}
}

func (e *sq6DeliveryEvidence) checkSettledReceipts() {
	e.checkReceiptSet("published relay", e.RelayPublished, e.Relay)
	e.checkReceiptSet("delivered webhook", e.WebhookDelivered, e.Webhook)
	e.checkReceiptSet("pull compared with webhook", e.Webhook, e.Pull)
}

func (e *sq6DeliveryEvidence) checkReceiptSet(lane string, expected, observed []sq6DeliveryEvent) {
	if len(expected) != len(observed) {
		e.note("%s receipt count was %d, expected %d", lane, len(observed), len(expected))
	}
	keys := make(map[sq6DeliveryEvent]bool, len(expected))
	for _, event := range expected {
		keys[event] = true
	}
	for _, event := range observed {
		if !keys[event] {
			e.note("%s received unexpected event %s/%s at %d", lane, event.ProjectID, event.EventID, event.Sequence)
		}
		delete(keys, event)
	}
	if len(keys) != 0 {
		e.note("%s is missing %d expected events", lane, len(keys))
	}
}
