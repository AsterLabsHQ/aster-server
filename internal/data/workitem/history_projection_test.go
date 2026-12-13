package workitem

import (
	"encoding/json"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestRecordHistoryProjectsOnlyDisplayDetails(t *testing.T) {
	tests := []struct {
		name, event, details, want string
		readable                   map[string]bool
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
			name:    "dependency change",
			event:   "work_item.plan_activity_dependencies_updated",
			details: `{"setCount":2,"removeCount":1,"recordRevision":18}`,
			want:    `{}`,
		},
		{
			name:          "private opinion",
			event:         "work_item.node_confirmed",
			details:       `{"nodeId":"review","attempt":2,"conclusionId":"approve","conclusionRevised":true}`,
			want:          `{"attempt":2,"nodeId":"review"}`,
			redactOpinion: true,
		},
		{
			name:    "own opinion",
			event:   "work_item.node_confirmed",
			details: `{"nodeId":"review","attempt":2,"conclusionId":"approve","conclusionRevised":true}`,
			want:    `{"attempt":2,"conclusionId":"approve","conclusionRevised":true,"nodeId":"review"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := workitembiz.RecordHistoryEntry{Type: tt.event, Data: json.RawMessage(tt.details)}
			if err := projectRecordHistoryData(t.Context(), recordAccess{}, tt.readable, tt.redactOpinion, &entry); err != nil {
				t.Fatal(err)
			}
			if string(entry.Data) != tt.want {
				t.Fatalf("got %s, want %s", entry.Data, tt.want)
			}
		})
	}
}
