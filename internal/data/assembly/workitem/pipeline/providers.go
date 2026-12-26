// Package pipeline binds the work-item and cross-space transaction pipelines.
package pipeline

import (
	"github.com/google/wire"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

var CrossSpaceSet = wire.NewSet(
	NewCrossSpaceRepo, NewCrossSpaceHooks,
	wire.Bind(new(crossspacebiz.Repo), new(*crossspace.Service)),
	wire.Bind(new(workflow.CrossSpace), new(*crossspace.Service)),
)

// Embedded pipelines accept neither notification action tokens nor running agents.
var recordSet = wire.NewSet(wire.Value(workitemtx.NotificationIntentReader{}), NoAgentRuns, NoHandover, NewWorkItemRepo)

func NoAgentRuns() agenttx.RunGate { return nil }

// Only the work item API and batch workers need the handover projection.
func NoHandover() workitemtx.HandoverReader { return nil }

// PlanningSet needs only event production and review gate queries.
var PlanningSet = wire.NewSet(recordSet, FullPlanningHooks, events.ProducerSet, review.GateReader)

// ProjectSet seeds samples directly and previews automation. Neither path
// runs the public record creation command that selects and applies templates.
var ProjectSet = wire.NewSet(
	recordSet, ProjectPlanningHooks, review.Writer, notification.ProjectEventWriter, projectevents.New,
	NewBindingCollaborators, events.NewCrossSpaceService, NewBindingHooks,
)

var ProviderSet = wire.NewSet(
	CrossSpaceSet, NewNotificationIntentReader, NewWorkItemRepo, FullPlanningHooks, review.Writer,
	wire.Bind(new(workitembiz.Repo), new(*workitem.Service)),
	wire.Bind(new(workitembiz.BatchRepo), new(*workitem.Service)),
	wire.Bind(new(workitembiz.PresetRepo), new(*workitem.Service)),
	wire.Bind(new(workitembiz.SelectionReader), new(*workitem.Service)),
	wire.Bind(new(workitembiz.AgentToolRepo), new(*workitem.Service)),
	wire.Bind(new(workflow.Batches), new(*workitem.Service)),
)
