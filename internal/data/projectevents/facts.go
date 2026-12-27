package projectevents

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	crossspace "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// Collect facts through the owners participating in this transaction. Missing
// evidence suppresses the customer copy. Storage failures abort the command.
func writeEvent(ctx context.Context, tx *sql.Tx, in event.ProjectEventWrite) (event.ProjectEvent, json.RawMessage, error) {
	var facts event.CustomerFacts
	if event.Supports(in.Type) {
		var err error
		facts, err = customerFacts(ctx, tx, in)
		if errors.Is(err, sql.ErrNoRows) {
			facts = event.CustomerFacts{}
		} else if err != nil {
			return event.ProjectEvent{}, nil, err
		}
	}
	return outbox.WriteProjectEventTx(ctx, tx, in, facts)
}

func customerFacts(ctx context.Context, tx *sql.Tx, in event.ProjectEventWrite) (event.CustomerFacts, error) {
	tenant, project := in.TenantID, in.ProjectID
	f := event.CustomerFacts{TenantID: tenant, ProjectID: project}
	var err error
	switch in.Type {
	case "project.config_published":
		f.ConfigRevision, err = definition.EventConfigTx(ctx, tx, tenant, project, in.Resource.Revision)
		return f, err
	case event.RecordImportCompletedEvent:
		// The import owner supplies the final session row, including zero counts.
		summary, ok := in.Data.(event.ImportFacts)
		if !ok {
			return f, sql.ErrNoRows
		}
		f.Import = summary
		f.Record.Type, _, err = definition.EventTypeTx(ctx, tx, tenant, project, summary.TypeID, nil)
		return f, err
	}

	var refs struct {
		OwnerID, PreviousTypeID, RelationID, SourceID, TargetID, DeliverableID, IssueRecordID string
		FieldIDs, DroppedFieldIDs                                                             []string
	}
	switch in.Type {
	case "work_item.created", "work_item.updated", event.RecordTypeChangedEvent, "work_item.linked", "work_item.unlinked",
		event.RecordReviewElementAddedEvent, event.RecordReviewElementTrimmedEvent, event.RecordReviewIssueRaisedEvent:
		raw, err := json.Marshal(in.Data)
		if err != nil {
			return f, err
		}
		if err = json.Unmarshal(raw, &refs); err != nil {
			return f, err
		}
	}
	source, target := in.Resource.ID, ""
	from, to := project, project
	var targetFields []string
	switch {
	case event.IsCrossSpaceLinkEvent(in.Type):
		link, ok := in.Data.(crossspace.LinkEvent)
		if !ok {
			return f, sql.ErrNoRows
		}
		d := link.Relation
		f.Link = event.LinkFacts{ID: d.ID, State: d.State, Source: endpoint(d.Source), Target: endpoint(d.Target)}
		source, target = link.SourceRecordID, link.TargetRecordID
		from, to = link.SourceProjectID, link.TargetProjectID
	case in.Type == "work_item.linked" || in.Type == "work_item.unlinked":
		f.Link, err = definition.EventRelationTx(ctx, tx, tenant, project, refs.RelationID)
		if err != nil {
			return f, err
		}
		source, target = refs.SourceID, refs.TargetID
		if f.Link.TargetFieldID != "" {
			targetFields = []string{f.Link.TargetFieldID}
		}
	case in.Type == "work_item.created":
		target = refs.OwnerID
	case event.IsRecordReviewElementEvent(in.Type):
		target = refs.DeliverableID
	case in.Type == event.RecordReviewIssueRaisedEvent:
		target = refs.IssueRecordID
	case in.Type == event.RecordTypeChangedEvent && refs.PreviousTypeID != "":
		f.Previous, _, err = definition.EventTypeTx(ctx, tx, tenant, project, refs.PreviousTypeID, refs.DroppedFieldIDs)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return f, err
		}
	}
	record := func(project, id string, fields []string) (event.RecordFacts, error) {
		r, err := workitem.EventRecordTx(ctx, tx, tenant, project, id)
		if err != nil {
			return r, err
		}
		r.Type, r.SpaceID, err = definition.EventTypeTx(ctx, tx, tenant, project, r.TypeID, fields)
		return r, err
	}
	f.Record, err = record(from, source, refs.FieldIDs)
	if err != nil || target == "" {
		return f, err
	}
	f.Related, err = record(to, target, targetFields)
	if err != nil {
		if in.Type == "work_item.created" && errors.Is(err, sql.ErrNoRows) {
			return f, nil
		}
		return f, err
	}
	switch {
	case event.IsRecordReviewElementEvent(in.Type):
		f.Review, err = planning.ReviewBindingTx(ctx, tx, tenant, project, source, target)
	case in.Type == event.RecordReviewIssueRaisedEvent:
		f.Review, err = review.ReviewBindingTx(ctx, tx, tenant, project, source, target)
	default:
		return f, nil
	}
	if err != nil {
		return f, err
	}
	err = definition.EventNodesTx(ctx, tx, tenant, f.Record, &f.Review)
	return f, err
}

func endpoint(p crossspace.CrossSpaceRelationEndpoint) event.Endpoint {
	return event.Endpoint{SpaceID: p.SpaceID, ProjectID: p.ProjectID, TypeID: p.TypeID, WorkflowIDs: p.WorkflowIDs}
}
