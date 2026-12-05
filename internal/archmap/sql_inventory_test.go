package archmap

import (
	"reflect"
	"slices"
	"testing"
)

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

func TestFrozenSQLInventory(t *testing.T) {
	inventory, err := InspectSQLInventory("../..")
	if err != nil {
		t.Fatal(err)
	}
	counts := inventory.Counts
	if counts.Tables != 178 || counts.Functions != 71 || counts.Triggers != 56 || counts.ForeignKeys != 387 ||
		!reflect.DeepEqual(counts.TriggerTier, map[string]int{"A": 21, "B": 20, "C": 15}) ||
		inventory.Ledger.Name != "schema_migrations" {
		t.Fatalf("unexpected PostgreSQL inventory: %+v", counts)
	}
	var foundDynamicProjection, foundRelayEffects, foundPlanningMappings bool
	var foundHolidayCalSeed, foundHolidayDaysSeed bool
	for _, function := range inventory.Functions {
		if function.Name == "sync_automation_record_node_dates" &&
			slices.Contains(function.TransitiveWrites, "automation_record_node_dates") &&
			slices.Contains(function.Reads, "records") && len(function.Dynamic) == 4 {
			foundDynamicProjection = true
		}
	}
	for _, trigger := range inventory.Triggers {
		if trigger.Name == "relay_event_outbox_insert" && trigger.Tier == "C" &&
			slices.Equal(trigger.Writes, []string{"event_relay_queue", "event_relay_streams"}) {
			foundRelayEffects = true
		}
	}
	for _, path := range inventory.WritePaths {
		if path.Function == "commitPlanningTeam" &&
			slices.Equal(path.Tables, []string{"tenant_planning_team_departments", "tenant_planning_team_members", "tenant_planning_team_spaces"}) {
			foundPlanningMappings = true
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
	if !foundDynamicProjection || !foundRelayEffects || !foundPlanningMappings || !foundHolidayCalSeed || !foundHolidayDaysSeed {
		t.Fatalf("missing effects: dynamic projection=%t relay=%t planning mappings=%t holiday seed=(%t,%t)",
			foundDynamicProjection, foundRelayEffects, foundPlanningMappings, foundHolidayCalSeed, foundHolidayDaysSeed)
	}
}
