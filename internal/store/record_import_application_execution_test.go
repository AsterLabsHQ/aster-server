package store

import (
	"database/sql"
	"testing"
)

func TestRecordImportApplicationExecutionIsTransactionAndProjectBound(t *testing.T) {
	actor := Principal{TenantID: "tenant", AppID: "app", InstallationID: "installation"}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	tx, otherTx := new(sql.Tx), new(sql.Tx)
	execution := &recordImportApplicationExecution{
		proof:     recordImportInstallationProof{tx: tx, subject: subject},
		sessionID: "queued-session",
		projects:  map[string]bool{"source": true},
		scopes:    []string{ApplicationScopeWorkItemsRead},
	}
	if err := execution.requireProject(tx, actor, "source", false); err != nil {
		t.Fatalf("read in the discovery transaction: %v", err)
	}
	if err := execution.requireInstallation(tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
		t.Fatalf("scoped read credential: %v", err)
	}

	otherActor := actor
	otherActor.InstallationID = "other-installation"
	withBearer := actor
	withBearer.appTokenDigest[0] = 1
	for _, test := range []struct {
		name string
		err  error
	}{
		{"another transaction", execution.requireProject(otherTx, actor, "source", false)},
		{"another installation", execution.requireProject(tx, otherActor, "source", false)},
		{"bearer identity mixed with import execution", execution.requireInstallation(tx, withBearer, ApplicationScopeWorkItemsRead, false)},
		{"peer outside the project set", execution.requireProject(tx, actor, "peer", false)},
		{"write with discovery proof", execution.requireProject(tx, actor, "source", true)},
		{"scope outside captured scopes", execution.requireInstallation(tx, actor, ApplicationScopeWorkItemsWrite, false)},
	} {
		if test.err == nil {
			t.Errorf("%s unexpectedly accepted", test.name)
		}
	}

	execution.proof.locked = true
	execution.scopes = append(execution.scopes, ApplicationScopeWorkItemsWrite)
	execution.projects["date-source"] = false
	if err := execution.requireProject(tx, actor, "source", true); err != nil {
		t.Fatalf("write in an admitted write project: %v", err)
	}
	if err := execution.requireProject(tx, actor, "date-source", false); err != nil {
		t.Fatalf("read in an admitted date source: %v", err)
	}
	if err := execution.requireProject(tx, actor, "date-source", true); err == nil {
		t.Error("date source read lock authorized a write")
	}
}
