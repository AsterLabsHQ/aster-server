package event

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

const (
	sourceID = "019b76b1-5d7d-703e-8113-4eba4b56b34a"
	targetID = "019b76b1-5d7d-703e-8113-4eba4b56b34b"
)

func snapshotJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func snapshotExample(t *testing.T, name string) (SubscriptionEvent, CustomerFacts) {
	t.Helper()
	e := SubscriptionEvent{
		ID: "event", TenantID: "tenant", ProjectID: "project", Type: name, SchemaVersion: 1,
		OccurredAt: time.Date(2026, 10, 20, 15, 30, 0, 0, time.UTC),
		Resource:   SubscriptionEventResource{Type: "work_item", ID: sourceID, Revision: 2},
		Actor:      &SubscriptionEventActor{Kind: "member", ApplicationID: "private"},
	}
	for _, entry := range EventCatalog() {
		if entry.Type == name {
			e.Data = entry.Example
		}
	}
	public := func(id string) TypeFacts {
		return TypeFacts{ID: id, Visibility: "project", ReadGroups: []string{}, Rules: []VisibilityRule{},
			Fields: map[string]FieldFacts{"priority": {Roles: []string{}, Groups: []string{}}, "severity": {Roles: []string{}, Groups: []string{}}}}
	}
	record := func(id string) RecordFacts {
		return RecordFacts{ID: id, ProjectID: e.ProjectID, TypeID: "delivery", Type: public("delivery"), Revision: 2,
			WorkflowID: "delivery-flow", FlowRevision: 1, Values: map[string]json.RawMessage{}}
	}
	f := CustomerFacts{TenantID: e.TenantID, ProjectID: e.ProjectID, Record: record(sourceID), Related: record(targetID),
		Previous: public("bug")}
	switch {
	case name == "project.config_published":
		e.Resource = SubscriptionEventResource{Type: "project_config", ID: e.ProjectID, Revision: 2}
		f.ConfigRevision = 2
	case name == RecordImportCompletedEvent:
		e.Resource = SubscriptionEventResource{Type: "record_import", ID: "019b76b1-5d7d-703e-8113-4eba4b56b34e"}
		f.Import = ImportFacts{ImportID: e.Resource.ID, Mode: "update", TypeID: "delivery", Status: "partially_succeeded",
			TotalRows: 100, UpdatedRows: 93, UnchangedRows: 5, FailedRows: 2}
	case name == "work_item.created":
		e.Data["ownerId"] = snapshotJSON(t, targetID)
	case name == RecordDeletedEvent:
		f.Record.DeletedAt = &e.OccurredAt
	case name == RecordRecoveredEvent:
		f.Record.RecoveredRevision = 2
	case IsRecordReviewElementEvent(name) || name == RecordReviewIssueRaisedEvent:
		key := "deliverableId"
		if name == RecordReviewIssueRaisedEvent {
			key = "issueRecordId"
		}
		e.Data[key] = snapshotJSON(t, targetID)
		f.Review = ReviewFacts{SourceID: sourceID, ChildID: targetID, WorkflowID: "delivery-flow", NodeID: "review",
			ElementKey: "element", OriginRevision: 1, Origin: []NodeFact{{ID: "review"}}, Current: []NodeFact{{ID: "review"}}}
	case isRecordLinkEvent(name):
		e.Data["sourceId"], e.Data["targetId"] = snapshotJSON(t, sourceID), snapshotJSON(t, targetID)
		e.Resource = SubscriptionEventResource{Type: "record_link", ID: RecordLinkResourceID(e.TenantID, e.ProjectID, "implements", sourceID, targetID)}
		f.Link = LinkFacts{ID: "implements", Source: Endpoint{TypeID: "delivery"}, Target: Endpoint{TypeID: "delivery"}, TargetFieldID: "priority"}
	case IsCrossSpaceLinkEvent(name):
		e.Resource = SubscriptionEventResource{Type: "cross_space_link", ID: "link"}
		e.Data["sourceProjectId"], e.Data["targetProjectId"] = snapshotJSON(t, e.ProjectID), snapshotJSON(t, "other")
		e.Data["sourceRecordId"], e.Data["targetRecordId"] = snapshotJSON(t, sourceID), snapshotJSON(t, targetID)
		f.Record.SpaceID, f.Related.SpaceID, f.Related.ProjectID = "a", "b", "other"
		f.Link = LinkFacts{ID: "implements", State: "active",
			Source: Endpoint{TypeID: "delivery", ProjectID: e.ProjectID, SpaceID: "a", WorkflowIDs: []string{"delivery-flow"}},
			Target: Endpoint{TypeID: "delivery", ProjectID: "other", SpaceID: "b"}}
	}
	return e, f
}

// Every catalogue entry must have a complete, independently checkable public example.
func TestCustomerSnapshotCatalog(t *testing.T) {
	for _, def := range EventCatalog() {
		t.Run(def.Type, func(t *testing.T) {
			e, f := snapshotExample(t, def.Type)
			// Normalize JSON values just as they are written by a producer.
			raw := snapshotJSON(t, e)
			var want SubscriptionEvent
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			if want.Resource.Type == "work_item" {
				want.Resource.Revision = 0
			}
			want.Actor = &SubscriptionEventActor{Kind: "member"}
			if IsRecordRecycleEvent(e.Type) {
				want.Actor = nil
			}
			e.Data["private"] = json.RawMessage(`"x"`)
			got, err := CustomerSnapshot(snapshotJSON(t, e), f)
			if err != nil || got == nil || !reflect.DeepEqual(*got, want) {
				t.Fatalf("snapshot = %+v, %v, want %+v", got, err, want)
			}
			stored, err := ReadSnapshot(snapshotJSON(t, got), e.TenantID, e.ProjectID, e.ID, e.Type)
			if err != nil || !reflect.DeepEqual(stored, want) {
				t.Fatalf("stored snapshot for %s changed on read: %v", e.Type, err)
			}
			f.TenantID = "other"
			if got, _ := CustomerSnapshot(raw, f); got != nil {
				t.Fatal("accepted wrong tenant")
			}
			f.TenantID, f.ProjectID = e.TenantID, "unrelated"
			if got, _ := CustomerSnapshot(raw, f); got != nil {
				t.Fatal("accepted wrong project")
			}
			if got, _ := CustomerSnapshot(raw, CustomerFacts{}); got != nil {
				t.Fatal("accepted missing evidence")
			}
		})
	}
}

func TestCustomerSnapshotActors(t *testing.T) {
	for _, tc := range []struct {
		actor ProjectEventActor
		want  *SubscriptionEventActor
	}{
		{ProjectEventActor{Kind: "system", CrossSpaceSyncJobID: "job"}, nil},
		{ProjectEventActor{Kind: "member", MemberID: "person"}, &SubscriptionEventActor{Kind: "member"}},
		{ProjectEventActor{Kind: "application", AppID: "app"}, nil},
		{ProjectEventActor{Kind: "application", AppID: "app", InstallationID: "installation", AutomationRunID: "run"},
			&SubscriptionEventActor{Kind: "application", ApplicationID: "app", InstallationID: "installation"}},
	} {
		e, f := snapshotExample(t, RecordAssigneesChangedEvent)
		raw := snapshotJSON(t, ProjectEvent{
			EventID: e.ID, Type: e.Type, SchemaVersion: e.SchemaVersion, OccurredAt: e.OccurredAt,
			TenantID: e.TenantID, ProjectID: e.ProjectID, Actor: tc.actor,
			Resource: ProjectEventResource{Type: "work_item", ID: sourceID, Revision: 2},
			Data:     map[string]any{"assigneeIds": []string{"person"}},
		})
		got, err := CustomerSnapshot(raw, f)
		if err != nil || got == nil || len(got.Data) != 0 || !reflect.DeepEqual(got.Actor, tc.want) {
			t.Errorf("unexpected %s actor or assignment data: %v", tc.actor.Kind, err)
		}
	}
}

func TestCustomerSnapshot(t *testing.T) {
	const (
		created  = "work_item.created"
		updated  = "work_item.updated"
		linked   = "work_item.linked"
		cross    = "work_item.cross_space_linked"
		issue    = RecordReviewIssueRaisedEvent
		added    = RecordReviewElementAddedEvent
		imported = RecordImportCompletedEvent
		changed  = RecordTypeChangedEvent
	)
	cases := []struct {
		label, kind string
		change      func(*SubscriptionEvent, *CustomerFacts)
		data        string // Empty means no customer event.
	}{
		{"unknown", "private", func(_ *SubscriptionEvent, _ *CustomerFacts) {}, ""},
		{"assignment", RecordAssigneesChangedEvent, func(e *SubscriptionEvent, _ *CustomerFacts) { e.Data["memberIds"] = json.RawMessage(`["lin"]`) }, `{}`},
		{"archived", "work_item.archived", func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Archived = true }, `{"archivedAt":"2026-10-20T15:30:00Z"}`},
		{"restore", "work_item.restored", func(_ *SubscriptionEvent, _ *CustomerFacts) {}, `{"previousArchivedAt":"2026-10-20T15:30:00Z"}`},
		{"configuration", "project.config_published", func(_ *SubscriptionEvent, f *CustomerFacts) { f.ConfigRevision = 1 }, ""},
		{"participants", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Type.Visibility = "participants" }, ""},
		{"group", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Type.ReadGroups = []string{"g"} }, ""},
		{"missing attributes", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Values = nil }, ""},
		{"missing audience", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Type.Rules = nil }, ""},
		{"missing read groups", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Type.ReadGroups = nil }, ""},
		{"missing type", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Type = TypeFacts{} }, ""},
		{"missing record", created, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.ID = "" }, ""},
		{"deleted", created, func(e *SubscriptionEvent, f *CustomerFacts) { f.Record.DeletedAt = &e.OccurredAt }, ""},
		{"owner restricted", created, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.Data = map[string]json.RawMessage{"ownerId": e.Data["ownerId"], "origin": json.RawMessage(`"move"`)}
			f.Related.Type.Visibility = "participants"
		}, `{}`},
		{"owner deleted", created, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.Data = map[string]json.RawMessage{"ownerId": e.Data["ownerId"]}
			f.Related.DeletedAt = &e.OccurredAt
		}, `{}`},
		{"owner missing", created, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.Data = map[string]json.RawMessage{"ownerId": e.Data["ownerId"]}
			f.Related = RecordFacts{}
		}, `{}`},
		{"fields", updated, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.Data["fieldIds"] = json.RawMessage(`["severity","hidden","missing","priority","severity"]`)
			f.Record.Type.Fields["hidden"] = FieldFacts{Roles: []string{"qa"}, Groups: []string{}}
		}, `{"fieldIds":["severity","priority","severity"],"titleChanged":true,"origin":"import","importId":"019b76b1-5d7d-703e-8113-4eba4b56b34e"}`},
		{"only restricted", updated, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.Data["titleChanged"] = json.RawMessage("false")
			f.Record.Type.Fields["priority"] = FieldFacts{Groups: []string{"g"}, Roles: []string{}}
		}, ""},
		{"title only", updated, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.Data = map[string]json.RawMessage{"titleChanged": json.RawMessage("true")}
			f.Record.Type.Fields = nil
		}, `{"titleChanged":true,"fieldIds":[]}`},
		{"previous rules", changed, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Previous.Rules = []VisibilityRule{{Match: "always"}} }, `{"typeId":"delivery","status":"completed","statusCategory":"in_progress","workflowId":"delivery-flow","fieldIds":["priority"],"droppedFieldIds":[]}`},
		{"dropped fields", changed, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Previous.Fields = nil; f.Record.Type.Fields = nil }, `{"previousTypeId":"bug","previousWorkflowId":"bug-flow","previousStatus":"in_progress","typeId":"delivery","status":"completed","statusCategory":"in_progress","workflowId":"delivery-flow","fieldIds":[],"droppedFieldIds":[]}`},
		{"wrong deletion instant", RecordDeletedEvent, func(e *SubscriptionEvent, f *CustomerFacts) {
			d := e.OccurredAt.Add(time.Second)
			f.Record.DeletedAt = &d
		}, ""},
		{"same instant", RecordDeletedEvent, func(e *SubscriptionEvent, _ *CustomerFacts) {
			e.Data["deletedAt"] = json.RawMessage(`"2026-10-20T16:30:00+01:00"`)
		}, `{"deletedAt":"2026-10-20T16:30:00+01:00"}`},
		{"stale deletion", RecordDeletedEvent, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Revision++ }, ""},
		{"stale recovery", RecordRecoveredEvent, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.RecoveredRevision-- }, ""},
		{"still deleted", RecordRecoveredEvent, func(e *SubscriptionEvent, f *CustomerFacts) { f.Record.DeletedAt = &e.OccurredAt }, ""},
		{"relation missing", linked, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Link.ID = "" }, ""},
		{"target field", linked, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Related.Type.Fields = nil }, ""},
		{"source type", linked, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Link.Source.TypeID = "another" }, ""},
		{"archived endpoint", "work_item.unlinked", func(_ *SubscriptionEvent, f *CustomerFacts) { f.Related.Archived = true }, ""},
		{"restricted endpoint", cross, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Related.Type.ReadGroups = []string{"g"} }, ""},
		{"wrong workflow", cross, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Link.Target.WorkflowIDs = []string{"other"} }, ""},
		{"wrong space", cross, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.SpaceID = "b" }, ""},
		{"inactive", "work_item.cross_space_unlinked", func(_ *SubscriptionEvent, f *CustomerFacts) { f.Link.State = "revoked" }, ""},
		{"missing binding", issue, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Review.SourceID = "" }, ""},
		{"wrong node", issue, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Review.NodeID = "other" }, ""},
		{"missing element", added, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Review.ElementKey = "" }, ""},
		{"future revision", added, func(e *SubscriptionEvent, _ *CustomerFacts) { e.Resource.Revision++ }, ""},
		{"flow changed", issue, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.WorkflowID = "other" }, ""},
		{"origin hidden", added, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Review.Origin[0].Restricted = true }, ""},
		{"current hidden", issue, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Review.Current[0].Restricted = true }, ""},
		{"child hidden", added, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Related.Type.Visibility = "participants" }, ""},
		{"child deleted", added, func(e *SubscriptionEvent, f *CustomerFacts) { f.Related.DeletedAt = &e.OccurredAt }, ""},
		{"trimmed child", RecordReviewElementTrimmedEvent, func(e *SubscriptionEvent, f *CustomerFacts) { f.Related.DeletedAt = &e.OccurredAt }, `{"workflowId":"delivery-flow","nodeId":"review","deliverableId":"019b76b1-5d7d-703e-8113-4eba4b56b34b"}`},
		{"import restricted", imported, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Record.Type.ReadGroups = []string{"g"} }, ""},
		{"deleted cross target", cross, func(e *SubscriptionEvent, f *CustomerFacts) { f.Related.DeletedAt = &e.OccurredAt }, ""},
		{"cross target project", cross, func(e *SubscriptionEvent, f *CustomerFacts) {
			e.ProjectID, f.ProjectID = "other", "other"
		}, `{"relationId":"implements","sourceProjectId":"project","sourceRecordId":"` + sourceID + `","targetProjectId":"other","targetRecordId":"` + targetID + `"}`},
		{"import counts", imported, func(_ *SubscriptionEvent, f *CustomerFacts) { f.Import.FailedRows++ }, ""},
		{"import incomplete", imported, func(e *SubscriptionEvent, _ *CustomerFacts) {
			delete(e.Data, "mode")
			delete(e.Data, "updatedRows")
			delete(e.Data, "unchangedRows")
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			e, f := snapshotExample(t, tc.kind)
			tc.change(&e, &f)
			got, err := CustomerSnapshot(snapshotJSON(t, e), f)
			if tc.data == "" {
				if got != nil {
					t.Fatal("event disclosed")
				}
				if err != nil && tc.label != "import incomplete" {
					t.Fatal(err)
				}
				return
			}
			if got == nil || err != nil {
				t.Fatalf("missing snapshot: %v", err)
			}
			var want map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.data), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Data, want) {
				t.Errorf("data = %s, want %s", snapshotJSON(t, got.Data), tc.data)
			}
		})
	}
}
