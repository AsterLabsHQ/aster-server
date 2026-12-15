package archmap

import (
	"strings"
	"testing"
)

func TestNamedConstraintInsertGrantsSelect(t *testing.T) {
	direct, err := InspectRuntimeSQL(`INSERT INTO jobs (id) VALUES ($1)
		ON CONFLICT ON CONSTRAINT jobs_pkey DO NOTHING`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var reports GrantReports
	err = WriteServiceGrants(&reports, SQLInventory{}, map[string]string{"jobs": "project"},
		map[string]RuntimeSQL{"planning": direct},
		map[string]ExceptionTasks{"planning": {Writes: map[string]string{"project": "C3"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reports.SQL.String(), "'aster_planning_runtime', 'jobs', 'project', 'si'") {
		t.Fatalf("expected only SELECT and INSERT on jobs:\n%s", reports.SQL.String())
	}
}
