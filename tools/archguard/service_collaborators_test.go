package archguard

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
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
	writePackageFixture(t, root, "internal/data/projectevents/data.go", `package projectevents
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
// Inter-service traversal ends at the planning constructor.
func newPlan() *plans.Service {
	notes.Writer()
	return nil
}
func usesPlan() *items.Service {
	_ = newPlan()
	return nil
}
// A closure's return type must not give the enclosing helper an owner.
func events() func() *notes.Service {
	return func() *notes.Service {
		auto.Writer()
		return &notes.Service{}
	}
}
func usesEvents() *items.Service {
	_ = events()
	return nil
}
func init() { auto.Writer(); plans.Writer() }
func init() { auto.Writer(); notes.Writer() }
`)
	writePackageFixture(t, root, "internal/data/data_test.go", `package data
import a "example.com/fixture/internal/data/notification"
func testOnly() *alias { a.Writer(); return nil }
`)
	b := serviceBoundaries{
		Services: map[string]serviceEntry{"workitem": {}, "planning": {}, "automation": {}, "asset": {}, "notification": {}},
		Domains:  map[string]string{"workitem": "workitem", "review": "workitem", "planning": "planning", "automation": "automation", "notification": "notification"},
		Tables:   map[string]string{"file_objects": "asset"},
	}
	got, err := fixtureCollaborators(t, root, b)
	if err != nil {
		t.Fatal(err)
	}
	want := archmap.TransactionCollaborators{
		Assemblies: []archmap.ServiceAssembly{
			{Function: "newPlan", Owner: "planning", Collaborators: []string{"notification"}},
			{Function: "abstract", Owner: "workitem", Collaborators: []string{"notification"}},
			{Function: "abstractPair", Owner: "workitem", Collaborators: []string{"automation", "planning"}},
			{Function: "compose", Owner: "workitem", Collaborators: []string{"automation", "planning"}},
			{Function: "helper", Owner: "workitem", Collaborators: []string{"automation"}},
			{Function: "usesEvents", Owner: "workitem", Collaborators: []string{"automation", "notification"}},
			{Function: "usesPlan", Owner: "workitem", Collaborators: []string{"planning"}},
		},
		Composition: []archmap.ServiceComposition{
			{Function: "events", Services: []string{"automation", "notification"}},
			{Function: "init", Services: []string{"automation", "notification"}},
			{Function: "init", Services: []string{"automation", "planning"}},
			{Function: "queues", Services: []string{"notification", "planning"}},
			{Package: "internal/data/projectevents", Services: []string{"automation", "workitem"}},
		},
		DirectImports: []archmap.ServiceImport{
			{FromPackage: "internal/data/workitem", FromService: "workitem", ToPackage: "internal/data/files", ToService: "asset"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestProjectEventWriterCollaborators(t *testing.T) {
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module example.com/fixture\n\ngo 1.26\n")
	writePackageFixture(t, root, "internal/data/data.go", `package data
import "example.com/fixture/internal/data/assembly/events"
func newProjectEvents() events.Writer { return events.NewWriter() }
`)
	writePackageFixture(t, root, "internal/data/automation/data.go", "package automation\ntype Service struct{}\n")
	for _, domain := range []string{"crossspace", "definition", "notification", "planning"} {
		writePackageFixture(t, root, "internal/data/tx/"+domain+"/data.go", "package "+domain+"\nfunc WriterFrom(ctx int) {}\n")
	}
	const assembly = "internal/data/assembly/project"
	writePackageFixture(t, root, assembly+"/automation.go", `package project
import (
	"example.com/fixture/internal/data/automation"
	"example.com/fixture/internal/data/assembly/events"
)
func NewAutomationRepo() *automation.Service {
	writer := events.NewWriter()
	writer.AppendProjectEvent(0)
	return nil
}
`)
	const writer = `package events
import (
	"example.com/fixture/internal/data/tx/crossspace"
	"example.com/fixture/internal/data/projectevents"
	"example.com/fixture/internal/data/tx/notification"
	planningtx "example.com/fixture/internal/data/tx/planning"
)
type Writer struct{ service projectevents.Service }
func NewWriter() Writer {
	notification.WriterFrom(0)
	crossspace.WriterFrom(0)
	return Writer{}
}
func (w Writer) AppendPlanningEvent(ctx int) { w.AppendProjectEvent(ctx) }
func (w Writer) AppendProjectEvent(ctx int) { w.AppendProjectEventWithChanges(ctx) }
func (w Writer) AppendProjectEventWithChanges(ctx int) { forward(w,ctx) }
func forward(w Writer,ctx int) {
	crossspace.WriterFrom(ctx)
	// extra call
	w.service.AppendProjectEventWithChanges(ctx)
}
func attribution(ctx int) { planningtx.WriterFrom(ctx) }
`
	writePackageFixture(t, root, "internal/data/projectevents/service.go", `package projectevents
import "example.com/fixture/internal/data/tx/definition"
type Service struct{}
func (Service) AppendProjectEventWithChanges(ctx int) { definition.WriterFrom(ctx) }
`)
	b := serviceBoundaries{
		SharedAssemblies: map[string][]string{"internal/data/assembly/events": {"identity", "project"}},
		Assemblies:       map[string]string{assembly: "project"},
		Services:         map[string]serviceEntry{"automation": {}, "notification": {}, "planning": {}, "project": {}, "workitem": {}},
		Domains:          map[string]string{"automation": "automation", "crossspace": "workitem", "definition": "project", "notification": "notification", "planning": "planning"},
	}
	// Attribution already imports planning. Only the wrapper call should add
	// automation -> planning, without expanding the same-named Service method.
	for _, extra := range []string{"", "planningtx.WriterFrom(ctx)"} {
		writePackageFixture(t, root, "internal/data/assembly/events/writer.go", strings.Replace(writer, "// extra call", extra, 1))
		got, err := fixtureCollaborators(t, root, b)
		if err != nil {
			t.Fatal(err)
		}
		want := archmap.TransactionCollaborators{
			Assemblies: []archmap.ServiceAssembly{
				{Function: "NewAutomationRepo", Owner: "automation", Collaborators: []string{"notification", "workitem"}},
			},
			Composition: []archmap.ServiceComposition{
				{Function: "NewWriter", Services: []string{"notification", "workitem"}},
				{Function: "newProjectEvents", Services: []string{"notification", "workitem"}},
			},
		}
		if extra != "" {
			want.Assemblies[0].Collaborators = []string{"notification", "planning", "workitem"}
			want.Composition = slices.Insert(want.Composition, 1,
				archmap.ServiceComposition{Function: "Writer.AppendPlanningEvent", Services: []string{"planning", "workitem"}},
				archmap.ServiceComposition{Function: "Writer.AppendProjectEvent", Services: []string{"planning", "workitem"}},
				archmap.ServiceComposition{Function: "Writer.AppendProjectEventWithChanges", Services: []string{"planning", "workitem"}},
				archmap.ServiceComposition{Function: "forward", Services: []string{"planning", "workitem"}},
			)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("extra call %q: got %+v, want %+v", extra, got, want)
		}
	}
}

func TestCompositionServiceOrder(t *testing.T) {
	first := archmap.ServiceComposition{Function: "init", Services: []string{"automation", "notification"}}
	second := archmap.ServiceComposition{Function: "init", Services: []string{"automation", "planning"}}
	got := []archmap.ServiceComposition{second, first}
	sortComposition(got)
	if !reflect.DeepEqual(got, []archmap.ServiceComposition{first, second}) {
		t.Fatalf("same-name assemblies out of service order: %+v", got)
	}
}

func wireFixture(t *testing.T) string {
	t.Helper()
	// Give the local stub Wire's import path so the fixture runs offline.
	const module = "github.com/google/wire"
	root := t.TempDir()
	writePackageFixture(t, root, "go.mod", "module "+module+"\n\ngo 1.26\n")
	writePackageFixture(t, root, "wire.go", `package wire
func NewSet(...any) any { return nil }
func Bind(any, any) any { return nil }
`)
	return root
}

func TestAssemblyFunctionNames(t *testing.T) {
	const project = "internal/data/assembly/project"
	const identity = "internal/data/assembly/identity"
	b := serviceBoundaries{Assemblies: map[string]string{project: "project", identity: "identity"}}
	root := wireFixture(t)
	writePackageFixture(t, root, "internal/data/data.go", "package data\nfunc init() {}\n")
	writePackageFixture(t, root, project+"/data.go", `package project
func init() {}
func build() {}
type Adapter struct{}
func (*Adapter) Bind() {}
`)
	for _, tc := range []struct{ decl, duplicate string }{
		{"func build() {}", "build"},
		{"type Adapter struct{}; func (Adapter) Bind() {}", "Adapter.Bind"},
		{"type Other struct{}; func (Other) Bind() {}", ""},
	} {
		writePackageFixture(t, root, identity+"/data.go", "package identity\n"+tc.decl+"\n")
		_, err := fixtureCollaborators(t, root, b)
		if tc.duplicate == "" {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.duplicate) || !strings.Contains(err.Error(), "rename") ||
			!strings.Contains(err.Error(), project) || !strings.Contains(err.Error(), identity) {
			t.Fatalf("expected rename guidance for duplicate %s across assemblies, got %v", tc.duplicate, err)
		}
	}
}

func TestImplementationWireCollaborators(t *testing.T) {
	root := wireFixture(t)
	writePackageFixture(t, root, "internal/biz/planning/ports.go", `package planning
type Repo interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/tx/notification/ports.go", `package notification
type Writer interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/nodecomplete/providers.go", `package nodecomplete
import (
	"github.com/google/wire"
	"github.com/google/wire/internal/biz/planning"
	"github.com/google/wire/internal/data/tx/notification"
)
type Service struct{}
func (*Service) Write() {}
func New(w notification.Writer) *Service { w.Write(); return nil }
var ProviderSet = wire.NewSet(New)
var RepoSet = wire.NewSet(ProviderSet, wire.Bind(new(planning.Repo), new(*Service)))
`)
	writePackageFixture(t, root, "internal/data/data.go", `package data
import (
	"github.com/google/wire"
	"github.com/google/wire/internal/biz/planning"
	"github.com/google/wire/internal/data/nodecomplete"
)
var ProviderSet = nodecomplete.RepoSet
// Repeating a binding in a separate set must not duplicate the inventory entry.
var OtherSet = wire.NewSet(wire.Bind(new(planning.Repo), new(*nodecomplete.Service)))
`)
	b := serviceBoundaries{
		Services: map[string]serviceEntry{"workitem": {}, "planning": {}, "notification": {}},
		Domains:  map[string]string{"workitem": "workitem", "planning": "planning", "notification": "notification"},
	}
	got, err := fixtureCollaborators(t, root, b)
	if err != nil {
		t.Fatal(err)
	}
	// Only the registered signature counts. Scanning New's body would also
	// report w.Write() under the unqualified function name.
	want := archmap.TransactionCollaborators{Assemblies: []archmap.ServiceAssembly{
		{Function: "wire.Bind(new(internal/biz/planning.Repo), new(*internal/data/nodecomplete.Service))", Owner: "planning", Collaborators: []string{"workitem"}},
		{Function: "internal/data/nodecomplete.New", Owner: "workitem", Collaborators: []string{"notification"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestInfraWireBindings(t *testing.T) {
	root := wireFixture(t)
	writePackageFixture(t, root, "internal/data/data.go", "package data\n")
	writePackageFixture(t, root, "internal/biz/planning/ports.go", `package planning
type Repo interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/workitem/data.go", `package workitem
type Service struct{}
func (*Service) Write() {}
`)
	const providers = `package kafkaevents
import (
	"github.com/google/wire"
	"github.com/google/wire/internal/biz/planning"
	"github.com/google/wire/internal/data/workitem"
)
type Broker struct{}
func (*Broker) Write() {}
var BrokerSet = wire.NewSet(wire.Bind(new(planning.Repo), new(*Broker)))
var ProviderSet = wire.NewSet(wire.Bind(new(planning.Repo), new(*workitem.Service)))
`
	writePackageFixture(t, root, "internal/data/kafkaevents/providers.go", providers)
	b := serviceBoundaries{
		Services: map[string]serviceEntry{"workitem": {}, "planning": {}},
		Domains:  map[string]string{"workitem": "workitem", "planning": "planning"},
	}
	got, err := fixtureCollaborators(t, root, b)
	if err != nil {
		t.Fatal(err)
	}
	// An infra package does not exempt bindings between two business services.
	want := []archmap.ServiceAssembly{
		{Function: "wire.Bind(new(internal/biz/planning.Repo), new(*internal/data/workitem.Service))", Owner: "planning", Collaborators: []string{"workitem"}},
	}
	if !reflect.DeepEqual(got.Assemblies, want) {
		t.Fatalf("got %+v, want %+v", got.Assemblies, want)
	}

	writePackageFixture(t, root, "internal/biz/unknown/ports.go", `package unknown
type Repo interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/kafkaevents/providers.go", strings.ReplaceAll(providers, "planning", "unknown"))
	if _, err := fixtureCollaborators(t, root, b); err == nil || !strings.Contains(err.Error(), "providers.go:9:") ||
		!strings.Contains(err.Error(), "unclassified business type internal/biz/unknown.Repo") {
		t.Fatalf("expected unclassified port in infra package, got %v", err)
	}
}

func TestWireBindingCollaborators(t *testing.T) {
	root := wireFixture(t)
	writePackageFixture(t, root, "internal/data/definition/data.go", `package definition
type Mutations interface { Write() }
type Local interface { Write() }
type Service struct{}
func (*Service) Write() {}
`)
	writePackageFixture(t, root, "internal/biz/definition/ports.go", `package definition
type Repo interface { Write() }
`)
	writePackageFixture(t, root, "internal/biz/workflow/ports.go", `package workflow
type Worker interface { Write() }
`)
	writePackageFixture(t, root, "internal/biz/query/metrics/ports.go", `package metrics
type Reader interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/db/data.go", `package db
type Shared interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/tx/notification/ports.go", `package notification
type Writer interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/notification/data.go", `package notification
type Service struct{}
func (*Service) Write() {}
`)
	writePackageFixture(t, root, "internal/data/openplatform/data.go", `package openplatform
import (
	"github.com/google/wire"
	tx "github.com/google/wire/internal/data/tx/notification"
)
type Service struct{}
func NewService(tx.Writer) *Service { return nil }
// Registering the same provider in the root or assembly must not count it twice.
var ProviderSet = wire.NewSet(NewService)
`)
	writePackageFixture(t, root, "internal/data/identity/data.go", `package identity
type Service struct{}
func (*Service) Write() {}
`)
	const providers = `package data
import (
	di "github.com/google/wire"
	biz "github.com/google/wire/internal/biz/definition"
	"github.com/google/wire/internal/biz/query/metrics"
	"github.com/google/wire/internal/biz/workflow"
	"github.com/google/wire/internal/data/db"
	"github.com/google/wire/internal/data/definition"
	"github.com/google/wire/internal/data/identity"
	"github.com/google/wire/internal/data/notification"
	"github.com/google/wire/internal/data/openplatform"
	notiftx "github.com/google/wire/internal/data/tx/notification"
)
var DeliverySet = di.NewSet(openplatform.NewService)
var ProviderSet = di.NewSet(
	openplatform.NewService,
	di.Bind(new(notiftx.Writer), new(*notification.Service)),
	di.Bind(new(db.Shared), new(*identity.Service)),
	di.Bind(new(metrics.Reader), new(*identity.Service)),
	di.Bind(new(definition.Mutations), new(*identity.Service)),
	di.Bind(new(biz.Repo), new(*identity.Service)),
	di.Bind(new(definition.Local), new(*definition.Service)),
	di.Bind(new(workflow.Worker), new(*identity.Service)),
)
`
	writePackageFixture(t, root, "internal/data/data.go", providers)
	b := serviceBoundaries{
		Services: map[string]serviceEntry{"project": {}, "identity": {}, "insights": {}, "notification": {}, "openplatform": {}},
		Domains:  map[string]string{"definition": "project", "identity": "identity", "views": "insights", "notification": "notification", "openplatform": "openplatform"},
	}
	got, err := fixtureCollaborators(t, root, b)
	if err != nil {
		t.Fatal(err)
	}
	want := []archmap.ServiceAssembly{
		{Function: "wire.Bind(new(internal/biz/query/metrics.Reader), new(*internal/data/identity.Service))", Owner: "insights", Collaborators: []string{"identity"}},
		{Function: "internal/data/openplatform.NewService", Owner: "openplatform", Collaborators: []string{"notification"}},
		{Function: "wire.Bind(new(internal/biz/definition.Repo), new(*internal/data/identity.Service))", Owner: "project", Collaborators: []string{"identity"}},
		{Function: "wire.Bind(new(internal/data/definition.Mutations), new(*internal/data/identity.Service))", Owner: "project", Collaborators: []string{"identity"}},
	}
	if !reflect.DeepEqual(got.Assemblies, want) {
		t.Fatalf("got %+v, want %+v", got.Assemblies, want)
	}
	encode := func(bindings []archmap.ServiceAssembly) []byte {
		t.Helper()
		report := archmap.ServiceCoupling{Version: 1}
		report.TransactionCollaborators.Assemblies = bindings
		var buf bytes.Buffer
		if err := report.Write(&buf); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	last := len(want) - 1
	err = archmap.CheckServiceCoupling(encode(want[:last]), encode(got.Assemblies))
	if err == nil || !strings.Contains(err.Error(), "transaction collaborator project -> identity ("+want[last].Function+")") {
		t.Fatalf("expected only the new binding for the existing service pair, got %v", err)
	}

	wrapped := strings.Replace(providers, "new(definition.Mutations), new(*identity.Service)", "new(definition.Mutations), new(*localIdentityAdapter)", 1)
	writePackageFixture(t, root, "internal/data/data.go", wrapped+`type localIdentityAdapter struct{ *identity.Service }
func newLocalIdentityAdapter(s *identity.Service) *localIdentityAdapter { return &localIdentityAdapter{s} }
`)
	if _, err := fixtureCollaborators(t, root, b); err == nil || !strings.Contains(err.Error(), "data.go:20:") ||
		!strings.Contains(err.Error(), "internal/data.localIdentityAdapter") {
		t.Fatalf("expected unclassified root adapter, got %v", err)
	}

	writePackageFixture(t, root, "internal/biz/unknown/ports.go", `package unknown
type Worker interface { Write() }
`)
	writePackageFixture(t, root, "internal/data/data.go", strings.ReplaceAll(providers, "workflow", "unknown"))
	if _, err := fixtureCollaborators(t, root, b); err == nil || !strings.Contains(err.Error(), "data.go:23:") ||
		!strings.Contains(err.Error(), "internal/biz/unknown.Worker") {
		t.Fatalf("expected unclassified business port, got %v", err)
	}

	// Moving bindings to a service assembly retains their owners. Calls into
	// the root must still expand shared helpers and stop at foreign services.
	writePackageFixture(t, root, "internal/data/data.go", `package data
import (
	"github.com/google/wire/internal/data/identity"
	"github.com/google/wire/internal/data/notification"
)
func Shared() { _ = notification.Service{} }
func Identity() *identity.Service { Shared(); return nil }
`)
	const assembly = "internal/data/assembly/project"
	b.Assemblies = map[string]string{assembly: "project"}
	writePackageFixture(t, root, assembly+"/providers.go", providers)
	writePackageFixture(t, root, assembly+"/repos.go", `package data
import (
	"github.com/google/wire/internal/data"
	"github.com/google/wire/internal/data/openplatform"
)
func Platform() *openplatform.Service { data.Shared(); return nil }
func Other() *openplatform.Service { _ = data.Identity(); return nil }
`)
	got, err = fixtureCollaborators(t, root, b)
	if err != nil {
		t.Fatal(err)
	}
	want = slices.Insert(want, 0, archmap.ServiceAssembly{Function: "Identity", Owner: "identity", Collaborators: []string{"notification"}})
	want = slices.Insert(want, 2,
		archmap.ServiceAssembly{Function: "Other", Owner: "openplatform", Collaborators: []string{"identity"}},
		archmap.ServiceAssembly{Function: "Platform", Owner: "openplatform", Collaborators: []string{"notification"}},
	)
	if !reflect.DeepEqual(got, archmap.TransactionCollaborators{Assemblies: want}) {
		t.Fatalf("got %+v, want assemblies %+v", got, want)
	}
	// The project assembly must not claim a local adapter for an insights port.
	wrapped = strings.Replace(providers, "new(metrics.Reader), new(*identity.Service)", "new(metrics.Reader), new(*localIdentityAdapter)", 1)
	writePackageFixture(t, root, assembly+"/providers.go", wrapped+`type localIdentityAdapter struct{ *identity.Service }
`)
	if _, err := fixtureCollaborators(t, root, b); err == nil || !strings.Contains(err.Error(), "unclassified type *"+assembly+".localIdentityAdapter") {
		t.Fatalf("expected unclassified assembly adapter, got %v", err)
	}
}

func fixtureCollaborators(t *testing.T, root string, b serviceBoundaries) (archmap.TransactionCollaborators, error) {
	t.Helper()
	module, listed, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := loadProduction(t.Context(), root, listed)
	if err != nil {
		t.Fatal(err)
	}
	return b.transactionCollaborators(module, listed, loaded)
}
