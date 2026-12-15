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
	{conf.RoleProject, conf.RoleWorkflowJobs, []string{"workflow_upgrade", "work_item_type_reuse"}},
	{conf.RoleWorkItem, conf.RoleWorkflowJobs, []string{"record_node_intent", "cross_space_sync", "record_import"}},
	{conf.RolePlanning, conf.RoleWorkflowJobs, []string{"cross_project_node_start"}},
	{"notification", conf.RoleDeliverEvents, []string{"notification_channel_delivery"}},
	{"openplatform", conf.RoleDeliverEvents, []string{"webhook_delivery"}},
	{"asset", conf.RoleFileJobs, []string{"file_open", "file_seal", "file_verify", "file_expire", "file_gc", "file_reconcile"}},
	{"automation", conf.RoleAutomation, []string{"automation_event", "automation_deadline", "automation_recurring_deadline",
		"automation_dwell", "automation_collection", "automation_metric_digest"}},
}

func LegacyQueue(name string) bool {
	switch name {
	case "record_import_expiry", "member_session_expiry", "agent_run_expiry", "media_process", "media_cleanup":
		return true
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

func registerServiceBacklog(cfg conf.Config, tel *telemetry.Provider, queues []jobrunner.Queue, query BacklogQuery) error {
	var names []string
	for _, queue := range queues {
		for _, group := range backlogGroups {
			if slices.Contains(group.queues, queue.Name) {
				if group.service != cfg.Role {
					return fmt.Errorf("backlog queue %q does not belong to %s", queue.Name, cfg.Role)
				}
				names = append(names, queue.Name)
			}
		}
	}
	return registerBacklog(tel, cfg.Worker, names, query)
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
