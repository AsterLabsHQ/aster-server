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
)

// SQLMode governs executed SQL. Building a predicate fragment does not execute it.
type SQLMode uint8

const (
	SQLForbidden SQLMode = iota
	SQLReadOnly
	SQLOwned
	SQLUnmanaged
)

// ManagedPackage identifies the production package and its SQL policy.
type ManagedPackage struct {
	ImportPath string
	SQLMode    SQLMode
	Owner      string
}

type listedPackage struct {
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Module       *struct {
		Path string
		Main bool
	}
}

type packageRole uint8

const (
	layeredPackage packageRole = iota
	buildToolPackage
	testSupportPackage
)

type packagePolicy struct {
	layer int
	role  packageRole
	sql   SQLMode
	owner string
}

const retiredStorePath = "internal/store"
const testSupportPath = "internal/testworld"

const (
	productionImport   = "imports"
	internalTestImport = "internal test imports"
	externalTestImport = "external test imports"
	httpAdapterRoot    = "internal/api"
)

type importEdge struct{ target, kind string }
type packagePair struct{ source, target string }

var sameLayerEdges = map[packagePair]string{
	{"internal/platform/media", "internal/platform/files"}:                        "previews use only the file platform for storage and accounting",
	{"internal/platform/media", "internal/platform/jobs"}:                         "the coordinator fences publication with transactional leases",
	{"internal/platform/files", "internal/platform/filestore"}:                    "multipart sessions issue and reconcile signed storage operations",
	{"internal/platform/files", "internal/platform/jobs"}:                         "file verification and reclamation use durable leases",
	{"internal/platform/files", "internal/platform/errs"}:                         "file commands return typed validation and admission errors",
	{"internal/platform/jobs", "internal/platform/telemetry"}:                     "background task execution and delivery circuits emit shared telemetry",
	{"internal/eventbus", "internal/platform/validate"}:                           "event envelopes validate the same identifier format as their producers",
	{"internal/platform/validate", "internal/platform/errs"}:                      "shared validation helpers return typed domain validation errors",
	{"internal/formulakit", "internal/definitionkit/configmodel"}:                 "formula engine compiles and evaluates project field and rollup definitions",
	{"internal/formulakit", "internal/viewskit"}:                                  "formula engine compiles and evaluates panorama metric formulas",
	{"internal/authzread", "internal/authz"}:                                      "shared read-only authorization helpers inspect authenticated subjects",
	{"internal/authzread", "internal/authzsql"}:                                   "shared read-only authorization helpers compose static authz SQL fragments",
	{"internal/authzread", "internal/definitionkit"}:                              "shared read-only authorization helpers return project summaries",
	{"internal/authzread", "internal/definitionkit/configmodel"}:                  "shared read-only authorization helpers load formula and rollup definitions",
	{"internal/authzread", "internal/definitionkit/configengine"}:                 "public rollup proof uses the configured terminal type rules",
	{"internal/authzread", "internal/formulakit"}:                                 "shared read-only formula projection helpers evaluate formula fields",
	{"internal/definitionkit/configmodel", "internal/authz"}:                      "definition configuration collaborators carry authenticated subjects and installation proof",
	{"internal/definitionkit/configmodel", "internal/automationkit"}:              "definition configuration models include automation templates and runtime attempt causation",
	{"internal/definitionkit/configmodel", "internal/crossspacekit"}:              "definition configuration models include cross-space fields, options, and related-view filters",
	{"internal/definitionkit/configmodel", "internal/identitycontract"}:           "definition configuration models include permission group summaries",
	{"internal/definitionkit/configmodel", "internal/notificationkit"}:            "definition configuration models share node revision tokens",
	{"internal/definitionkit/configmodel", "internal/planningkit"}:                "definition configuration models include cross-project date-rule bindings and slots",
	{"internal/definitionkit/configmodel", "internal/viewskit"}:                   "definition configuration models include portable view, tree, filter, and metric chart settings",
	{"internal/definitionkit/configengine", "internal/authz"}:                     "configuration engine validates and normalizes actors and authorization references",
	{"internal/definitionkit/configengine", "internal/automationkit"}:             "configuration engine normalizes and validates automation templates and rules",
	{"internal/definitionkit/configengine", "internal/crossspacekit"}:             "configuration engine normalizes and validates cross-space fields and related-view filters",
	{"internal/definitionkit/configengine", "internal/definitionkit"}:             "configuration engine shares business-line and project summary models",
	{"internal/definitionkit/configengine", "internal/definitionkit/configmodel"}: "configuration engine operates on definition configuration models",
	{"internal/definitionkit/configengine", "internal/formulakit"}:                "configuration engine validates field and panorama metric formulas",
	{"internal/definitionkit/configengine", "internal/identitycontract"}:          "configuration engine shares permission group summaries",
	{"internal/definitionkit/configengine", "internal/notificationkit"}:           "configuration engine validates notification templates and chart references",
	{"internal/definitionkit/configengine", "internal/planningkit"}:               "configuration engine validates schedules, deliverables, and cross-project date-rule slots",
	{"internal/definitionkit/configengine", "internal/viewskit"}:                  "configuration engine validates views, tree views, schedules, filters, and metric charts",
	{"internal/definitionkit/configengine", "internal/workitemkit"}:               "configuration engine reuses work-item field, flow, and node runtime logic",
	{"internal/crossspacekit", "internal/automationkit"}:                          "cross-space work-item commands carry transaction-bound automation causation",
	{"internal/crossspacekit", "internal/authz"}:                                  "cross-space context keeps the authorized subject",
	{"internal/crossspacekit", "internal/eventkit"}:                               "cross-space hooks consume the shared project event envelope",
	{"internal/api", "internal/api/definition"}:                                   "HTTP composition root mounts the Definition adapter",
	{"internal/automationkit", "internal/authz"}:                                  "automation context keeps the authorized subject",
	{"internal/automationkit", "internal/eventkit"}:                               "automation triggers consume the shared event vocabulary",
	{"internal/automationkit", "internal/notificationkit"}:                        "automation actions share notification templates and chart references",
	{"internal/kafkaevents", "internal/eventbus"}:                                 "Kafka implements the transport contract",
	{"cmd/ones", "internal/api"}:                                                  "process composition registers the HTTP adapter",
	{"cmd/ones", "internal/bench"}:                                                "process composition exposes benchmark commands",
	{"internal/bench", "internal/api"}:                                            "benchmark composition exercises the HTTP adapter",
	{"internal/api", "internal/api/planning"}:                                     "HTTP composition root mounts the planning adapter",
	{"internal/planningkit", "internal/authz"}:                                    "planning contracts carry authenticated subjects and installation proof",
	{"internal/api", "internal/api/openplatform"}:                                 "HTTP composition root mounts the OpenPlatform adapter",
	{"internal/api", "internal/api/identity"}:                                     "HTTP composition root mounts the identity adapter",
	{"internal/api", "internal/api/views"}:                                        "HTTP composition root mounts the views adapter",
	{"internal/viewskit", "internal/authz"}:                                       "views contracts carry authenticated subjects and installation proof",
	{"internal/viewskit", "internal/definitionkit"}:                               "views contracts share space audit writer signatures",
	{"internal/viewskit", "internal/notificationkit"}:                             "views contracts share metric chart references and snapshot summaries",
	{"internal/api", "internal/api/search"}:                                       "HTTP composition root mounts the search adapter",
	{httpAdapterRoot, httpAdapterRoot + "/schedule"}:                              "HTTP composition root mounts the schedule read adapter",
	{httpAdapterRoot, httpAdapterRoot + "/panorama"}:                              "HTTP composition root mounts the panorama read adapter",
	{httpAdapterRoot, httpAdapterRoot + "/metrics"}:                               "HTTP composition root mounts the metrics read adapter",
	{"internal/query/schedule", "internal/query/views"}:                           "schedule view reuses read-only tree view projection",
	{"internal/query/metrics", "internal/query/views"}:                            "metrics query reuses read-only project view projection and criteria",
	{"internal/query/metrics", "internal/query/panorama"}:                         "metrics query reuses read-only panorama projection types",
	{"internal/api", "internal/api/crossspace"}:                                   "HTTP composition root mounts the cross-space adapter",
	{"internal/api", "internal/api/automation"}:                                   "HTTP composition root mounts the automation adapter",
	{"internal/api", "internal/api/notification"}:                                 "HTTP composition root mounts the notification adapter",
	{"internal/importexportkit", "internal/authz"}:                                "import collaborators carry authenticated subjects and installation proof",
	{"internal/reviewkit", "internal/authz"}:                                      "review collaborators carry authenticated subjects and installation proof",
	{"internal/reviewkit", "internal/notificationkit"}:                            "review operations consume scoped node mutation revisions",
	{"internal/api", "internal/api/importexport"}:                                 "HTTP composition root mounts the import adapter",
	{httpAdapterRoot, httpAdapterRoot + "/review"}:                                "HTTP composition root mounts the review adapter",
	{httpAdapterRoot, httpAdapterRoot + "/workitemquery"}:                         "HTTP composition root mounts the work-item read/export adapter",
	{httpAdapterRoot, httpAdapterRoot + "/workitem"}:                              "HTTP composition root mounts the work-item collaboration, links, and related-views adapter",
	{"internal/workitemkit", "internal/authz"}:                                    "work-item contracts carry authenticated subjects and installation proof",
	{"internal/workitemkit", "internal/crossspacekit"}:                            "work-item link and related-view contracts share cross-space link endpoints, view columns, and attach preview models",
	{"internal/workitemkit", "internal/definitionkit"}:                            "work-item read contracts share project and business-line models",
	{"internal/workitemkit", "internal/definitionkit/configmodel"}:                "work-item detail-tree collaborator carries resolved project definition and related-view settings",
	{"internal/workitemkit", "internal/eventkit"}:                                 "work-item audit contracts use the shared event actor and resource",
	{"internal/workitemkit", "internal/viewskit"}:                                 "work-item related-view queries share portable page, filter, and operation models",
	{"internal/query/workitem", "internal/query/views"}:                           "work-item query reuses read-only saved view lookup",
}

var externalTestEdges = map[packagePair]string{
	{"internal/domain/crossspace", "internal/domain/definition"}:   "integration tests stage source and target definitions",
	{"internal/domain/crossspace", "internal/domain/openplatform"}: "integration tests verify delegated installation access",
	{"internal/domain/definition", "internal/domain/identity"}:     "integration tests provision real organization and application actors",
}

var buildToolEdges = map[packagePair]string{
	{"internal/testworld/mediafixture", "internal/platform/filestore"}:                   "media tests provide a private in-memory object store",
	{"internal/testworld/attachmentfixture", "internal/domain/workitem"}:                 "attachment fixtures exercise the production work-item upload lifecycle",
	{"internal/testworld/attachmentfixture", "internal/platform/files"}:                  "attachment fixtures exercise verified upload sessions",
	{"internal/testworld/attachmentfixture", "internal/platform/filestore"}:              "attachment fixtures simulate S3 multipart transfer",
	{"internal/testworld/projectfixture", "internal/usecase/reviewaction"}:               "multi-domain integration fixtures execute the review coordinator",
	{"internal/testworld/projectfixture", "internal/domain/views"}:                       "multi-domain integration fixtures exercise view commands",
	{"internal/testworld/projectfixture", "internal/query/metrics"}:                      "multi-domain integration fixtures exercise metric projections",
	{"internal/testworld/projectfixture", "internal/query/panorama"}:                     "multi-domain integration fixtures exercise panorama reads",
	{"internal/testworld/projectfixture", "internal/query/views"}:                        "multi-domain integration fixtures exercise authorized view queries",
	{"internal/testworld/importexportfixture", "internal/testworld/notificationfixture"}: "import fixtures use a real notification channel writer",
	{"internal/testworld/importexportfixture", "internal/testworld/planningfixture"}:     "import fixtures apply date rules through Planning",
	{"internal/testworld/importexportfixture", "internal/testworld/workitemfixture"}:     "import fixtures exercise the work-item transaction pipeline",
	{"internal/testworld/importexportfixture", "internal/usecase/importsession"}:         "import fixtures run the production import coordinator",
	{"internal/testworld/importexportfixture", "internal/usecase/projectevents"}:         "import fixtures share project audit and outbox fan-out",
	{"internal/testworld/projectfixture", "internal/api"}:                                "multi-domain integration fixtures compose production services",
	{"internal/testworld/projectfixture", "internal/definitionkit/configengine"}:         "project fixtures use canonical configuration constants",
	{"internal/testworld/projectfixture", "internal/definitionkit/configmodel"}:          "project fixtures publish production definitions and templates",
	{"internal/testworld/projectfixture", "internal/domain/automation"}:                  "multi-domain integration fixtures exercise Automation",
	{"internal/testworld/projectfixture", "internal/domain/crossspace"}:                  "multi-domain integration fixtures exercise CrossSpace",
	{"internal/testworld/projectfixture", "internal/domain/definition"}:                  "multi-domain integration fixtures exercise Definition",
	{"internal/testworld/projectfixture", "internal/testworld/identityfixture"}:          "project fixtures bootstrap tenant roles through identity test fixtures",
	{"internal/testworld/projectfixture", "internal/domain/identity"}:                    "multi-domain integration fixtures exercise Identity",
	{"internal/testworld/projectfixture", "internal/domain/importexport"}:                "multi-domain integration fixtures exercise ImportExport",
	{"internal/testworld/projectfixture", "internal/domain/notification"}:                "multi-domain integration fixtures exercise Notification",
	{"internal/testworld/projectfixture", "internal/domain/openplatform"}:                "multi-domain integration fixtures exercise OpenPlatform",
	{"internal/testworld/projectfixture", "internal/domain/planning"}:                    "multi-domain integration fixtures exercise Planning",
	{"internal/testworld/projectfixture", "internal/domain/search"}:                      "multi-domain integration fixtures index searchable objects",
	{"internal/testworld/projectfixture", "internal/domain/workitem"}:                    "multi-domain integration fixtures exercise WorkItem",
	{"internal/testworld/projectfixture", "internal/platform/db"}:                        "project fixtures assemble transaction managers",
	{"internal/testworld/projectfixture", "internal/query/workitem"}:                     "project fixtures query authorized work items",
	{"internal/testworld/projectfixture", "internal/query/search"}:                       "project fixtures exercise authorized search",
	{"internal/testworld/projectfixture", "internal/usecase/planschedule"}:               "project fixtures execute the schedule coordinator",
	{"internal/testworld", "internal/authz"}:                                             "test actors carry canonical subjects and installation proofs",
	{"internal/testworld/pgfixture", "internal/platform/schema"}:                         "PostgreSQL test fixtures load the production schema",
	{"internal/testworld/pgfixture", "internal/testworld/searchfixture"}:                 "PostgreSQL demo fixtures initialize real search projections",
	{"internal/testworld/crossspacefixture", "internal/eventkit"}:                        "integration fixtures use the production outbox authorization snapshot statement",
	{"internal/testworld/crossspacefixture", "internal/domain/crossspace"}:               "integration fixtures exercise cross-space services",
	{"internal/testworld/crossspacefixture", "internal/crossspacekit"}:                   "integration fixtures share cross-space transaction contracts",
	{"internal/testworld/definitionfixture", "internal/crossspacekit"}:                   "integration fixtures attach cross-space hooks",
	{"internal/testworld/definitionfixture", "internal/definitionkit"}:                   "integration fixtures share definition record-flow and audit contracts",
	{"internal/testworld/definitionfixture", "internal/definitionkit/configmodel"}:       "integration fixtures share definition configuration models and collaborators",
	{"internal/testworld/definitionfixture", "internal/domain/crossspace"}:               "integration fixtures attach cross-space field binding writers",
	{"internal/testworld/definitionfixture", "internal/domain/definition"}:               "integration fixtures exercise Definition services",
	{"internal/testworld/definitionfixture", "internal/domain/identity"}:                 "integration fixtures attach Identity permission group commands",
	{"internal/testworld/definitionfixture", "internal/domain/notification"}:             "integration fixtures attach space access notification writers",
	{"internal/testworld/definitionfixture", "internal/domain/planning"}:                 "integration fixtures attach planning date-rule binding writers",
	{"internal/testworld/definitionfixture", "internal/domain/search"}:                   "integration fixtures attach search catalog title writers",
	{"internal/testworld/definitionfixture", "internal/domain/views"}:                    "integration fixtures attach views writers",
	{"internal/testworld/definitionfixture", "internal/domain/workitem"}:                 "integration fixtures attach work-item role default binding collaborators",
	{"internal/testworld/definitionfixture", "internal/planningkit"}:                     "integration fixtures share planning transaction contracts",
	{"internal/testworld/definitionfixture", "internal/platform/db"}:                     "integration fixtures use the domain transaction manager",
	{"internal/testworld/definitionfixture", "internal/viewskit"}:                        "integration fixtures share views transaction contracts",
	{"internal/testworld/automationfixture", "internal/domain/automation"}:               "integration fixtures exercise automation services",
	{"internal/testworld/automationfixture", "internal/automationkit"}:                   "integration fixtures share automation contracts",
	{"internal/testworld/automationfixture", "internal/notificationkit"}:                 "integration fixtures attach notification writers",
	{"internal/testworld/importexportfixture", "internal/domain/importexport"}:           "integration fixtures exercise the import service and worker",
	{"internal/testworld/importexportfixture", "internal/importexportkit"}:               "integration fixtures compose transaction-bound import collaborators",
	{"internal/testworld/importexportfixture", "internal/platform/db"}:                   "integration fixtures use the domain transaction manager",
	{"internal/testworld/notificationfixture", "internal/domain/notification"}:           "integration fixtures exercise the notification service",
	{"internal/testworld/notificationfixture", "internal/notificationkit"}:               "integration fixtures expose shared notification writer inputs",
	{"internal/testworld/notificationfixture", "internal/platform/db"}:                   "integration fixtures use the domain transaction manager",
	{"internal/testworld/notificationfixture", "internal/webhook"}:                       "integration fixtures use webhook delivery results",
	{"internal/testworld/identityfixture", "internal/domain/identity"}:                   "integration fixtures exercise the identity service",
	{"internal/testworld/identityfixture", "internal/platform/db"}:                       "integration fixtures use the domain transaction manager",
	{"internal/testworld/openplatformfixture", "internal/domain/openplatform"}:           "integration fixtures exercise the OpenPlatform service",
	{"internal/testworld/openplatformfixture", "internal/platform/db"}:                   "integration fixtures use the domain transaction manager",
	{"internal/testworld/openplatformfixture", "internal/webhook"}:                       "integration fixtures share webhook delivery result types",
	{"internal/testworld/searchfixture", "internal/domain/search"}:                       "integration fixtures exercise the search write service",
	{"internal/testworld/searchfixture", "internal/query/search"}:                        "integration fixtures exercise the search query service",
	{"internal/testworld/searchfixture", "internal/searchkit"}:                           "integration fixtures expose the search document writer",
	{"internal/testworld/searchfixture", "internal/platform/db"}:                         "integration fixtures use the search transaction manager",
	{"internal/testworld/searchfixture", "internal/authz"}:                               "integration fixtures construct search query subjects",
	{"internal/testworld/panoramafixture", "internal/query/panorama"}:                    "integration fixtures exercise the panorama query service",
	{"internal/testworld/panoramafixture", "internal/platform/db"}:                       "integration fixtures use the panorama transaction manager",
	{"internal/testworld/panoramafixture", "internal/authz"}:                             "integration fixtures construct panorama query subjects",
	{"internal/testworld/metricsfixture", "internal/query/metrics"}:                      "integration fixtures exercise the metrics query service",
	{"internal/testworld/metricsfixture", "internal/platform/db"}:                        "integration fixtures use the metrics transaction manager",
	{"internal/testworld/metricsfixture", "internal/authz"}:                              "integration fixtures construct metrics query callers",
	{"internal/testworld/metricsfixture", "internal/notificationkit"}:                    "integration fixtures share metric chart reference types",
	{"internal/testworld/planningfixture", "internal/domain/planning"}:                   "integration fixtures exercise the planning service",
	{"internal/testworld/planningfixture", "internal/domain/automation"}:                 "planning fixtures attach the automation plan-date writer",
	{"internal/testworld/planningfixture", "internal/usecase/planschedule"}:              "planning fixtures use the production schedule coordinator",
	{"internal/testworld/planningfixture", "internal/planningkit"}:                       "integration fixtures share planning transaction contracts",
	{"internal/testworld/planningfixture", "internal/workitemkit"}:                       "integration fixtures wire work-item transactional pipelines into planning",
	{"internal/testworld/planningfixture", "internal/definitionkit/configmodel"}:         "integration fixtures share task template and plan configuration models",
	{"internal/testworld/planningfixture", "internal/platform/db"}:                       "integration fixtures use the domain transaction manager",
	{"internal/testworld/planningfixture", "internal/authz"}:                             "integration fixtures construct planning subjects",
	{"internal/testworld/reviewfixture", "internal/domain/review"}:                       "integration fixtures exercise the review service",
	{"internal/testworld/reviewfixture", "internal/usecase/reviewaction"}:                "integration fixtures exercise the review write transaction orchestration",
	{"internal/testworld/reviewfixture", "internal/reviewkit"}:                           "integration fixtures share review transaction contracts",
	{"internal/testworld/reviewfixture", "internal/platform/db"}:                         "integration fixtures use the domain transaction manager",
	{"internal/testworld/reviewfixture", "internal/authz"}:                               "integration fixtures construct review subjects",
	{"internal/testworld/workitemqueryfixture", "internal/query/workitem"}:               "integration fixtures exercise the work-item query service",
	{"internal/testworld/workitemqueryfixture", "internal/query/views"}:                  "integration fixtures share query caller and filter types",
	{"internal/testworld/workitemqueryfixture", "internal/platform/db"}:                  "integration fixtures use the work-item query transaction manager",
	{"internal/testworld/workitemqueryfixture", "internal/authz"}:                        "integration fixtures construct work-item query subjects",
	{"internal/testworld/workitemfixture", "internal/domain/workitem"}:                   "integration fixtures exercise the work-item domain service",
	{"internal/testworld/workitemfixture", "internal/domain/automation"}:                 "work-item fixtures attach the automation record-date writer",
	{"internal/testworld/workitemfixture", "internal/domain/planning"}:                   "work-item fixtures attach the planning node-start writer",
	{"internal/testworld/workitemfixture", "internal/usecase/workitemcreate"}:            "work-item fixtures use the production creation coordinator",
	{"internal/testworld/workitemfixture", "internal/usecase/nodecomplete"}:              "node-intent fixtures run the production worker coordinator",
	{"internal/testworld/workitemfixture", "internal/domain/search"}:                     "integration fixtures attach search comment index writers",
	{"internal/testworld/workitemfixture", "internal/workitemkit"}:                       "integration fixtures share work-item transaction contracts",
	{"internal/testworld/workitemfixture", "internal/definitionkit/configmodel"}:         "integration fixtures share project definition role default models",
	{"internal/testworld/workitemfixture", "internal/searchkit"}:                         "integration fixtures share search writer contracts",
	{"internal/testworld/workitemfixture", "internal/platform/db"}:                       "integration fixtures use the domain transaction manager",
	{"internal/testworld/workitemfixture", "internal/authz"}:                             "integration fixtures construct work-item subjects",
	{"internal/testworld/viewsfixture", "internal/domain/views"}:                         "integration fixtures exercise the views domain service",
	{"internal/testworld/viewsfixture", "internal/domain/definition"}:                    "integration fixtures attach Definition space audit writers",
	{"internal/testworld/viewsfixture", "internal/domain/search"}:                        "integration fixtures attach search catalog title writers",
	{"internal/testworld/viewsfixture", "internal/viewskit"}:                             "integration fixtures share views transaction contracts",
	{"internal/testworld/viewsfixture", "internal/definitionkit"}:                        "integration fixtures share space audit contracts",
	{"internal/testworld/viewsfixture", "internal/platform/db"}:                          "integration fixtures use the domain transaction manager",
	{"internal/testworld/viewsfixture", "internal/authz"}:                                "integration fixtures construct views subjects",
	{"cmd/permission-docs", "internal/api"}:                                              "permission docs enumerate current routes",
	{"cmd/archmap", "internal/archmap"}:                                                  "architecture inventory entry point",
	{"internal/archguard", "internal/archmap"}:                                           "architecture gate reuses the SQL parser",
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
	return CheckWrites(ctx, root, managed)
}

func listPackages(ctx context.Context, root string) (string, []listedPackage, error) {
	if err := rejectNestedGoModules(root); err != nil {
		return "", nil, err
	}
	fields := "ImportPath,Imports,TestImports,XTestImports,Module"
	command := exec.CommandContext(ctx, "go", "list", "-mod=readonly", "-json="+fields, "./...")
	command.Dir = root
	// Evaluate the current Go target without an ambient workspace or custom GOFLAGS.
	command.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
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
	for _, source := range []string{"internal", "cmd", "api"} {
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
	case "internal/testworld/projectfixture", "internal/testworld/attachmentfixture", "internal/testworld/mediafixture":
		return packagePolicy{role: testSupportPackage, sql: SQLUnmanaged}, true
	case testSupportPath, "internal/testworld/pgfixture", "internal/testworld/openplatformfixture", "internal/testworld/searchfixture", "internal/testworld/panoramafixture", "internal/testworld/metricsfixture", "internal/testworld/planningfixture", "internal/testworld/reviewfixture", "internal/testworld/workitemqueryfixture", "internal/testworld/workitemfixture", "internal/testworld/notificationfixture", "internal/testworld/identityfixture", "internal/testworld/automationfixture", "internal/testworld/crossspacefixture", "internal/testworld/importexportfixture", "internal/testworld/definitionfixture", "internal/testworld/viewsfixture":
		return packagePolicy{role: testSupportPackage, sql: SQLUnmanaged}, true
	case "cmd/archmap", "cmd/permission-docs", "internal/archmap", "internal/archguard":
		return packagePolicy{role: buildToolPackage, sql: SQLUnmanaged}, true
	case "internal/platform/validate":
		return packagePolicy{layer: 1, sql: SQLForbidden}, true
	case "internal/eventbus", "internal/kafkaevents", "internal/webhook":
		return packagePolicy{layer: 1, sql: SQLForbidden}, true
	case "api", "internal/formulakit", "internal/notificationkit", "internal/identitycontract", "internal/automationkit", "internal/crossspacekit", "internal/importexportkit", "internal/definitionkit", "internal/definitionkit/configmodel", "internal/definitionkit/configengine", "internal/planningkit", "internal/reviewkit", "internal/searchkit", "internal/viewskit", "internal/workitemkit":
		return packagePolicy{layer: 2, sql: SQLForbidden}, true
	case "internal/authzread":
		return packagePolicy{layer: 2, sql: SQLReadOnly}, true
	case "cmd/ones", "internal/api", "internal/bench":
		return packagePolicy{layer: 5, sql: SQLUnmanaged}, true
	}

	switch {
	case packageBelow(path, "internal/platform"):
		return packagePolicy{layer: 1, sql: SQLOwned, owner: "platform"}, true
	case packageBelow(path, "internal/authz"), packageBelow(path, "internal/authzsql"):
		return packagePolicy{layer: 2, sql: SQLForbidden}, true
	case packageBelow(path, "internal/eventkit"):
		return packagePolicy{layer: 2, sql: SQLOwned, owner: "eventkit"}, true
	case strings.HasPrefix(path, "internal/domain/"):
		owner, _, _ := strings.Cut(strings.TrimPrefix(path, "internal/domain/"), "/")
		return packagePolicy{layer: 3, sql: SQLOwned, owner: owner}, true
	case packageBelow(path, "internal/usecase"):
		return packagePolicy{layer: 4, sql: SQLForbidden}, true
	case packageBelow(path, "internal/query"):
		return packagePolicy{layer: 4, sql: SQLReadOnly}, true
	case strings.HasPrefix(path, "internal/api/"):
		return packagePolicy{layer: 5, sql: SQLForbidden}, true
	default:
		return packagePolicy{}, false
	}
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
		if path := retiredStorePathFrom(source, modulePrefix, byPath); len(path) > 2 {
			violations = append(violations, "transitive legacy Store dependency: "+strings.Join(path, " -> "))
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

func dependencyViolation(source, target, kind string, origin, destination packagePolicy) string {
	if source == target && kind == externalTestImport {
		return ""
	}
	if destination.role == testSupportPackage && kind != productionImport {
		return ""
	}

	pair := packagePair{source, target}
	if kind == externalTestImport {
		if _, allowed := externalTestEdges[pair]; allowed {
			return ""
		}
	}
	if origin.role != layeredPackage || destination.role != layeredPackage {
		if _, allowed := buildToolEdges[pair]; allowed {
			return ""
		}
		return "dependency crosses a tooling, testing, or legacy boundary"
	}
	if origin.layer < destination.layer {
		return fmt.Sprintf("L%d may not depend on L%d", origin.layer, destination.layer)
	}
	if origin.layer == destination.layer {
		if _, allowed := sameLayerEdges[pair]; !allowed {
			return fmt.Sprintf("same-layer L%d dependency is not registered", origin.layer)
		}
	}
	return ""
}

// A root's tests may introduce an import; dependencies' tests are not linked
// into the root and therefore cannot extend a transitive import path.
func retiredStorePathFrom(source, modulePrefix string, packages map[string]listedPackage) []string {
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
			if packageBelow(target, retiredStorePath) {
				return next
			}
			seen[target] = true
			queue = append(queue, next)
		}
	}
	return nil
}
