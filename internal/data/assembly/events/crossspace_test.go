package events

import (
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func TestCrossSpaceProducer(t *testing.T) {
	tx := platformdb.NewTxManager(nil)
	hooks := NewEventHooks(NewCrossSpaceService(tx, workitembiz.NewCreationUsecase()))
	if hooks.OnProjectEvent == nil || hooks.Writer.ReplaceFieldBindings != nil || hooks.Writer.WriteInitialLinks != nil {
		t.Fatal("event producer must have the event hook only")
	}
	items := workitem.NewService(tx, workitem.RecordWriteCollaborators{})
	for _, callbacks := range []struct {
		name   string
		worker bool
	}{{"producer", false}, {"worker", true}} {
		c := items.CrossSpaceEventReaders()
		if callbacks.worker {
			c = items.CrossSpaceWorkerCollaborators()
		}
		if c.LoadSyncRecord == nil || c.LoadPinnedWorkflow == nil || c.CaptureNodeSnapshot == nil || c.ChangedNodeSchedules == nil {
			t.Fatalf("%s is missing event readers", callbacks.name)
		}
		if (c.PrepareFieldWrite != nil) != callbacks.worker || (c.PrepareNodeCompletion != nil) != callbacks.worker ||
			(c.PrepareStatusTransition != nil) != callbacks.worker || (c.WriteNodeAssignments != nil) != callbacks.worker {
			t.Fatalf("%s has the wrong commands", callbacks.name)
		}
	}
}
