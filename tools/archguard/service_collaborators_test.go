package archguard

import (
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func TestTransactionCollaborators(t *testing.T) {
	const module = "example.com/fixture"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/workitem/data.go", `package workitem
import (
	_ "example.com/fixture/internal/data/files"
	_ "example.com/fixture/internal/data/review"
	_ "example.com/fixture/internal/data/tx/automation"
)
type Service struct{}
`)
	for _, path := range []string{"files", "review", "tx/automation", "planning", "notification"} {
		writePackageFixture(t, root, "internal/data/"+path+"/data.go", `package adapter
type Service struct{}
func (*Service) Write() {}
func Writer() {}
`)
	}
	writePackageFixture(t, root, "internal/data/events/data.go", `package events
import (
	_ "example.com/fixture/internal/data/review"
	_ "example.com/fixture/internal/data/tx/automation"
)
`)
	writePackageFixture(t, root, "internal/data/data.go", `package data
import (
	auto "example.com/fixture/internal/data/tx/automation"
	notes "example.com/fixture/internal/data/notification"
	plans "example.com/fixture/internal/data/planning"
	items "example.com/fixture/internal/data/workitem"
)
type alias = items.Service
func helper() *alias {
	auto.Writer()
	return &alias{}
}
func compose(p *plans.Service) (*items.Service, error) {
	f := func() { p.Write(); p.Write() }
	f()
	return helper(), nil
}
func abstract() any {
	notes.Writer()
	return &items.Service{}
}
func abstractPair() (any, error) {
	return compose(nil)
}
func queues(p *plans.Service, n *notes.Service) []func() {
	return []func(){p.Write, n.Write}
}
`)
	writePackageFixture(t, root, "internal/data/data_test.go", `package data
import a "example.com/fixture/internal/data/notification"
func testOnly() *alias { a.Writer(); return nil }
`)
	_, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	b := serviceBoundaries{
		Services: map[string]serviceEntry{"workitem": {}, "planning": {}, "automation": {}, "asset": {}, "notification": {}},
		Domains:  map[string]string{"workitem": "workitem", "review": "workitem", "planning": "planning", "automation": "automation", "notification": "notification"},
		Tables:   map[string]string{"file_objects": "asset"},
	}
	got, err := b.transactionCollaborators(t.Context(), root, module, listed)
	if err != nil {
		t.Fatal(err)
	}
	want := archmap.TransactionCollaborators{
		Assemblies: []archmap.ServiceAssembly{
			{Function: "abstract", Owner: "workitem", Collaborators: []string{"notification"}},
			{Function: "abstractPair", Owner: "workitem", Collaborators: []string{"automation", "planning"}},
			{Function: "compose", Owner: "workitem", Collaborators: []string{"automation", "planning"}},
			{Function: "helper", Owner: "workitem", Collaborators: []string{"automation"}},
		},
		Composition: []archmap.ServiceComposition{
			{Function: "queues", Services: []string{"notification", "planning"}},
			{Package: "internal/data/events", Services: []string{"automation", "workitem"}},
		},
		DirectImports: []archmap.ServiceImport{
			{FromPackage: "internal/data/workitem", FromService: "workitem", ToPackage: "internal/data/files", ToService: "asset"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
