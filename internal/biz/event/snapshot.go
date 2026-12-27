package event

import (
	"encoding/json"
	"slices"
	"time"
)

// CustomerFacts belongs to the producing transaction. Record is the subject
// (source for links), Related is its owner, review child or link target.
type CustomerFacts struct {
	TenantID, ProjectID string
	Record, Related     RecordFacts
	Previous            TypeFacts
	ConfigRevision      int64
	Import              ImportFacts
	Review              ReviewFacts
	Link                LinkFacts
}

type ImportFacts struct {
	ImportID      string `json:"importId"`
	Mode          string `json:"mode"`
	TypeID        string `json:"typeId"`
	Status        string `json:"status"`
	TotalRows     int    `json:"totalRows"`
	CreatedRows   int    `json:"createdRows"`
	UpdatedRows   int    `json:"updatedRows"`
	UnchangedRows int    `json:"unchangedRows"`
	FailedRows    int    `json:"failedRows"`
	SkippedRows   int    `json:"skippedRows"`
}

type ReviewFacts struct {
	SourceID, ChildID, WorkflowID, NodeID, ElementKey string
	OriginRevision                                    int64
	Origin, Current                                   []NodeFact
}

type NodeFact struct {
	ID         string `json:"id"`
	Restricted bool   `json:"restricted"`
}

type LinkFacts struct {
	ID, State, TargetFieldID string
	Source, Target           Endpoint
}

type Endpoint struct {
	ProjectID, SpaceID, TypeID string
	WorkflowIDs                []string
}

// CustomerSnapshot applies the catalogue and the occurrence-time evidence
// together. An unsupported or unproven event has no customer representation.
// Invalid producer envelopes remain write errors.
func CustomerSnapshot(payload []byte, f CustomerFacts) (*SubscriptionEvent, error) {
	e, err := ProjectSubscriptionEvent(payload)
	if err == errUnknownEvent {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if f.TenantID != e.TenantID || f.ProjectID != e.ProjectID {
		return nil, nil
	}
	switch e.Resource.Type {
	case "project_config":
		if f.ConfigRevision != e.Resource.Revision {
			return nil, nil
		}
	case "record_import":
		var summary ImportFacts
		data, err := json.Marshal(e.Data)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(data, &summary) != nil || summary != f.Import || !f.Record.Type.public(summary.TypeID) {
			return nil, nil
		}
	case "record_link", "cross_space_link":
		if !f.linkAllowed(e) {
			return nil, nil
		}
	case "work_item":
		if !f.workItemAllowed(e) {
			return nil, nil
		}
		e.Resource.Revision = 0
		if e.Type == "work_item.created" && e.text("origin") == "move" {
			delete(e.Data, "origin")
		}
		previous := f.Previous
		access := Access{
			Owner:    f.Related.DeletedAt == nil && f.Related.public(e.ProjectID, e.text("ownerId")),
			Previous: previous.public(e.text("previousTypeId")) && previous.Rules != nil && len(previous.Rules) == 0,
			Fields:   f.Record.Type.publicFields(), Dropped: previous.publicFields(),
		}
		if !access.narrow(&e) {
			return nil, nil
		}
	default:
		return nil, nil
	}
	return &e, nil
}

func (e SubscriptionEvent) text(key string) string {
	var s string
	if json.Unmarshal(e.Data[key], &s) != nil {
		return ""
	}
	return s
}

func (f CustomerFacts) workItemAllowed(e SubscriptionEvent) bool {
	r := f.Record
	if !r.public(e.ProjectID, e.Resource.ID) {
		return false
	}
	if IsRecordRecycleEvent(e.Type) {
		if e.Resource.Revision != r.Revision {
			return false
		}
		if e.Type == RecordDeletedEvent {
			var deleted time.Time
			return r.DeletedAt != nil && json.Unmarshal(e.Data["deletedAt"], &deleted) == nil && deleted.Equal(*r.DeletedAt)
		}
		return r.DeletedAt == nil && r.RecoveredRevision == r.Revision
	}
	if r.DeletedAt != nil {
		return false
	}
	if !IsRecordReviewElementEvent(e.Type) && e.Type != RecordReviewIssueRaisedEvent {
		return true
	}
	b := f.Review
	child := "issueRecordId"
	if IsRecordReviewElementEvent(e.Type) {
		if b.ElementKey == "" {
			return false
		}
		child = "deliverableId"
	}
	visible := func(n NodeFact) bool { return n.ID == b.NodeID && !n.Restricted }
	return e.Resource.Revision <= r.Revision && b.SourceID == r.ID && b.ChildID == e.text(child) &&
		b.WorkflowID == e.text("workflowId") && b.WorkflowID == r.WorkflowID && b.NodeID == e.text("nodeId") &&
		f.Related.public(e.ProjectID, b.ChildID) && (e.Type == RecordReviewElementTrimmedEvent || f.Related.DeletedAt == nil) &&
		b.OriginRevision > 0 && r.FlowRevision > 0 && slices.ContainsFunc(b.Origin, visible) && slices.ContainsFunc(b.Current, visible)
}

func (f CustomerFacts) linkAllowed(e SubscriptionEvent) bool {
	a, b, d := f.Record, f.Related, f.Link
	if d.ID != e.text("relationId") || a.Archived || b.Archived || a.DeletedAt != nil || b.DeletedAt != nil ||
		a.TypeID != d.Source.TypeID || b.TypeID != d.Target.TypeID {
		return false
	}
	if isRecordLinkEvent(e.Type) {
		return a.public(e.ProjectID, e.text("sourceId")) && b.public(e.ProjectID, e.text("targetId")) &&
			(d.TargetFieldID == "" || b.Type.publicField(d.TargetFieldID))
	}
	return d.State == "active" && d.Source.matches(a) && d.Target.matches(b) &&
		a.public(e.text("sourceProjectId"), e.text("sourceRecordId")) && b.public(e.text("targetProjectId"), e.text("targetRecordId"))
}

func (p Endpoint) matches(r RecordFacts) bool {
	return p.ProjectID == r.ProjectID && p.SpaceID != "" && p.SpaceID == r.SpaceID &&
		(len(p.WorkflowIDs) == 0 || slices.Contains(p.WorkflowIDs, r.WorkflowID))
}
