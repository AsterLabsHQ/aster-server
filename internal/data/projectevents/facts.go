package projectevents

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	crossspace "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// FactReaders are bound only by the producer assembly. Audit-only callers
// have no access to configuration publication or workflow readers.
type FactReaders struct {
	Policies definitiontx.EventPolicies
	Config   func(context.Context, *sql.Tx, string, string, int64) (int64, error)
	Nodes    func(context.Context, *sql.Tx, string, event.RecordFacts, *event.ReviewFacts) error
}

func revocationFacts(ctx context.Context, tx *sql.Tx, in event.ProjectEventWrite, policies definitiontx.EventPolicies) (event.CustomerFacts, error) {
	record, err := workitem.EventRecordTx(ctx, tx, in.TenantID, in.ProjectID, in.Resource.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return event.CustomerFacts{}, nil
	}
	if err != nil {
		return event.CustomerFacts{}, err
	}
	if policies == nil {
		return event.CustomerFacts{}, errors.New("missing revocation policy reader")
	}
	f := event.CustomerFacts{TenantID: in.TenantID, ProjectID: in.ProjectID, Record: record}
	return withPolicies(ctx, tx, policies, f, nil, nil, "", nil)
}

// Collect facts through the owners participating in this transaction. Missing
// evidence suppresses the customer copy. Storage failures abort the command.
func (read FactReaders) writeEvent(ctx context.Context, tx *sql.Tx, in event.ProjectEventWrite, rows workitemtx.EventRecords) (event.ProjectEvent, json.RawMessage, error) {
	var facts event.CustomerFacts
	if event.Supports(in.Type) {
		var err error
		facts, err = read.customerFacts(ctx, tx, in, rows)
		if errors.Is(err, sql.ErrNoRows) {
			facts = event.CustomerFacts{}
		} else if err != nil {
			return event.ProjectEvent{}, nil, err
		}
	}
	return outbox.WriteProjectEventTx(ctx, tx, in, facts)
}

func (read FactReaders) customerFacts(ctx context.Context, tx *sql.Tx, in event.ProjectEventWrite, rows workitemtx.EventRecords) (event.CustomerFacts, error) {
	tenant, project := in.TenantID, in.ProjectID
	f := event.CustomerFacts{TenantID: tenant, ProjectID: project}
	var err error
	switch in.Type {
	case "project.config_published":
		f.ConfigRevision, err = read.Config(ctx, tx, tenant, project, in.Resource.Revision)
		return f, err
	case event.RecordImportCompletedEvent:
		// The import owner supplies the final session row, including zero counts.
		summary, ok := in.Data.(event.ImportFacts)
		if !ok {
			return f, sql.ErrNoRows
		}
		f.Import = summary
		f.Record.ProjectID, f.Record.TypeID = project, summary.TypeID
		return withPolicies(ctx, tx, read.Policies, f, nil, nil, "", nil)
	}

	var fields, dropped []string
	var previous string
	if in.Type == "work_item.updated" || in.Type == event.RecordTypeChangedEvent {
		data, ok := in.Data.(map[string]any)
		if !ok {
			return f, sql.ErrNoRows
		}
		fields, _ = data["fieldIds"].([]string)
		previous, _ = data["previousTypeId"].(string)
		dropped, _ = data["droppedFieldIds"].([]string)
	}
	switch {
	case event.IsCrossSpaceLinkEvent(in.Type):
		link, ok := in.Data.(crossspace.LinkEvent)
		if !ok {
			return f, sql.ErrNoRows
		}
		d := link.Relation
		f.Link = event.LinkFacts{ID: d.ID, State: d.State, Source: endpoint(d.Source), Target: endpoint(d.Target)}
		f.Record, f.Related = linkRecord(link.Source), linkRecord(link.Target)
		return withPolicies(ctx, tx, read.Policies, f, nil, nil, "", nil)
	case in.Type == "work_item.linked" || in.Type == "work_item.unlinked":
		link, ok := in.Data.(workitemmodel.LinkEvent)
		if !ok {
			return f, sql.ErrNoRows
		}
		d := link.Definition
		f.Link = event.LinkFacts{ID: d.ID, Source: event.Endpoint{TypeID: d.SourceTypeID},
			Target: event.Endpoint{TypeID: d.TargetTypeID}, TargetFieldID: d.TargetFieldID}
		f.Record, f.Related = link.Source, link.Target
		var targetFields []string
		if d.TargetFieldID != "" {
			targetFields = []string{d.TargetFieldID}
		}
		return withPolicies(ctx, tx, read.Policies, f, nil, targetFields, "", nil)
	}
	f.Record, f.Related = rows.Record, rows.Related
	if f.Record.ID == "" {
		f.Record, err = workitem.EventRecordTx(ctx, tx, tenant, project, in.Resource.ID)
		if err != nil {
			return f, err
		}
	}
	f, err = withPolicies(ctx, tx, read.Policies, f, fields, nil, previous, dropped)
	if err != nil || (!event.IsRecordReviewElementEvent(in.Type) && in.Type != event.RecordReviewIssueRaisedEvent) {
		return f, err
	}
	f.Review = rows.Binding
	if f.Review.OriginRevision <= 0 || f.Review.SourceID != f.Record.ID || f.Review.ChildID != f.Related.ID || rows.ReviewNode.ID != f.Review.NodeID || f.Record.WorkflowID != f.Review.WorkflowID {
		return f, sql.ErrNoRows
	}
	// The command read this node from the pinned flow while holding the
	// source lock. A distinct origin revision needs independent evidence.
	if f.Record.FlowRevision == f.Review.OriginRevision {
		f.Review.Current = []event.NodeFact{rows.ReviewNode}
		f.Review.Origin = f.Review.Current
		return f, nil
	}
	err = read.Nodes(ctx, tx, tenant, f.Record, &f.Review)
	return f, err
}

func endpoint(p crossspace.CrossSpaceRelationEndpoint) event.Endpoint {
	return event.Endpoint{SpaceID: p.SpaceID, ProjectID: p.ProjectID, TypeID: p.TypeID, WorkflowIDs: p.WorkflowIDs}
}

func linkRecord(r crossspace.LinkRecord) event.RecordFacts {
	return event.RecordFacts{ProjectID: r.ProjectID, ID: r.ID, TypeID: r.TypeID, WorkflowID: r.FlowKey, Values: r.EventValues, Revision: r.Revision}
}

func withPolicies(ctx context.Context, tx *sql.Tx, load definitiontx.EventPolicies, f event.CustomerFacts,
	fields, relatedFields []string, previous string, dropped []string,
) (event.CustomerFacts, error) {
	requests := []definitiontx.EventPolicy{{ProjectID: f.Record.ProjectID, TypeID: f.Record.TypeID, Fields: fields}}
	if f.Related.ID != "" {
		requests = append(requests, definitiontx.EventPolicy{ProjectID: f.Related.ProjectID, TypeID: f.Related.TypeID, Fields: relatedFields})
	}
	if previous != "" {
		requests = append(requests, definitiontx.EventPolicy{ProjectID: f.ProjectID, TypeID: previous, Fields: dropped})
	}
	if err := load(ctx, tx, f.TenantID, requests); err != nil {
		return f, err
	}
	f.Record.Type, f.Record.SpaceID = requests[0].Type, requests[0].SpaceID
	if f.Related.ID != "" {
		f.Related.Type, f.Related.SpaceID = requests[1].Type, requests[1].SpaceID
	}
	if previous != "" {
		f.Previous = requests[len(requests)-1].Type
	}
	return f, nil
}
