package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestRecordPresetCommandAdmission(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	s := new(Service)
	ctx := t.Context()
	for _, subject := range []authz.Subject{app, delegated, member} {
		actor := workitembiz.Actor{Subject: subject}
		_, createErr := s.CreateRecordPreset(ctx, actor, "project", workitembiz.CreateRecordPresetInput{TypeID: "bug", Name: "name"})
		_, updateErr := s.UpdateRecordPreset(ctx, actor, "project", "id", workitembiz.UpdateRecordPresetInput{
			Revision: 1, Values: map[string]json.RawMessage{},
		})
		deleteErr := s.DeleteRecordPreset(ctx, actor, "project", "id", 1)
		for _, err := range []error{createErr, updateErr, deleteErr} {
			if subject == member {
				if !errors.Is(err, platformdb.ErrNilDB) {
					t.Fatalf("transaction error = %v", err)
				}
			} else if !errs.HasCode(err, "application_operation_forbidden") {
				t.Fatalf("command as %v = %v", subject.Kind(), err)
			}
		}
	}
}

func TestRecordPresetEvent(t *testing.T) {
	ctx, tx := t.Context(), new(sql.Tx)
	preset := workitembiz.RecordPreset{
		ID: "id", TypeID: "bug", Revision: 2, Name: "name", Description: "description", Title: "title",
		Values: map[string]json.RawMessage{"private": json.RawMessage("1")},
	}
	s := new(Service)
	if err := s.appendRecordPresetEvent(ctx, tx, workitembiz.Actor{}, "project", recordPresetUpdatedEvent, preset); err == nil {
		t.Fatal("missing event writer must fail the transaction")
	}
	failure := errors.New("event failed")
	s.projectEvents = func(_ context.Context, eventTx *sql.Tx, _ workitembiz.Actor, projectID, eventType string, resource ProjectEventResource, data any, _ workitemtx.EventDetails) error {
		if eventTx != tx || projectID != "project" || eventType != recordPresetUpdatedEvent ||
			resource.ID != preset.ID || resource.Type != "record_preset" || resource.Revision != preset.Revision {
			t.Fatalf("event target = %v, %s, %s, %+v", eventTx, projectID, eventType, resource)
		}
		fields, ok := data.(map[string]any)
		if !ok || len(fields) != 3 || fields["name"] != preset.Name || fields["typeId"] != preset.TypeID || fields["presetId"] != preset.ID {
			t.Fatalf("unexpected preset event body: %+v", data)
		}
		return failure
	}
	if err := s.appendRecordPresetEvent(ctx, tx, workitembiz.Actor{}, "project", recordPresetUpdatedEvent, preset); !errors.Is(err, failure) {
		t.Fatalf("append failure = %v", err)
	}
}
