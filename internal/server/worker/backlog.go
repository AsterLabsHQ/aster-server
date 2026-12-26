package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// BacklogQuery reads the selected queues in one snapshot. The tenant order
// determines slot numbers. Neither tenant IDs nor database rows define labels.
type BacklogQuery func(ctx context.Context, queues, tenants []string) ([]telemetry.WorkerBacklogSample, error)

// The service is the scheduler in service-boundaries.yaml. While a queue is
// still on the shared database, exactly one legacy command observes it.
var backlogGroups = []struct {
	service, legacy conf.Role
	queues          []string
}{
	{conf.RoleProject, conf.RoleWorkflowJobs, []string{"workflow_upgrade", "work_item_type_reuse", "invitation_roles"}},
	{conf.RoleWorkItem, conf.RoleWorkflowJobs, []string{"record_node_intent", "cross_space_sync", "record_import", "record_export", "record_batch"}},
	{conf.RolePlanning, conf.RoleWorkflowJobs, []string{"cross_project_node_start"}},
	{conf.RoleInsights, conf.RoleWorkflowJobs, []string{"work_item_status_spans"}},
	{"notification", conf.RoleDeliverEvents, []string{"notification_channel_delivery"}},
	{"openplatform", conf.RoleDeliverEvents, []string{"webhook_delivery"}},
	{"asset", conf.RoleFileJobs, []string{"file_open", "file_seal", "file_verify", "file_expire", "file_gc", "file_reconcile"}},
	{"automation", conf.RoleAutomation, []string{"automation_event", "automation_deadline", "automation_recurring_deadline",
		"automation_dwell", "automation_collection", "automation_metric_digest"}},
}

// Periodic and execution-only jobs still have a scheduler. agent_run is
// claimed directly and has no legacy worker loop to disable.
var nonBacklogQueues = map[string]conf.Role{
	"record_import_expiry":   conf.RoleWorkItem,
	"record_export_expiry":   conf.RoleWorkItem,
	"record_batch_expiry":    conf.RoleWorkItem,
	"comment_file_cleanup":   conf.RoleWorkItem,
	"member_session_expiry":  conf.RoleIdentity,
	"identity_mail":          conf.RoleIdentity,
	"agent_run_expiry":       "agent",
	"agent_run":              "agent",
	"media_process":          "asset",
	"media_cleanup":          "asset",
	"notification_mail":      "notification",
	"work_item_due_reminder": "notification",
}

func LegacyQueue(name string) bool {
	if _, ok := nonBacklogQueues[name]; ok {
		return name != "agent_run"
	}
	for _, group := range backlogGroups {
		if group.legacy != "" && slices.Contains(group.queues, name) {
			return true
		}
	}
	return false
}

func RegisterLegacyBacklog(cfg conf.Config, tel *telemetry.Provider, query BacklogQuery) error {
	role := cfg.Role
	if role == conf.RoleServe && cfg.Serve.InlineWorkflowJobs {
		role = conf.RoleWorkflowJobs
	}
	var names []string
	for _, group := range backlogGroups {
		if group.legacy == role {
			for _, name := range group.queues {
				if !slices.Contains(cfg.Worker.DisabledQueues, name) {
					names = append(names, name)
				}
			}
		}
	}
	return registerBacklog(tel, cfg.Worker, names, query)
}

// Check the complete wiring before --only can hide a foreign or unknown job.
func serviceQueues(cfg conf.Config, queues []jobrunner.Queue) ([]jobrunner.Queue, []string, error) {
	registered := make(map[string]jobrunner.Queue, len(queues))
	for _, queue := range queues {
		owner := nonBacklogQueues[queue.Name]
		if owner == "" {
			for _, group := range backlogGroups {
				if slices.Contains(group.queues, queue.Name) {
					owner = group.service
					break
				}
			}
		}
		if owner == "" {
			return nil, nil, fmt.Errorf("unknown worker queue %q", queue.Name)
		}
		if owner != cfg.Role {
			return nil, nil, fmt.Errorf("queue %q does not belong to %s", queue.Name, cfg.Role)
		}
		if _, ok := registered[queue.Name]; ok {
			return nil, nil, fmt.Errorf("duplicate worker queue %q", queue.Name)
		}
		registered[queue.Name] = queue
	}
	if only := cfg.Worker.Queues; len(only) > 0 {
		queues = nil
		for _, name := range only {
			queue, ok := registered[name]
			if !ok {
				return nil, nil, fmt.Errorf("queue %q is not registered for %s", name, cfg.Role)
			}
			queues = append(queues, queue)
		}
	}
	var names []string
	for _, queue := range queues {
		if _, skip := nonBacklogQueues[queue.Name]; !skip {
			names = append(names, queue.Name)
		}
	}
	return queues, names, nil
}

func registerBacklog(tel *telemetry.Provider, cfg conf.WorkerConfig, names []string, query BacklogQuery) error {
	if len(names) == 0 {
		return nil
	}
	if query == nil {
		return errors.New("missing worker backlog query")
	}
	var tenants []string
	if !cfg.MetricTenants.IsEmpty() {
		tenants = strings.Split(cfg.MetricTenants.Value(), ",")
	}
	return tel.RegisterWorkerBacklogObserver(names, func(ctx context.Context) ([]telemetry.WorkerBacklogSample, error) {
		return query(ctx, names, tenants)
	})
}
