package archguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// SQLMode governs executed SQL. Building a predicate fragment does not execute it.
type SQLMode uint8

const (
	SQLForbidden SQLMode = iota
	SQLReadOnly
	SQLOwned
	SQLAuthorizationSnapshot
	SQLUnmanaged
)

// ManagedPackage identifies the production package and its SQL policy.
type ManagedPackage struct {
	ImportPath string
	SQLMode    SQLMode
	Owner      string
}

type listedPackage struct {
	Name         string
	Dir          string
	ImportPath   string
	EmbedFiles   []string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Module       *struct {
		Path string
		Main bool
	}
}

type packagePolicy struct {
	layer string
	sql   SQLMode
	owner string
}

const (
	retiredStorePath   = "internal/store"
	testSupportPath    = "test/testworld"
	sampleEntry        = "cmd/sample"
	sampleFixture      = "test/svctemplate"
	sampleLayer        = "sample_test"
	productionImport   = "imports"
	internalTestImport = "internal test imports"
	externalTestImport = "external test imports"
)

type importEdge struct{ target, kind string }

// A context must opt in to using a peer. Keys and values are paths relative
// to the corresponding layer. SQL permissions are checked separately.
var bizPeers = map[string][]string{
	"internal/biz":            {"planning", "review", "workflow", "workitem"},
	"agent":                   {"authz", "errs", "validate"},
	"automation":              {"automation/model"},
	"automation/model":        {"authz", "errs", "event", "notification/model", "validate"},
	"crossspace":              {"crossspace/model"},
	"crossspace/model":        {"authz", "errs", "event", "id", "validate"},
	"definition":              {"definition/configmodel", "definition/model", "errs", "identity/model", "query/definition", "validate"},
	"definition/configengine": {"automation/model", "crossspace/model", "definition/configmodel", "definition/model", "errs", "formula", "notification/model", "planning/model", "validate", "views/model", "workitem/model"},
	"definition/configmodel":  {"authz", "automation/model", "crossspace/model", "errs", "identity/model", "notification/model", "planning/model", "validate", "views/model"},
	"definition/model":        {"errs", "id", "validate"},
	"event":                   {"errs", "id", "validate"},
	"eventbus":                {"validate"},
	"files":                   {"filestore"},
	"formula":                 {"definition/configmodel", "errs", "validate", "views/model"},
	"identity":                {"authz", "identity/model"},
	"identity/model":          {"errs", "validate"},
	"importexport":            {"filestore", "id", "importexport/model", "query/workitem"},
	"importexport/model":      {"authz"},
	"notification":            {"authz", "id", "notification/model"},
	"notification/model":      {"errs", "validate"},
	"openplatform":            {"authz", "event"},
	"planning":                {"authz", "crossspace/model", "definition/configmodel", "errs", "planning/model", "validate", "workitem/model"},
	"planning/model":          {"authz", "errs", "id", "validate"},
	"projectevents":           {"agent", "authz", "event", "workitem/model"},
	"query/definition":        {"definition/configmodel", "definition/model", "errs", "validate"},
	"query/metrics":           {"authz", "errs", "id", "notification/model", "query/panorama", "query/views", "views/model"},
	"query/panorama":          {"authz", "views/model"},
	"query/schedule":          {"errs", "query/views", "validate"},
	"query/search":            {"authz"},
	"query/views":             {"authz", "views/model"},
	"query/workitem":          {"agent", "authz", "query/views", "validate", "workitem/model"},
	"review":                  {"review/model"},
	"review/model":            {"authz", "notification/model"},
	"search":                  {"authz", "errs", "id", "validate"},
	"validate":                {"errs"},
	"views":                   {"views/model"},
	"views/model":             {"authz", "id", "notification/model"},
	"workitem":                {"files", "filestore", "validate", "workitem/model"},
	"workitem/model":          {"authz", "crossspace/model", "definition/configmodel", "definition/model", "errs", "event", "id", "validate", "views/model"},
}

var dataPeers = map[string][]string{
	"internal/data": {"authzread", "db", "filestore", "outbox", "schema"},
	"assembly/events": {
		"crossspace", "crossspace/snapshot", "db", "definition", "projectevents", "review", "tx/crossspace",
		"tx/workitem", "workitem",
	},
	"assembly/identity":        {"assembly/identity/agents", "assembly/identity/membership", "db", "identity", "openplatform", "webhook"},
	"assembly/identity/agents": {"agent", "db", "notification", "tx/agent"},
	"assembly/identity/membership": {
		"db", "definition", "identity", "notification", "planning", "projectevents", "tx/notification", "workitem",
	},
	"assembly/insights": {
		"db", "definition", "identity", "planning", "projectevents",
		"query/metrics", "query/panorama", "query/schedule", "query/search", "query/views", "search",
		"tx/views", "views", "workitem",
	},
	"assembly/planning": {"db", "identity", "planning"},
	"assembly/planning/scheduling": {
		"assembly/events", "assembly/workitem/pipeline", "automation", "db", "notification", "planning",
		"projectevents", "tx/crossspace", "tx/planning", "workitem",
	},
	"assembly/project": {
		"assembly/events", "automation", "db", "definition", "identity", "notification", "planning", "projectevents",
		"query/metrics", "query/workitem", "review", "search", "tx/automation", "tx/crossspace", "tx/definition",
		"tx/planning", "tx/review", "tx/search", "tx/workitem", "views", "workitem",
	},
	"assembly/workitem": {
		"assembly/events", "db", "filestore", "importexport", "importsession", "notification", "planning", "projectevents",
		"query/workitem", "review", "tx/crossspace", "tx/importexport", "workitem",
	},
	"assembly/workitem/pipeline": {
		"assembly/events", "automation", "crossspace", "crossspace/snapshot", "db", "definition", "filestore",
		"notification", "planning", "projectevents", "query/views", "review", "search", "tx/agent", "tx/crossspace",
		"tx/definition", "tx/notification", "tx/planning", "tx/review", "tx/search", "tx/workitem", "workitem",
	},

	"agent":          {"authzread", "authzsql", "db", "jobs", "tx/agent", "tx/notification"},
	"authzread":      {"authzsql", "db"},
	"automation":     {"authzread", "authzsql", "db", "jobs", "outbox", "tx/automation", "tx/notification"},
	"crossspace":     {"authzsql", "db", "jobs", "tx/automation", "tx/crossspace"},
	"definition":     {"authzread", "authzsql", "db", "jobs", "outbox", "query/definition", "tx/configmodel", "tx/crossspace", "tx/definition", "tx/notification", "tx/planning", "tx/search", "tx/views"},
	"files":          {"filestore", "jobs"},
	"identity":       {"db"},
	"importexport":   {"db", "jobs", "tx/importexport", "tx/notification"},
	"importsession":  {"db", "importexport", "planning", "tx/importexport", "tx/notification", "tx/workitem", "workitem"},
	"media":          {"files", "jobs"},
	"nodecomplete":   {"db", "jobs", "workitem"},
	"notification":   {"authzsql", "db", "jobs", "tx/notification", "webhook"},
	"openplatform":   {"authzread", "db", "jobs", "outbox", "webhook"},
	"outbox":         {"db", "eventbus"},
	"planning":       {"authzread", "authzsql", "db", "jobs", "statussql", "tx/automation", "tx/importexport", "tx/planning", "tx/workitem"},
	"projectevents":  {"agent", "importexport", "outbox", "tx/automation", "tx/crossspace", "tx/definition", "tx/notification", "tx/planning", "tx/workitem", "workitem"},
	"query/metrics":  {"query/panorama", "query/views", "tx/notification", "tx/views"},
	"query/panorama": {"planning", "statussql", "tx/views"},
	"query/schedule": {"planning", "query/views"},
	"query/views":    {"statussql"},
	"query/workitem": {"query/views", "statussql", "tx/workitem"},
	"review":         {"authzsql", "db", "tx/review"},
	"search":         {"authzsql", "db", "searchtext", "tx/search"},
	"tx/automation":  {"outbox", "tx/notification"},
	"tx/views":       {"tx/definition"},
	"views":          {"authzread", "authzsql", "db", "jobs", "tx/views"},
	"workitem":       {"authzread", "authzsql", "db", "files", "filestore", "filtersql", "jobs", "media", "statussql", "tx/agent", "tx/automation", "tx/configmodel", "tx/crossspace", "tx/definition", "tx/importexport", "tx/notification", "tx/planning", "tx/review", "tx/search", "tx/views", "tx/workitem"},
	"query/backlog":  {"automation", "query/backlog/queues"},
}

// Only these test packages need collaborators beyond the production graph.
// They cannot make an implementation import legal in production.
var internalTestPeers = map[string][]string{
	"cmd/project":                  {"pkg/jobrunner", "pkg/telemetry"},
	"internal/data/query/schedule": {"internal/service/httperr"},
	"internal/data/query/search":   {"internal/service/httperr"},
	"internal/data/query/views":    {"internal/service/httperr"},
	"internal/data/query/workitem": {"internal/service/httperr"},
	"internal/data/schema":         {"internal/data/db", "internal/data/jobs", "internal/data/outbox"},
	"internal/data/workitem":       {"internal/service/httperr"},
	"internal/service/definition":  {"internal/service/httperr"},
	"internal/service/workitem":    {"internal/data/workitem"},
}

var externalTestPeers = map[string][]string{
	"internal/data/automation":     {"internal/data/tx/workitem"},
	"internal/data/crossspace":     {"internal/data/definition", "internal/data/openplatform", "internal/data/tx/workitem"},
	"internal/data/definition":     {"internal/data/tx/workitem"},
	"internal/data/importexport":   {"internal/data/tx/workitem"},
	"internal/data/query/panorama": {"internal/service/httperr"},
	"internal/data/query/schedule": {"internal/service/httperr"},
	"internal/data/query/search":   {"internal/service/httperr"},
	"internal/data/query/views":    {"internal/service/httperr"},
	"internal/data/query/workitem": {"internal/service/httperr"},
	"internal/data/search":         {"internal/service/httperr"},
	"internal/service/search":      {"internal/data/query/search"},
}

// CheckArchitecture checks the module's package boundaries before analyzing SQL.
func CheckArchitecture(ctx context.Context, root string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	module, packages, err := listPackages(ctx, root)
	if err != nil {
		return err
	}
	managed, err := checkPackageDependencies(module, packages)
	if err != nil {
		return err
	}
	b, err := readServiceBoundaries(root)
	if err != nil {
		return err
	}
	if err := b.checkSchemaDirectories(root, module, packages); err != nil {
		return err
	}
	return CheckWrites(ctx, root, managed)
}

func listPackages(ctx context.Context, root string) (string, []listedPackage, error) {
	return listPackagesFor(ctx, root, nil)
}

// With explicit entries, limit the inventory to their production dependency
// union in the main module. The architecture checks still scan the full tree.
func listPackagesFor(ctx context.Context, root string, target []string, entries ...string) (string, []listedPackage, error) {
	if err := rejectNestedGoModules(root); err != nil {
		return "", nil, err
	}
	fields := "Name,Dir,ImportPath,EmbedFiles,Imports,TestImports,XTestImports,Module"
	args := []string{"list", "-mod=readonly", "-json=" + fields}
	if len(entries) == 0 {
		args = append(args, "./...")
	} else {
		args = append(args, "-deps")
		args = append(args, entries...)
	}
	command := exec.CommandContext(ctx, "go", args...)
	command.Dir = root
	command.Env = append(append(os.Environ(), "GOWORK=off", "GOFLAGS="), target...)
	output, err := command.Output()
	if err != nil {
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return "", nil, fmt.Errorf("go list: %w: %s", err, strings.TrimSpace(string(failed.Stderr)))
		}
		return "", nil, fmt.Errorf("go list: %w", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(output))
	var module string
	var packages []listedPackage
	for {
		var pkg listedPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, fmt.Errorf("decode go list output: %w", err)
		}
		if len(entries) > 0 && (pkg.Module == nil || !pkg.Module.Main) {
			continue // -deps also lists the standard library and downloaded modules.
		}
		if pkg.Module == nil || !pkg.Module.Main || pkg.Module.Path == "" {
			return "", nil, fmt.Errorf("go list returned package outside the main module: %s", pkg.ImportPath)
		}
		if module == "" {
			module = pkg.Module.Path
		} else if module != pkg.Module.Path {
			return "", nil, fmt.Errorf("go list returned multiple main modules: %s and %s", module, pkg.Module.Path)
		}
		packages = append(packages, pkg)
	}
	if len(packages) == 0 {
		return "", nil, errors.New("go list found no packages in the backend module")
	}
	return module, packages, nil
}

func rejectNestedGoModules(root string) error {
	// go list ./... omits nested modules. Walk only the managed source trees.
	for _, source := range []string{"internal", "cmd", "api", "pkg", "test", "tools"} {
		directory := filepath.Join(root, source)
		if _, err := os.Stat(directory); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || entry.Name() != "go.mod" {
				return err
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			return fmt.Errorf("%s: nested Go modules are forbidden inside managed source trees", filepath.ToSlash(relative))
		}); err != nil {
			return err
		}
	}
	return nil
}

func classifyPackage(path string) (packagePolicy, bool) {
	switch path {
	case sampleEntry:
		return packagePolicy{layer: sampleLayer}, true
	case "internal/data/schema/sample":
		return packagePolicy{layer: sampleLayer, sql: SQLForbidden}, true
	case "cmd/business-gateway", "cmd/openapi-gateway":
		return packagePolicy{layer: "gateway"}, true
	case "internal/infra/discovery":
		return packagePolicy{layer: "discovery"}, true
	case "cmd/internal/process":
		return packagePolicy{layer: "process"}, true
	case "cmd/identity", "cmd/project", "cmd/workitem", "cmd/planning", "cmd/insights":
		return packagePolicy{layer: "backend"}, true
	case "cmd/server":
		return packagePolicy{layer: "main"}, true
	case "cmd/internal/cli":
		return packagePolicy{layer: "cli"}, true
	case "cmd/archmap", "cmd/openapi", "cmd/contractpack", "cmd/permission-docs", "tools/archmap", "tools/archguard", "tools/contractpack":
		return packagePolicy{layer: "tool", sql: SQLUnmanaged}, true
	case "tools/bench":
		return packagePolicy{layer: "bench", sql: SQLUnmanaged}, true
	case "internal/data/crossspace/snapshot":
		return packagePolicy{layer: "data", sql: SQLAuthorizationSnapshot}, true
	case "internal/data":
		return packagePolicy{layer: "data"}, true
	}
	if packageBelow(path, testSupportPath) {
		return packagePolicy{layer: "test", sql: SQLUnmanaged}, true
	}
	if packageBelow(path, sampleFixture) {
		return packagePolicy{layer: sampleLayer, sql: SQLUnmanaged}, true
	}
	for _, name := range []string{"api", "pkg", "internal/biz", "internal/service", "internal/server", "internal/conf"} {
		if packageBelow(path, name) {
			return packagePolicy{layer: strings.TrimPrefix(name, "internal/")}, true
		}
	}
	if sub, ok := strings.CutPrefix(path, "internal/data/"); ok {
		// Classify the first path component so a new subpackage cannot change owners.
		name, _, _ := strings.Cut(sub, "/")
		policy := packagePolicy{layer: "data"}
		switch name {
		case "schema":
			// Service packages only embed assets. The shared schema and
			// executor are the only schema packages allowed to execute SQL.
			if strings.Count(sub, "/") > 1 {
				return packagePolicy{}, false
			}
			if sub == "schema" || sub == "schema/migrate" {
				policy.sql, policy.owner = SQLOwned, "platform"
			} else {
				policy.sql = SQLForbidden
			}
		case "db", "files", "filestore", "jobs", "media":
			policy.sql, policy.owner = SQLOwned, "platform"
		case "query", "authzread":
			policy.sql = SQLReadOnly
		case "outbox":
			policy.sql, policy.owner = SQLOwned, "eventkit"
		case "assembly", "tx", "authzsql", "eventbus", "filtersql", "searchtext", "statussql", "kafkaevents", "webhook", "importsession", "nodecomplete", "projectevents":
			policy.sql = SQLForbidden
		case "agent", "automation", "crossspace", "definition", "identity", "importexport", "notification", "openplatform", "planning", "review", "search", "views", "workitem":
			policy.sql, policy.owner = SQLOwned, name
		default:
			return packagePolicy{}, false
		}
		return policy, true
	}
	return packagePolicy{}, false
}

func packageBelow(path, directory string) bool {
	return path == directory || strings.HasPrefix(path, directory+"/")
}

func (pkg listedPackage) edges() []importEdge {
	var edges []importEdge
	for _, target := range pkg.Imports {
		edges = append(edges, importEdge{target, productionImport})
	}
	for _, target := range pkg.TestImports {
		edges = append(edges, importEdge{target, internalTestImport})
	}
	for _, target := range pkg.XTestImports {
		edges = append(edges, importEdge{target, externalTestImport})
	}
	return edges
}

func checkPackageDependencies(module string, packages []listedPackage) ([]ManagedPackage, error) {
	modulePrefix := module + "/"
	byPath := make(map[string]listedPackage, len(packages))
	policyByPath := make(map[string]packagePolicy, len(packages))
	var managed []ManagedPackage
	var violations []string
	for _, pkg := range packages {
		path := strings.TrimPrefix(pkg.ImportPath, modulePrefix)
		byPath[path] = pkg
		if packageBelow(path, retiredStorePath) {
			violations = append(violations, fmt.Sprintf("%s: retired Store package must remain absent", path))
			continue
		}
		policy, ok := classifyPackage(path)
		if !ok {
			violations = append(violations, fmt.Sprintf("%s: unclassified local package", path))
			continue
		}
		policyByPath[path] = policy
		managed = append(managed, ManagedPackage{ImportPath: pkg.ImportPath, SQLMode: policy.sql, Owner: policy.owner})
	}

	for source, policy := range policyByPath {
		pkg := byPath[source]
		for _, edge := range pkg.edges() {
			target, local := strings.CutPrefix(edge.target, modulePrefix)
			if !local {
				if edge.kind == productionImport && forbiddenExternal(policy.layer, edge.target) {
					violations = append(violations, fmt.Sprintf("%s (%s) -> %s: external dependency is forbidden in %s", source, edge.kind, edge.target, policy.layer))
				}
				continue
			}
			destination, classified := policyByPath[target]
			reason := "dependency has no architecture classification"
			if packageBelow(target, retiredStorePath) {
				reason = "direct legacy Store import is forbidden"
			} else if classified {
				reason = dependencyViolation(source, target, edge.kind, policy, destination)
			}
			if reason != "" {
				violations = append(violations, fmt.Sprintf("%s (%s) -> %s: %s", source, edge.kind, target, reason))
			}
		}
		if path := dependencyPathFrom(source, modulePrefix, byPath, func(target string) bool {
			return packageBelow(target, retiredStorePath)
		}); len(path) > 2 {
			violations = append(violations, "transitive legacy Store dependency: "+strings.Join(path, " -> "))
		}
		if owner, scoped := migrationConsumer(source, policy); scoped {
			if path := dependencyPathFrom(source, modulePrefix, byPath, func(target string) bool {
				service, asset := migrationAsset(target)
				return asset && service != owner
			}); len(path) > 2 {
				violations = append(violations, "transitive cross-service migration dependency: "+strings.Join(path, " -> "))
			}
		}
	}

	if len(violations) > 0 {
		slices.Sort(violations)
		return nil, fmt.Errorf("Go package architecture violations:\n- %s", strings.Join(slices.Compact(violations), "\n- "))
	}
	slices.SortFunc(managed, func(left, right ManagedPackage) int {
		return strings.Compare(left.ImportPath, right.ImportPath)
	})
	return managed, nil
}

// Domain code owns the contracts. Database drivers and transport frameworks
// are implementation details of the corresponding adapters.
func forbiddenExternal(layer, target string) bool {
	if layer == "process" && packageBelow(target, "github.com/jackc/pgx") {
		return true
	}
	if packageBelow(target, "github.com/AsterLabsHQ/aster-proto") {
		return layer != "service" && layer != "server" || strings.HasPrefix(target, "github.com/AsterLabsHQ/aster-proto/api-")
	}
	if packageBelow(target, "k8s.io") || packageBelow(target, "github.com/nacos-group") || packageBelow(target, "github.com/go-kratos/kratos/contrib/registry/nacos") {
		return layer != "discovery"
	}
	if layer != "biz" && layer != "service" && layer != "server" {
		return false
	}
	for _, path := range []string{"database/sql", "github.com/jackc/pgx", "github.com/lib/pq", "github.com/aws/aws-sdk-go-v2", "github.com/twmb/franz-go", "gorm.io"} {
		if packageBelow(target, path) {
			return true
		}
	}
	return layer == "biz" && (packageBelow(target, "net/http") || packageBelow(target, "github.com/go-kratos/kratos") || packageBelow(target, "google.golang.org/grpc"))
}

func migrationAsset(path string) (string, bool) {
	name, ok := strings.CutPrefix(path, archmap.ActiveSchemaPath+"/")
	return name, ok && name != "migrate"
}

func migrationConsumer(path string, policy packagePolicy) (string, bool) {
	switch policy.layer {
	case "backend":
		return strings.TrimPrefix(path, "cmd/"), true
	case sampleLayer:
		return "sample", true
	case "main", "cli":
		return "", true // The shared entry has no private migration assets.
	}
	return strings.CutPrefix(path, assemblyPrefix)
}

func dependencyViolation(source, target, kind string, origin, destination packagePolicy) string {
	if service, asset := migrationAsset(target); asset {
		if owner, scoped := migrationConsumer(source, origin); scoped {
			if owner != service {
				return "cross-service migration dependency"
			}
			if strings.HasPrefix(source, assemblyPrefix) && destination.layer == "data" {
				return "" // A private assembly may load its own migration assets.
			}
		}
	}
	if kind != productionImport && (destination.layer == "test" || destination.layer == sampleLayer || source == target && kind == externalTestImport) {
		return ""
	}
	if kind != productionImport {
		if origin.layer == "server" && destination.layer == "data" {
			return ""
		}
		if origin.layer == "data" && target == "internal/data/schema" {
			return ""
		}
		if kind == internalTestImport && slices.Contains(internalTestPeers[source], target) ||
			kind == externalTestImport && slices.Contains(externalTestPeers[source], target) {
			return ""
		}
	}
	// Only backend failure logs may opt into driver-specific diagnostics.
	if packageBelow(target, "pkg/telemetry/pglog") && !packageBelow(source, "pkg/telemetry/pglog") {
		switch source {
		case "cmd/internal/cli", "internal/data/eventbus", "internal/server", "pkg/jobrunner":
			return ""
		}
		return "PostgreSQL diagnostics are restricted to backend failure logs"
	}
	if origin.layer == destination.layer {
		switch origin.layer {
		case "biz", "data":
			prefix := "internal/" + origin.layer + "/"
			from, to := strings.TrimPrefix(source, prefix), strings.TrimPrefix(target, prefix)
			if origin.layer == "biz" && slices.Contains(bizPeers[from], to) {
				return ""
			}
			if origin.layer == "data" {
				if to == "schema/migrate" && (from == "schema" || strings.HasPrefix(from, "schema/")) {
					return ""
				}
				if slices.Contains(dataPeers[from], to) {
					return ""
				}
				if strings.HasPrefix(from, "query/") && (to == "db" || to == "authzread" || to == "authzsql" || to == "filtersql" || (from == "query/search" && to == "searchtext")) {
					return ""
				}
			}
			return "unregistered " + origin.layer + " dependency"
		case "service":
			if source == "internal/service" && (target == "internal/service/automation" || target == "internal/service/crossspace") {
				return ""
			}
			if target == "internal/service/route" || target == "internal/service/httperr" {
				return ""
			}
			return "unregistered service dependency"
		case "tool":
			if source == "cmd/archmap" && target == "tools/archguard" {
				return ""
			}
			if source == "cmd/contractpack" && target == "tools/contractpack" {
				return ""
			}
			if (source == "cmd/archmap" || source == "tools/archguard") && target == "tools/archmap" {
				return ""
			}
		case "test", "api", "pkg", "conf", "server":
			return ""
		}
	}
	// The server injector and private CLI compose separate graphs. Only the CLI
	// dispatches benchmarks. Application packages cannot import either command.
	var allowed []string
	switch origin.layer {
	case sampleLayer:
		allowed = []string{sampleLayer, "discovery", "process", "conf", "biz", "data", "server", "service", "pkg", "api"}
	case "discovery":
		allowed = []string{"conf"}
	case "backend":
		allowed = []string{"discovery", "process", "conf", "biz", "data", "server", "service"}
	case "gateway":
		allowed = []string{"process", "conf", "discovery"}
	case "process":
		if target == "internal/server/lifecycle" || target == "pkg/telemetry" {
			return ""
		}
		allowed = []string{"conf"}
	case "main":
		allowed = []string{"cli", "conf", "biz", "data", "server", "service"}
	case "cli":
		allowed = []string{"conf", "biz", "data", "server", "pkg", "bench", "process"}
	case "data":
		allowed = []string{"biz", "conf", "pkg"}
	case "service":
		allowed = []string{"biz", "api", "conf"}
	case "server":
		allowed = []string{"service", "biz", "api", "conf", "pkg", "discovery"}
	case "tool":
		// The migration gate and executor share the directive parser.
		if source == "tools/archmap" && target == "internal/data/schema/migrate" {
			return ""
		}
		if source == "cmd/contractpack" && (target == "internal/biz/authz" || target == "internal/biz/event") {
			return ""
		}
		if source == "cmd/openapi" && target == "internal/service/protohttp" {
			return ""
		}
		if source == "cmd/permission-docs" && target == "internal/server" {
			return ""
		}
	case "test", "bench":
		allowed = []string{"biz", "data", "conf", "server", "service", "pkg", "api"}
	}
	if slices.Contains(allowed, destination.layer) {
		return ""
	}
	return origin.layer + " may not depend on " + destination.layer
}

// A root's tests may introduce an import; dependencies' tests are not linked
// into the root and therefore cannot extend a transitive import path.
func dependencyPathFrom(source, modulePrefix string, packages map[string]listedPackage, matches func(string) bool) []string {
	queue := [][]string{{source}}
	seen := map[string]bool{source: true}
	for index := 0; index < len(queue); index++ {
		path := queue[index]
		pkg := packages[path[len(path)-1]]
		imports := pkg.Imports
		if index == 0 {
			imports = slices.Concat(imports, pkg.TestImports, pkg.XTestImports)
		}
		for _, imported := range imports {
			target, local := strings.CutPrefix(imported, modulePrefix)
			if !local || seen[target] {
				continue
			}
			next := append(slices.Clone(path), target)
			if matches(target) {
				return next
			}
			seen[target] = true
			queue = append(queue, next)
		}
	}
	return nil
}
