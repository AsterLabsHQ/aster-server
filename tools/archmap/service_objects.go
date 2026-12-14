package archmap

import (
	"fmt"
	"slices"
	"strings"
)

type databaseObject struct {
	Name     string   `yaml:"name"`
	Type     string   `yaml:"type"`
	Services []string `yaml:"services,flow"`
	Tables   []string `yaml:"tables,flow"`
}

type sqlDependencies struct {
	views     map[string]SQLView
	functions map[string][]SQLFunction
}

func indexSQLDependencies(inventory SQLInventory) sqlDependencies {
	d := sqlDependencies{views: make(map[string]SQLView), functions: make(map[string][]SQLFunction)}
	for _, view := range inventory.Views {
		d.views[view.Name] = view
	}
	for _, fn := range inventory.Functions {
		d.functions[fn.Name] = append(d.functions[fn.Name], fn)
	}
	return d
}

// Keep visited sets local to the root and separate by namespace. A function
// and a relation can have the same name, and either can refer to the other.
func (d sqlDependencies) tables(relations, calls []string) []string {
	seenRelations := make(map[string]bool)
	seenFunctions := make(map[string]bool)
	var tables []string
	var visit func([]string, []string)
	visit = func(reads, calls []string) {
		for _, name := range reads {
			if seenRelations[name] {
				continue
			}
			seenRelations[name] = true
			if view, ok := d.views[name]; ok {
				visit(view.Reads, view.Calls)
			} else {
				tables = append(tables, name)
			}
		}
		for _, name := range calls {
			if seenFunctions[name] {
				continue
			}
			seenFunctions[name] = true
			for _, fn := range d.functions[name] {
				visit(fn.Reads, fn.Calls)
				for _, write := range fn.Writes {
					visit([]string{sqlBaseName(write.Table)}, nil)
				}
			}
		}
	}
	visit(relations, calls)
	slices.Sort(tables)
	return tables
}

// ViewTables includes single-service views for runtime SQL attribution.
func ViewTables(inventory SQLInventory) map[string][]string {
	d := indexSQLDependencies(inventory)
	result := make(map[string][]string, len(d.views))
	for name := range d.views {
		result[name] = d.tables([]string{name}, nil)
	}
	return result
}

// AddDatabaseObjects groups triggers by function to expose all its host tables.
func (c *ServiceCoupling) AddDatabaseObjects(inventory SQLInventory, owners map[string]string) {
	d := indexSQLDependencies(inventory)
	triggers := make(map[string][]string)
	for _, trigger := range inventory.Triggers {
		triggers[trigger.Function] = append(triggers[trigger.Function], trigger.Table)
		triggers[trigger.Function] = append(triggers[trigger.Function], trigger.Writes...)
	}

	add := func(kind, name string, tables []string) {
		var services []string
		for _, table := range tables {
			if owner := owners[table]; owner != "" && owner != PerServiceInfra {
				services = append(services, owner)
			}
		}
		services = sortedUnique(services)
		if len(services) >= 2 {
			c.DatabaseObjects = append(c.DatabaseObjects, databaseObject{name, kind, services, tables})
		}
	}
	for _, name := range sortedSQLNames(d.views) {
		add("view", name, d.tables([]string{name}, nil))
	}
	for _, name := range sortedSQLNames(d.functions) {
		add("function", name, d.tables(nil, []string{name}))
	}
	for _, name := range sortedSQLNames(triggers) {
		add("trigger", name, d.tables(triggers[name], []string{name}))
	}
}

// Report an added or widened object once. Dropping a service or a table
// from an existing object only requires regeneration.
func (c ServiceCoupling) newDatabaseObjects(old ServiceCoupling) []string {
	previous := make(map[string]databaseObject)
	for _, obj := range old.DatabaseObjects {
		previous[obj.Type+" "+obj.Name] = obj
	}
	var added []string
	for _, obj := range c.DatabaseObjects {
		key := obj.Type + " " + obj.Name
		before := previous[key]
		if slices.ContainsFunc(obj.Services, func(s string) bool { return !slices.Contains(before.Services, s) }) ||
			slices.ContainsFunc(obj.Tables, func(t string) bool { return !slices.Contains(before.Tables, t) }) {
			added = append(added, fmt.Sprintf("database %s (%s) -> %s", key, strings.Join(obj.Services, ", "), strings.Join(obj.Tables, ", ")))
		}
	}
	return added
}
