package events

import (
	"reflect"
	"testing"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func TestCrossSpaceProducer(t *testing.T) {
	tx := platformdb.NewTxManager(nil)
	producer := NewCrossSpaceService(tx, crossspacetx.BindingCollaborators{})
	hooks := NewEventHooks(producer)
	if hooks.OnProjectEvent == nil || hooks.Writer.ReplaceFieldBindings != nil || hooks.Writer.WriteInitialLinks != nil {
		t.Fatal("event producer must have the event hook only")
	}
	// Inspect the actual injected callbacks without exposing the service's private
	// collaborators to callers or requiring a database transaction.
	c := reflect.ValueOf(producer).Elem().FieldByName("collaborators")
	for _, name := range []string{"CaptureEventAuthorizations", "LoadClosedReviewGate"} {
		if c.FieldByName(name).IsNil() {
			t.Errorf("producer is missing %s", name)
		}
	}
	for _, name := range []string{"LoadSyncCatalog", "LoadFlowCatalog", "LoadNodeSyncCatalog"} {
		if c.FieldByName("Sync").FieldByName(name).IsNil() {
			t.Errorf("producer is missing %s", name)
		}
	}
	readers := c.FieldByName("Worker")
	items := workitem.NewService(tx, workitem.RecordWriteCollaborators{})
	worker := reflect.ValueOf(items.CrossSpaceWorkerCollaborators())
	for i := 0; i < worker.NumField(); i++ {
		name := worker.Type().Field(i).Name
		if worker.Field(i).IsNil() {
			t.Errorf("worker is missing %s", name)
		}
		want := false
		switch name {
		case "LoadSyncRecord", "LoadPinnedWorkflow", "CaptureNodeSnapshot", "ChangedNodeSchedules":
			want = true
		}
		if present := !readers.FieldByName(name).IsNil(); present != want {
			t.Errorf("producer callback %s present = %t, want %t", name, present, want)
		}
	}
}
