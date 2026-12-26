package workitem

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordHistoryProjectsOnlyDisplayDetails(t *testing.T) {
	const commentID = "019b76b1-5d7d-703e-8113-4eba4b56b34c"
	tests := []struct {
		name, event, details, want string
		readable                   map[string]bool
		readableComments           map[string]bool
		redactOpinion              bool
	}{
		{
			name:     "editable fields",
			event:    "work_item.updated",
			details:  `{"titleChanged":true,"fieldIds":["summary","internal-note"],"recordRevision":17}`,
			want:     `{"fieldIds":["summary"],"titleChanged":true}`,
			readable: map[string]bool{"summary": true},
		},
		{
			name:    "visible status",
			event:   "work_item.status_changed",
			details: `{"previousStatus":"open","status":"done","internalMetadata":{"source":"workflow"}}`,
			want:    `{"previousStatus":"open","status":"done"}`,
		},
		{
			name:    "public schedule",
			event:   "work_item.schedule_changed",
			details: `{"previousSchedule":null,"schedule":{"startDate":"2026-12-10","estimateMinutes":240,"internalMetadata":{"source":"calendar"}}}`,
			want:    `{"previousSchedule":null,"schedule":{"estimateMinutes":240,"startDate":"2026-12-10"}}`,
		},
		{
			name:    "plan activity dependency change",
			event:   "work_item.plan_activity_dependencies_updated",
			details: `{"setCount":2,"removeCount":1,"recordRevision":18}`,
			want:    `{"removeCount":1,"setCount":2}`,
		},
		{
			name:    "task dependency change",
			event:   "work_item.task_dependencies_updated",
			details: `{"setCount":3,"removeCount":0,"recordRevision":19}`,
			want:    `{"removeCount":0,"setCount":3}`,
		},
		{
			name:    "cross project plan dependency change",
			event:   "work_item.cross_project_plan_dependency_updated",
			details: `{"operation":"set","kind":"finish_to_start","internalNote":"drop"}`,
			want:    `{"kind":"finish_to_start","operation":"set"}`,
		},
		{
			name:    "node confirmation override",
			event:   "work_item.node_confirmation_overridden",
			details: `{"nodeId":"review","attempt":1,"workflowId":"review-flow","businessLineId":"review","delegationRole":"super_admin"}`,
			want:    `{"attempt":1,"nodeId":"review","workflowId":"review-flow"}`,
		},
		{
			name:    "node confirmations revoked",
			event:   "work_item.node_confirmations_revoked",
			details: `{"attempts":[{"nodeId":"verify","attempt":2,"internal":"drop"}],"extra":true}`,
			want:    `{"attempts":[{"attempt":2,"nodeId":"verify"}]}`,
		},
		{
			name:             "readable comment mention",
			event:            "work_item.comment_mentioned",
			details:          `{"commentId":"` + commentID + `","commentRevision":2,"mentionMemberIds":["lin","zhou"],"extra":true}`,
			want:             `{"commentId":"` + commentID + `","commentRevision":2,"mentionMemberIds":["lin","zhou"]}`,
			readableComments: map[string]bool{commentID: true},
		},
		{
			name:    "deleted comment mention",
			event:   "work_item.comment_mentioned",
			details: `{"commentId":"` + commentID + `","commentRevision":2,"mentionMemberIds":["lin","zhou"]}`,
			want:    `{"commentId":"` + commentID + `","commentRevision":2}`,
		},
		{
			name:          "private opinion and blocking vote",
			event:         "work_item.node_confirmed",
			details:       `{"nodeId":"review","attempt":2,"workflowId":"review-flow","completed":false,"conclusionId":"nogo","conclusionRevised":true,"conclusionBlocked":true}`,
			want:          `{"attempt":2,"completed":false,"nodeId":"review","workflowId":"review-flow"}`,
			redactOpinion: true,
		},
		{
			name:    "own opinion and blocking vote",
			event:   "work_item.node_confirmed",
			details: `{"nodeId":"review","attempt":2,"workflowId":"review-flow","completed":false,"conclusionId":"nogo","conclusionRevised":true,"conclusionBlocked":true}`,
			want:    `{"attempt":2,"completed":false,"conclusionBlocked":true,"conclusionId":"nogo","conclusionRevised":true,"nodeId":"review","workflowId":"review-flow"}`,
		},
		{
			name:    "unknown event",
			event:   "work_item.internal_unknown",
			details: `{"secret":"drop"}`,
			want:    `{}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := workitembiz.RecordHistoryEntry{Type: tt.event, Data: json.RawMessage(tt.details)}
			if err := projectRecordHistoryData(t.Context(), recordAccess{}, workitembiz.Record{}, tt.readable, true, nil, tt.readableComments, tt.redactOpinion, &entry); err != nil {
				t.Fatal(err)
			}
			if string(entry.Data) != tt.want {
				t.Fatalf("got %s, want %s", entry.Data, tt.want)
			}
		})
	}
}

func TestRecordHistoryProjectsEntryAudiences(t *testing.T) {
	const commentID = "019b76b1-5d7d-703e-8113-4eba4b56b34c"
	memberAccess := func(memberID string, admin bool) recordAccess {
		t.Helper()
		subject, err := authz.NewMemberSubject("demo", memberID)
		if err != nil {
			t.Fatal(err)
		}
		return recordAccess{actor: workitembiz.Actor{Subject: subject}, admin: admin}
	}

	t.Run("node confirmed blocking vote", func(t *testing.T) {
		raw := `{"nodeId":"verify","attempt":1,"workflowId":"delivery","completed":false,"conclusionId":"nogo","conclusionRevised":true,"conclusionBlocked":true}`
		opinion := RecordHistoryChange{Field: nodeReviewOpinionHistoryField, After: json.RawMessage(`{"conclusionId":"nogo"}`)}
		for _, tc := range []struct {
			name        string
			access      recordAccess
			wantData    string
			wantChanges int
		}{
			{
				name:        "voter",
				access:      memberAccess("lin", false),
				wantData:    `{"attempt":1,"completed":false,"conclusionBlocked":true,"conclusionId":"nogo","conclusionRevised":true,"nodeId":"verify","workflowId":"delivery"}`,
				wantChanges: 1,
			},
			{
				name:        "other member",
				access:      memberAccess("zhou", false),
				wantData:    `{"attempt":1,"completed":false,"nodeId":"verify","workflowId":"delivery"}`,
				wantChanges: 0,
			},
			{
				name:        "administrator",
				access:      memberAccess("admin", true),
				wantData:    `{"attempt":1,"completed":false,"conclusionBlocked":true,"conclusionId":"nogo","conclusionRevised":true,"nodeId":"verify","workflowId":"delivery"}`,
				wantChanges: 1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entry := workitembiz.RecordHistoryEntry{
					Type:    "work_item.node_confirmed",
					Actor:   workitemmodel.RecordHistoryActor{ID: "lin"},
					Data:    json.RawMessage(raw),
					Changes: []RecordHistoryChange{opinion},
				}
				if err := projectRecordHistoryEntry(t.Context(), tc.access, workitembiz.Record{}, nil, nil, nil, nil, &entry); err != nil {
					t.Fatal(err)
				}
				if string(entry.Data) != tc.wantData || len(entry.Changes) != tc.wantChanges {
					t.Fatalf("got data=%s changes=%d, want data=%s changes=%d", entry.Data, len(entry.Changes), tc.wantData, tc.wantChanges)
				}
			})
		}
	})

	t.Run("node confirmation override", func(t *testing.T) {
		raw := `{"nodeId":"review","attempt":1,"workflowId":"review-flow","businessLineId":"review","delegationRole":"super_admin"}`
		reason := RecordHistoryChange{Field: nodeConfirmationOverrideReasonField, After: json.RawMessage(`"offline approval"`)}
		wantData := `{"attempt":1,"nodeId":"review","workflowId":"review-flow"}`
		for _, tc := range []struct {
			name        string
			access      recordAccess
			wantChanges int
		}{
			{"actor", memberAccess("zhou", false), 1},
			{"other member", memberAccess("lin", false), 0},
			{"administrator", memberAccess("admin", true), 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entry := workitembiz.RecordHistoryEntry{
					Type:    "work_item.node_confirmation_overridden",
					Actor:   workitemmodel.RecordHistoryActor{ID: "zhou"},
					Data:    json.RawMessage(raw),
					Changes: []RecordHistoryChange{reason},
				}
				if err := projectRecordHistoryEntry(t.Context(), tc.access, workitembiz.Record{}, nil, nil, nil, nil, &entry); err != nil {
					t.Fatal(err)
				}
				if string(entry.Data) != wantData || len(entry.Changes) != tc.wantChanges {
					t.Fatalf("got data=%s changes=%d, want data=%s changes=%d", entry.Data, len(entry.Changes), wantData, tc.wantChanges)
				}
			})
		}
	})

	t.Run("comment mentioned live and deleted", func(t *testing.T) {
		raw := `{"commentId":"` + commentID + `","commentRevision":1,"mentionMemberIds":["lin"]}`
		liveWant := `{"commentId":"` + commentID + `","commentRevision":1,"mentionMemberIds":["lin"]}`
		deletedWant := `{"commentId":"` + commentID + `","commentRevision":1}`
		for _, tc := range []struct {
			name             string
			access           recordAccess
			readableComments map[string]bool
			want             string
		}{
			{"member readable", memberAccess("chen", false), map[string]bool{commentID: true}, liveWant},
			{"member deleted", memberAccess("chen", false), nil, deletedWant},
			{"administrator readable", memberAccess("admin", true), map[string]bool{commentID: true}, liveWant},
			{"administrator deleted", memberAccess("admin", true), nil, deletedWant},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entry := workitembiz.RecordHistoryEntry{
					Type:  "work_item.comment_mentioned",
					Actor: workitemmodel.RecordHistoryActor{ID: "admin"},
					Data:  json.RawMessage(raw),
				}
				if err := projectRecordHistoryEntry(t.Context(), tc.access, workitembiz.Record{}, nil, nil, nil, tc.readableComments, &entry); err != nil {
					t.Fatal(err)
				}
				if string(entry.Data) != tc.want {
					t.Fatalf("got %s, want %s", entry.Data, tc.want)
				}
			})
		}
	})

	t.Run("type changed redacts unreadable previous type and fields", func(t *testing.T) {
		raw := `{"previousTypeId":"secret_bug","typeId":"story","previousStatus":"open","status":"todo","statusCategory":"todo","previousWorkflowId":"bug-flow","workflowId":"story-flow","fieldIds":["summary","hidden_target"],"droppedFieldIds":["secret_note"]}`
		entry := workitembiz.RecordHistoryEntry{
			Type:  eventmodel.RecordTypeChangedEvent,
			Actor: workitemmodel.RecordHistoryActor{ID: "admin"},
			Data:  json.RawMessage(raw),
			Changes: []RecordHistoryChange{
				{FieldID: "summary", Field: "summary", Before: json.RawMessage(`"old"`), After: json.RawMessage(`"new"`)},
				{FieldID: "hidden_target", Field: "hidden_target", After: json.RawMessage(`"secret"`)},
			},
		}
		scope := &recordHistoryTypeScope{
			currentTypeID: "story",
			cache: map[string]recordHistoryTypeReadability{
				"story":      {readable: true, fields: map[string]bool{"summary": true}},
				"secret_bug": {readable: false, fields: map[string]bool{}},
			},
		}
		err := projectRecordHistoryEntry(t.Context(), memberAccess("chen", false), workitembiz.Record{TypeID: "story"},
			map[string]bool{"summary": true}, scope, nil, nil, &entry)
		if err != nil {
			t.Fatal(err)
		}
		wantData := `{"droppedFieldIds":[],"fieldIds":["summary"],"status":"todo","statusCategory":"todo","typeId":"story","workflowId":"story-flow"}`
		if string(entry.Data) != wantData {
			t.Fatalf("got data=%s, want %s", entry.Data, wantData)
		}
		if len(entry.Changes) != 1 || entry.Changes[0].FieldID != "summary" || len(entry.Changes[0].Before) != 0 {
			t.Fatalf("unexpected changes after redaction: %+v", entry.Changes)
		}
	})
}
