package pipeline

import (
	"reflect"
	"testing"

	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestRecordCreationPlanningHooks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		build    PlanningHooksBuilder
		creation bool
	}{
		{"project", ProjectPlanningHooks(), false},
		{"full", FullPlanningHooks(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := NewWorkItemRepo(platformdb.NewTxManager(nil), crossspacetx.Hooks{},
				workitembiz.NewCreationUsecase(), review.Writer(), workitemtx.NotificationIntentReader{},
				filesbiz.Limits{}, nil, tc.build, nil, NoHandover())
			hooks := reflect.ValueOf(items).Elem().FieldByName("planningHooks")
			schedule := hooks.FieldByName("PlanDeliverableAndSchedule")
			if hooks.FieldByName("InsertTaskOnCreate").FieldByName("InsertTask").IsNil() ||
				schedule.FieldByName("ValidateAutomationDeliverables").IsNil() {
				t.Fatal("sample tasks and automation previews require planning callbacks")
			}
			for _, name := range []string{"NormalizeCreateTaskTemplate", "SelectCreateTaskTemplate", "ApplyCreateTaskTemplate", "CheckTaskTemplateReplayNodeAccess"} {
				if got := !schedule.FieldByName(name).IsNil(); got != tc.creation {
					t.Errorf("%s bound = %v, want %v", name, got, tc.creation)
				}
			}
			for _, name := range []string{"Plan", "Apply"} {
				if got := !hooks.FieldByName("RecordPendingDateRuleOnCreate").FieldByName(name).IsNil(); got != tc.creation {
					t.Errorf("RecordPendingDateRuleOnCreate.%s bound = %v, want %v", name, got, tc.creation)
				}
			}
		})
	}
}
