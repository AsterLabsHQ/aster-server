package projectevents

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestAuditWriterChecksAttributionAndLimitsEventTypes(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	// An unencodable payload stops the real outbox writer before its first SQL statement.
	appendEvent := func(subject authz.Subject, eventType string) error {
		return (AuditWriter{}).AppendProjectEvent(t.Context(), nil, workitemmodel.Actor{Subject: subject},
			"project", eventType, workitemmodel.ProjectEventResource{}, func() {})
	}
	events := []string{"work_item.node_confirmations_revoked", "work_item.related_view_settings_updated", "project.metric_board_access_updated",
		"work_item.export_created", "work_item.export_downloaded"}
	for _, action := range []string{"created", "updated", "deleted", "restored"} {
		events = append(events, "project.view_"+action, "project.metric_chart_"+action, "project.metric_board_"+action)
	}
	for _, name := range events {
		if err := appendEvent(authz.Subject{}, name); !errors.Is(err, authz.ErrInvalidSubject) {
			t.Errorf("%s: invalid actor returned %v", name, err)
		}
		var unsupported *json.UnsupportedTypeError
		if err := appendEvent(member, name); !errors.As(err, &unsupported) {
			t.Errorf("%s: expected outbox encoding failure, got %v", name, err)
		}
	}
	for _, name := range []string{eventmodel.RecordAssigneesChangedEvent, eventmodel.RecordRolesChangedEvent, eventmodel.RecordNodeAssigneesChangedEvent, "project.new_event"} {
		var unsupported *json.UnsupportedTypeError
		if err := appendEvent(member, name); err == nil || errors.As(err, &unsupported) {
			t.Errorf("%s: expected rejection before writing to the outbox, got %v", name, err)
		}
	}
}
