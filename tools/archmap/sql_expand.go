package archmap

import (
	"fmt"
	"slices"
	"strings"
)

// Keep explicit sequence calls until expansion so CLI-only jobs do not
// affect HTTP grants. An IDENTITY default has no explicit function call.
var sequenceFunctions = map[string]bool{"nextval": true, "setval": true, "currval": true, "lastval": true}

// ExpandRuntimeSQL follows the application objects invoked by a service.
// Use the live InspectServiceSQLInventory, which includes implicit DML calls.
// A row lock requires UPDATE privilege but does not run UPDATE triggers.
func ExpandRuntimeSQL(inventory SQLInventory, direct RuntimeSQL) (RuntimeSQL, error) {
	deps := indexSQLDependencies(inventory)
	seenReads := make(map[string]bool)
	seenLocks := make(map[string]bool)
	seenBodies := make(map[string]bool)
	execute := make(map[string]bool)
	seenWrites := make(map[[2]string]bool)
	var result RuntimeSQL
	result.sources = make(map[string][]string)
	for name, origins := range direct.sources {
		result.sources[name] = slices.Clone(origins)
	}
	queue := []RuntimeSQL{direct}

	// PostgreSQL checks trigger EXECUTE when the trigger is created. Its
	// body still runs as the invoking role, including calls to other routines.
	body := func(name string) error {
		if seenBodies[name] {
			return nil
		}
		seenBodies[name] = true
		if len(deps.functions[name]) == 0 {
			return fmt.Errorf("missing SQL function %q", name)
		}
		for _, fn := range deps.functions[name] {
			effects := fn.privileges
			effects.Reads, effects.Writes, effects.Routines = fn.Reads, fn.Writes, fn.Calls
			result.RecordSources(effects, "SQL "+fn.Name)
			queue = append(queue, effects)
		}
		return nil
	}
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		for _, relation := range slices.Concat(item.Reads, item.InsertReads) {
			// The automation time zone lookup uses the built-in catalog
			// view. Do not exempt application relations of the same name.
			if relation == "pg_catalog.pg_timezone_names" {
				continue
			}
			name := SQLReadName(relation)
			if seenReads[name] {
				continue
			}
			seenReads[name] = true
			if view, ok := deps.views[name]; ok {
				queue = append(queue, RuntimeSQL{Reads: view.Reads, Routines: view.Calls})
			}
		}
		for _, relation := range item.Locks {
			name := SQLReadName(relation)
			if seenLocks[name] {
				continue
			}
			seenLocks[name] = true
			if view, ok := deps.views[name]; ok {
				nested := RuntimeSQL{Locks: view.Reads}
				result.RecordSources(nested, "VIEW "+name)
				queue = append(queue, nested)
			} else {
				result.Locks = append(result.Locks, name)
			}
		}
		for _, name := range item.Routines {
			if sequenceFunctions[name] {
				return RuntimeSQL{}, fmt.Errorf("explicit %s requires manual registration of sequence privileges before service deployment", name)
			}
			execute[name] = true
			if err := body(name); err != nil {
				return RuntimeSQL{}, err
			}
		}
		for _, table := range item.Upserts {
			queue = append(queue, RuntimeSQL{Writes: []SQLWrite{{Operation: "update", Table: table}}})
		}
		for _, write := range item.Writes {
			write.Table = SQLReadName(write.Table)
			write.Operation = strings.ToLower(write.Operation)
			switch write.Operation {
			case "copy", "copyfrom":
				write.Operation = "insert"
			case "insert", "update", "delete", "lock":
			default:
				return RuntimeSQL{}, fmt.Errorf("unsupported runtime privilege for %s on %s", write.Operation, write.Table)
			}
			key := [2]string{write.Table, write.Operation}
			if seenWrites[key] {
				continue
			}
			seenWrites[key] = true
			result.Writes = append(result.Writes, write)
			if calls := inventory.writeCalls[write.Table]; len(calls) > 0 && (write.Operation == "insert" || write.Operation == "update") {
				queue = append(queue, RuntimeSQL{Routines: calls})
			}
			for _, trigger := range inventory.Triggers {
				if trigger.Table != write.Table || !slices.Contains(strings.Fields(trigger.Events), write.Operation) {
					continue
				}
				// Unlike the trigger function itself, calls in WHEN are evaluated
				// by the writer, including for DELETE triggers.
				if len(trigger.whenCalls) > 0 {
					queue = append(queue, RuntimeSQL{Routines: trigger.whenCalls})
				}
				if err := body(trigger.Function); err != nil {
					return RuntimeSQL{}, err
				}
			}
		}
	}
	result.Reads = sortedSQLNames(seenReads)
	result.Routines = sortedSQLNames(execute)
	slices.Sort(result.Locks)
	return result, nil
}
