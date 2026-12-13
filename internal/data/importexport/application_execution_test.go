package importexport

import (
	"database/sql"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
)

func TestRecordImportApplicationExecutionIsTransactionAndProjectBound(t *testing.T) {
	subject, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	tx, otherTx := new(sql.Tx), new(sql.Tx)
	execution := &importApplicationExecution{
		proof:     importInstallationProof{tx: tx, subject: subject},
		sessionID: "queued-session",
		projects:  map[string]bool{"source": true},
		scopes:    []string{importWorkItemsRead},
	}
	var noBearer [32]byte
	if err := execution.RequireProject(tx, subject, noBearer, "source", false); err != nil {
		t.Fatalf("read in the discovery transaction: %v", err)
	}
	if err := execution.RequireInstallation(tx, subject, noBearer, importWorkItemsRead, false); err != nil {
		t.Fatalf("scoped read credential: %v", err)
	}

	other, err := authz.NewInstallationSubject("tenant", "app", "other-installation")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		err  error
	}{
		{"another transaction", execution.RequireProject(otherTx, subject, noBearer, "source", false)},
		{"another installation", execution.RequireProject(tx, other, noBearer, "source", false)},
		{"bearer identity mixed with import execution", execution.RequireInstallation(tx, subject, [32]byte{1}, importWorkItemsRead, false)},
		{"peer outside the project set", execution.RequireProject(tx, subject, noBearer, "peer", false)},
		{"write with discovery proof", execution.RequireProject(tx, subject, noBearer, "source", true)},
		{"scope outside captured scopes", execution.RequireInstallation(tx, subject, noBearer, importWorkItemsWrite, false)},
	} {
		if test.err == nil {
			t.Errorf("%s unexpectedly accepted", test.name)
		}
	}

	ctx := importexporttx.WithApplicationExecution(t.Context(), execution)
	if err := RequireApplicationExecutionSession(ctx, execution.sessionID); err != nil {
		t.Fatalf("read session authority: %v", err)
	}
	if err := RequireApplicationExecutionSession(ctx, "another-queued-session"); err == nil {
		t.Error("queued import proof authorized another session")
	}
	execution.proof.locked = true
	execution.scopes = append(execution.scopes, importWorkItemsWrite)
	execution.projects["date-source"] = false
	if err := execution.RequireProject(tx, subject, noBearer, "source", true); err != nil {
		t.Fatalf("write in an admitted write project: %v", err)
	}
	if err := execution.RequireProject(tx, subject, noBearer, "date-source", false); err != nil {
		t.Fatalf("read in an admitted date source: %v", err)
	}
	if err := execution.RequireProject(tx, subject, noBearer, "date-source", true); err == nil {
		t.Error("date source read lock authorized a write")
	}
}
