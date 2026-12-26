package workitem

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestAutomationAssignmentDoesNotGrantApplicationUpdates(t *testing.T) {
	installation, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authz.NewMemberSubject("tenant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(installation, member)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []authz.Subject{installation, delegated} {
		for _, ids := range [][]string{{"member"}, {}} {
			_, err := normalizeRecordUpdate(workitembiz.Actor{Subject: subject}, workitemtx.UpdateRecordTxInput{Revision: 1, AssigneeIDs: ids})
			if !errs.HasCode(err, "application_operation_forbidden") {
				t.Errorf("direct assignment by %v with %v got %v", subject.Kind(), ids, err)
			}
		}
	}
	update := recordUpdate{assigneeResult: new(automationmodel.AutomationAssigneeResult)}
	if update.ordinaryFieldsOnly() {
		t.Fatal("assignment would use the shared project lock")
	}
}
