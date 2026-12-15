package pipeline

import (
	"reflect"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
)

func TestEmbeddedCommandScopes(t *testing.T) {
	bindings := NewBindingCollaborators(projectevents.New(notification.ProjectEventWriter()))
	repo := events.NewCrossSpaceService(platformdb.NewTxManager(nil), bindings)
	collaborators := reflect.ValueOf(repo).Elem().FieldByName("collaborators")
	if collaborators.FieldByName("Bindings").FieldByName("AppendBindingEvent").IsNil() {
		t.Fatal("configuration publication needs the binding event")
	}
	hooks := NewBindingHooks(repo)
	if hooks.OnProjectEvent == nil || hooks.Writer.ReplaceFieldBindings == nil || hooks.Writer.WriteInitialLinks != nil {
		t.Fatal("project needs event production and field bindings only")
	}
	consumer := NewCrossSpaceRepo(platformdb.NewTxManager(nil), workitembiz.NewCreationUsecase())
	worker := reflect.ValueOf(consumer).Elem().FieldByName("collaborators").FieldByName("Worker")
	for i := 0; i < worker.NumField(); i++ {
		if worker.Field(i).IsNil() {
			t.Errorf("cross-space consumer is missing %s", worker.Type().Field(i).Name)
		}
	}
	full := NewCrossSpaceHooks(consumer)
	if full.OnProjectEvent == nil || full.Writer.ReplaceFieldBindings == nil || full.Writer.WriteInitialLinks == nil {
		t.Fatal("full pipeline needs both commands")
	}
	gates := review.GateReader()
	if gates.HasOpenReviewIssues == nil || gates.ClosedIssueSources == nil || gates.LoadClosedReviewGate == nil ||
		gates.MoveReviewIssueGates != nil || review.Writer().MoveReviewIssueGates == nil {
		t.Fatal("only the full review writer may move issue gates")
	}
}
