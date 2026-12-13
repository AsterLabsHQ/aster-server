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

// AddDatabaseObjects follows the same name-based calls as the SQL inventory.
// Group triggers by the function they execute to expose all its host tables.
func (c *ServiceCoupling) AddDatabaseObjects(inventory SQLInventory, owners map[string]string) {
	views := make(map[string][]string)
	functions := make(map[string][]SQLFunction)
	triggers := make(map[string][]string)
	for _, view := range inventory.Views {
		views[view.Name] = view.Reads
	}
	for _, fn := range inventory.Functions {
		functions[fn.Name] = append(functions[fn.Name], fn)
	}
	for _, trigger := range inventory.Triggers {
		triggers[trigger.Function] = append(triggers[trigger.Function], trigger.Table)
		triggers[trigger.Function] = append(triggers[trigger.Function], trigger.Writes...)
	}

	add := func(kind, name string, relations []string) {
		// Keep visited sets local to each root. Mutually recursive functions
		// must see the full closure regardless of traversal order.
		seen := make(map[string]bool)
		var tables, services []string
		var read func(string)
		read = func(relation string) {
			if seen[relation] {
				return
			}
			seen[relation] = true
			if owner := owners[relation]; owner != "" {
				tables = append(tables, relation)
				if owner != PerServiceInfra {
					services = append(services, owner)
				}
			}
			for _, source := range views[relation] {
				read(source)
			}
		}
		for _, relation := range relations {
			read(relation)
		}
		called := make(map[string]bool)
		var visit func(string)
		visit = func(fn string) {
			if called[fn] {
				return
			}
			called[fn] = true
			for _, body := range functions[fn] {
				for _, source := range body.Reads {
					read(source)
				}
				for _, write := range body.Writes {
					read(sqlBaseName(write.Table))
				}
				for _, callee := range body.Calls {
					visit(callee)
				}
			}
		}
		if kind != "view" {
			visit(name)
		}
		services = sortedUnique(services)
		if len(services) >= 2 {
			slices.Sort(tables)
			c.DatabaseObjects = append(c.DatabaseObjects, databaseObject{name, kind, services, tables})
		}
	}
	for _, name := range sortedSQLNames(views) {
		add("view", name, views[name])
	}
	for _, name := range sortedSQLNames(functions) {
		add("function", name, nil)
	}
	for _, name := range sortedSQLNames(triggers) {
		add("trigger", name, triggers[name])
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
