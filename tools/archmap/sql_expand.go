package archmap

import (
	"fmt"
	"slices"
	"strings"
)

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
			queue = append(queue, effects)
		}
		return nil
	}
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		for _, relation := range slices.Concat(item.Reads, item.InsertReads) {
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
				queue = append(queue, RuntimeSQL{Locks: view.Reads})
			} else {
				result.Locks = append(result.Locks, name)
			}
		}
		for _, name := range item.Routines {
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
