package archmap

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRequiredSQLRoots(t *testing.T) {
	root := t.TempDir()
	// Create each required root in scan order, after checking its diagnostic.
	for _, dir := range []string{"internal/domain", "internal/kernel/events"} {
		path := filepath.Join(root, dir)
		_, err := inspectMaintenanceWritePaths(root)
		if !os.IsNotExist(err) || !strings.Contains(err.Error(), path) {
			t.Fatalf("expected missing %s, got %v", path, err)
		}
		t.Log(err)
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inspectMaintenanceWritePaths(root); err != nil {
		t.Fatal(err)
	}
}

func TestSQLWritesDistinguishesMutationsFromQuotedContentAndLocks(t *testing.T) {
	source := `/* DELETE FROM hidden; /* nested */ */
WITH changed AS (UPDATE ONLY public."records" AS r SET title=$1 RETURNING id),
       removed AS (DELETE FROM search_documents USING changed RETURNING object_id)
INSERT INTO records SELECT id, 'DROP TABLE x; UPDATE other SET ok=false' FROM changed
ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title;
SELECT * FROM records FOR UPDATE;
SELECT * FROM records FOR NO KEY UPDATE;
SELECT $$INSERT INTO not_a_write$$;
COPY records(id) FROM STDIN;
MERGE INTO views USING changed ON true WHEN MATCHED THEN DELETE;
TRUNCATE TABLE ONLY event_projection_counts, public.event_projection_inbox;
DELETE FROM `
	writes, err := SQLWrites(source)
	want := []SQLWrite{
		{Operation: "update", Table: "public.records", Line: 2},
		{Operation: "delete", Table: "search_documents", Line: 3},
		{Operation: "insert", Table: "records", Line: 4},
		{Operation: "copy", Table: "records", Line: 9},
		{Operation: "merge", Table: "views", Line: 10},
		{Operation: "truncate", Table: "event_projection_counts", Line: 11},
		{Operation: "truncate", Table: "public.event_projection_inbox", Line: 11},
		{Operation: "delete", Line: 12},
	}
	if err != nil || !reflect.DeepEqual(writes, want) {
		t.Fatalf("SQLWrites = %#v, %v, want %#v", writes, err, want)
	}
}

func TestActiveSQLInventory(t *testing.T) {
	inventory, err := InspectSQLInventory("../../..")
	if err != nil {
		t.Fatal(err)
	}
	counts := inventory.Counts
	if inventory.SQLFile != ActiveBaselineSQL {
		t.Fatalf("active inventory uses %q, want %q", inventory.SQLFile, ActiveBaselineSQL)
	}
	if counts.Tables != 199 || counts.Functions != 62 || counts.Triggers != 44 || counts.ForeignKeys != 422 ||
		!reflect.DeepEqual(counts.TriggerTier, map[string]int{"A": 20, "B": 24, "C": 0}) ||
		inventory.Ledger.Name != "schema_migrations" {
		t.Fatalf("unexpected PostgreSQL inventory: %+v", counts)
	}
	var foundPlanningWrite, foundDynamicGoWrite bool
	var foundHolidayCalSeed, foundHolidayDaysSeed bool
	for _, function := range inventory.Functions {
		if function.Name == "enqueue_cross_project_node_start_jobs" &&
			slices.Equal(function.TransitiveWrites, []string{"cross_project_node_start_jobs"}) &&
			slices.Contains(function.Reads, "records") {
			foundPlanningWrite = true
		}
	}
	for _, path := range inventory.WritePaths {
		if path.Kind == "dynamic-go" {
			foundDynamicGoWrite = true
		}
		if path.Function == "SeedBuiltinHolidayCalendars" && path.Entry == "migrate" && path.Operation == "insert" {
			if slices.Equal(path.Tables, []string{"platform_holiday_calendars"}) {
				foundHolidayCalSeed = true
			}
			if slices.Equal(path.Tables, []string{"platform_holiday_calendar_days"}) {
				foundHolidayDaysSeed = true
			}
		}
	}
	if !foundPlanningWrite || foundDynamicGoWrite || !foundHolidayCalSeed || !foundHolidayDaysSeed {
		t.Fatalf("unexpected SQL inventory effects: planning write=%t dynamicGo=%t holiday seed=(%t,%t)",
			foundPlanningWrite, foundDynamicGoWrite, foundHolidayCalSeed, foundHolidayDaysSeed)
	}
}

func TestInspectSQLGoFileResolvesLegacyDynamicPlanningTeamMappings(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "internal", "store")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	const src = `package store
import (
	"context"
	"database/sql"
)
func commitPlanningTeam(ctx context.Context, tx *sql.Tx) error {
	for _, mapping := range []struct{ table, column string }{
		{"tenant_planning_team_members", "member_id"},
		{"tenant_planning_team_departments", "department_id"},
		{"tenant_planning_team_spaces", "space_id"},
	} {
		_, _ = tx.ExecContext(ctx, "DELETE FROM "+mapping.table+" WHERE true")
		_, _ = tx.ExecContext(ctx, "INSERT INTO "+mapping.table+" VALUES (1)")
	}
	return nil
}
`
	if err := os.WriteFile(filepath.Join(path, "planning_teams.go"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	items, _, err := inspectSQLGoFile(root, "internal/store/planning_teams.go", false)
	if err != nil {
		t.Fatal(err)
	}
	wantTables := []string{"tenant_planning_team_departments", "tenant_planning_team_members", "tenant_planning_team_spaces"}
	if len(items) != 2 || items[0].Kind != "dynamic-go" || items[0].Operation != "delete" ||
		items[1].Operation != "insert" || !slices.Equal(items[0].Tables, wantTables) || !slices.Equal(items[1].Tables, wantTables) {
		t.Fatalf("unexpected dynamic-go write paths: %+v", items)
	}
}

func TestInspectRuntimeSQLLockTableEnforcesTargetsAndMode(t *testing.T) {
	effects, err := InspectRuntimeSQL(
		`LOCK TABLE event_projection_inbox, public.event_projection_counts IN SHARE ROW EXCLUSIVE MODE`,
		nil, nil,
	)
	if err != nil {
		t.Fatalf("InspectRuntimeSQL valid LOCK TABLE: %v", err)
	}
	want := []SQLWrite{
		{Operation: "lock", Table: "event_projection_inbox", Line: 1},
		{Operation: "lock", Table: "public.event_projection_counts", Line: 1},
	}
	if !reflect.DeepEqual(effects.Writes, want) {
		t.Fatalf("LOCK TABLE writes = %#v, want %#v", effects.Writes, want)
	}
	for _, bad := range []string{
		`LOCK TABLE`,
		`LOCK TABLE event_projection_inbox IN BOGUS MODE`,
		`LOCK TABLE event_projection_inbox EXTRA`,
	} {
		if _, err := InspectRuntimeSQL(bad, nil, nil); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
