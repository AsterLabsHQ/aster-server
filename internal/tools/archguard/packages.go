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
const testSupportPath = "internal/tools/testworld"

const (
	productionImport   = "imports"
	internalTestImport = "internal test imports"
	externalTestImport = "external test imports"
	httpAdapterRoot    = "internal/api"
)

type importEdge struct{ target, kind string }
type packagePair struct{ source, target string }

var sameLayerEdges = map[packagePair]string{
	{"internal/platform/media", "internal/platform/files"}:                               "previews use only the file platform for storage and accounting",
	{"internal/platform/media", "internal/platform/jobs"}:                                "the coordinator fences publication with transactional leases",
	{"internal/platform/files", "internal/platform/filestore"}:                           "multipart sessions issue and reconcile signed storage operations",
	{"internal/platform/files", "internal/platform/jobs"}:                                "file verification and reclamation use durable leases",
	{"internal/platform/files", "internal/platform/errs"}:                                "file commands return typed validation and admission errors",
	{"internal/platform/jobs", "internal/platform/telemetry"}:                            "background task execution and delivery circuits emit shared telemetry",
	{"internal/platform/eventbus", "internal/platform/validate"}:                         "event envelopes validate the same identifier format as their producers",
	{"internal/platform/validate", "internal/platform/errs"}:                             "shared validation helpers return typed domain validation errors",
	{"internal/kernel/formula", "internal/kernel/configmodel"}:                           "formula engine compiles and evaluates project field and rollup definitions",
	{"internal/kernel/formula", "internal/contracts/viewscontract"}:                      "formula engine compiles and evaluates panorama metric formulas",
	{"internal/kernel/authzread", "internal/kernel/authz"}:                               "shared read-only authorization helpers inspect authenticated subjects",
	{"internal/kernel/authzread", "internal/kernel/authzsql"}:                            "shared read-only authorization helpers compose static authz SQL fragments",
	{"internal/kernel/authzread", "internal/contracts/definitioncontract"}:               "shared read-only authorization helpers return project summaries",
	{"internal/kernel/authzread", "internal/kernel/configmodel"}:                         "shared read-only authorization helpers load formula and rollup definitions",
	{"internal/kernel/authzread", "internal/kernel/configengine"}:                        "public rollup proof uses the configured terminal type rules",
	{"internal/kernel/authzread", "internal/kernel/formula"}:                             "shared read-only formula projection helpers evaluate formula fields",
	{"internal/kernel/configmodel", "internal/kernel/authz"}:                             "definition configuration collaborators carry authenticated subjects and installation proof",
	{"internal/kernel/configmodel", "internal/contracts/automationcontract"}:             "definition configuration models include automation templates and runtime attempt causation",
	{"internal/kernel/configmodel", "internal/contracts/crossspacecontract"}:             "definition configuration models include cross-space fields, options, and related-view filters",
	{"internal/kernel/configmodel", "internal/contracts/identitycontract"}:               "definition configuration models include permission group summaries",
	{"internal/kernel/configmodel", "internal/contracts/notificationcontract"}:           "definition configuration models share node revision tokens",
	{"internal/kernel/configmodel", "internal/contracts/planningcontract"}:               "definition configuration models include cross-project date-rule bindings and slots",
	{"internal/kernel/configmodel", "internal/contracts/viewscontract"}:                  "definition configuration models include portable view, tree, filter, and metric chart settings",
	{"internal/kernel/configengine", "internal/kernel/authz"}:                            "configuration engine validates and normalizes actors and authorization references",
	{"internal/kernel/configengine", "internal/contracts/automationcontract"}:            "configuration engine normalizes and validates automation templates and rules",
	{"internal/kernel/configengine", "internal/contracts/crossspacecontract"}:            "configuration engine normalizes and validates cross-space fields and related-view filters",
	{"internal/kernel/configengine", "internal/contracts/definitioncontract"}:            "configuration engine shares business-line and project summary models",
	{"internal/kernel/configengine", "internal/kernel/configmodel"}:                      "configuration engine operates on definition configuration models",
	{"internal/kernel/configengine", "internal/kernel/formula"}:                          "configuration engine validates field and panorama metric formulas",
	{"internal/kernel/configengine", "internal/contracts/identitycontract"}:              "configuration engine shares permission group summaries",
	{"internal/kernel/configengine", "internal/contracts/notificationcontract"}:          "configuration engine validates notification templates and chart references",
	{"internal/kernel/configengine", "internal/contracts/planningcontract"}:              "configuration engine validates schedules, deliverables, and cross-project date-rule slots",
	{"internal/kernel/configengine", "internal/contracts/viewscontract"}:                 "configuration engine validates views, tree views, schedules, filters, and metric charts",
	{"internal/kernel/configengine", "internal/contracts/workitemcontract"}:              "configuration engine reuses work-item field, flow, and node runtime logic",
	{"internal/contracts/crossspacecontract", "internal/contracts/automationcontract"}:   "cross-space work-item commands carry transaction-bound automation causation",
	{"internal/contracts/crossspacecontract", "internal/kernel/authz"}:                   "cross-space context keeps the authorized subject",
	{"internal/contracts/crossspacecontract", "internal/kernel/events"}:                  "cross-space hooks consume the shared project event envelope",
	{"internal/api", "internal/api/definition"}:                                          "HTTP composition root mounts the Definition adapter",
	{"internal/contracts/automationcontract", "internal/kernel/authz"}:                   "automation context keeps the authorized subject",
	{"internal/contracts/automationcontract", "internal/kernel/events"}:                  "automation triggers consume the shared event vocabulary",
	{"internal/contracts/automationcontract", "internal/contracts/notificationcontract"}: "automation actions share notification templates and chart references",
	{"internal/platform/kafkaevents", "internal/platform/eventbus"}:                      "Kafka implements the transport contract",
	{"cmd/ones", "internal/api"}:                                                         "process composition registers the HTTP adapter",
	{"cmd/ones", "internal/tools/bench"}:                                                 "process composition exposes benchmark commands",
	{"internal/tools/bench", "internal/api"}:                                             "benchmark composition exercises the HTTP adapter",
	{"internal/api", "internal/api/planning"}:                                            "HTTP composition root mounts the planning adapter",
	{"internal/contracts/planningcontract", "internal/kernel/authz"}:                     "planning contracts carry authenticated subjects and installation proof",
	{"internal/api", "internal/api/openplatform"}:                                        "HTTP composition root mounts the OpenPlatform adapter",
	{"internal/api", "internal/api/identity"}:                                            "HTTP composition root mounts the identity adapter",
	{"internal/api", "internal/api/views"}:                                               "HTTP composition root mounts the views adapter",
	{"internal/contracts/viewscontract", "internal/kernel/authz"}:                        "views contracts carry authenticated subjects and installation proof",
	{"internal/contracts/viewscontract", "internal/contracts/definitioncontract"}:        "views contracts share space audit writer signatures",
	{"internal/contracts/viewscontract", "internal/contracts/notificationcontract"}:      "views contracts share metric chart references and snapshot summaries",
	{"internal/api", "internal/api/search"}:                                              "HTTP composition root mounts the search adapter",
	{httpAdapterRoot, httpAdapterRoot + "/schedule"}:                                     "HTTP composition root mounts the schedule read adapter",
	{httpAdapterRoot, httpAdapterRoot + "/panorama"}:                                     "HTTP composition root mounts the panorama read adapter",
	{httpAdapterRoot, httpAdapterRoot + "/metrics"}:                                      "HTTP composition root mounts the metrics read adapter",
	{"internal/app/query/schedule", "internal/app/query/views"}:                          "schedule view reuses read-only tree view projection",
	{"internal/app/query/metrics", "internal/app/query/views"}:                           "metrics query reuses read-only project view projection and criteria",
	{"internal/app/query/metrics", "internal/app/query/panorama"}:                        "metrics query reuses read-only panorama projection types",
	{"internal/api", "internal/api/crossspace"}:                                          "HTTP composition root mounts the cross-space adapter",
	{"internal/api", "internal/api/automation"}:                                          "HTTP composition root mounts the automation adapter",
	{"internal/api", "internal/api/notification"}:                                        "HTTP composition root mounts the notification adapter",
	{"internal/contracts/importexportcontract", "internal/kernel/authz"}:                 "import collaborators carry authenticated subjects and installation proof",
	{"internal/contracts/reviewcontract", "internal/kernel/authz"}:                       "review collaborators carry authenticated subjects and installation proof",
	{"internal/contracts/reviewcontract", "internal/contracts/notificationcontract"}:     "review operations consume scoped node mutation revisions",
	{"internal/api", "internal/api/importexport"}:                                        "HTTP composition root mounts the import adapter",
	{httpAdapterRoot, httpAdapterRoot + "/review"}:                                       "HTTP composition root mounts the review adapter",
	{httpAdapterRoot, httpAdapterRoot + "/workitemquery"}:                                "HTTP composition root mounts the work-item read/export adapter",
	{httpAdapterRoot, httpAdapterRoot + "/workitem"}:                                     "HTTP composition root mounts the work-item collaboration, links, and related-views adapter",
	{"internal/contracts/workitemcontract", "internal/kernel/authz"}:                     "work-item contracts carry authenticated subjects and installation proof",
	{"internal/contracts/workitemcontract", "internal/contracts/crossspacecontract"}:     "work-item link and related-view contracts share cross-space link endpoints, view columns, and attach preview models",
	{"internal/contracts/workitemcontract", "internal/contracts/definitioncontract"}:     "work-item read contracts share project and business-line models",
	{"internal/contracts/workitemcontract", "internal/kernel/configmodel"}:               "work-item detail-tree collaborator carries resolved project definition and related-view settings",
	{"internal/contracts/workitemcontract", "internal/kernel/events"}:                    "work-item audit contracts use the shared event actor and resource",
	{"internal/contracts/workitemcontract", "internal/contracts/viewscontract"}:          "work-item related-view queries share portable page, filter, and operation models",
	{"internal/app/query/workitem", "internal/app/query/views"}:                          "work-item query reuses read-only saved view lookup",
}

var externalTestEdges = map[packagePair]string{
	{"internal/domain/crossspace", "internal/domain/definition"}:   "integration tests stage source and target definitions",
	{"internal/domain/crossspace", "internal/domain/openplatform"}: "integration tests verify delegated installation access",
	{"internal/domain/definition", "internal/domain/identity"}:     "integration tests provision real organization and application actors",
}

var buildToolEdges = map[packagePair]string{
	{"internal/tools/bench", "internal/app/command/nodecomplete"}:                                    "benchmarks exercise node completion",
	{"internal/tools/bench", "internal/app/query/metrics"}:                                           "benchmarks read metrics",
	{"internal/tools/bench", "internal/app/query/panorama"}:                                          "benchmarks read panoramas",
	{"internal/tools/bench", "internal/app/query/schedule"}:                                          "benchmarks read schedules",
	{"internal/tools/bench", "internal/app/query/search"}:                                            "benchmarks run searches",
	{"internal/tools/bench", "internal/app/query/views"}:                                             "benchmarks read views",
	{"internal/tools/bench", "internal/app/query/workitem"}:                                          "benchmarks read work items",
	{"internal/tools/bench", "internal/contracts/crossspacecontract"}:                                "benchmarks seed cross-space relationships",
	{"internal/tools/bench", "internal/contracts/planningcontract"}:                                  "benchmarks use planning inputs",
	{"internal/tools/bench", "internal/contracts/viewscontract"}:                                     "benchmarks seed views",
	{"internal/tools/bench", "internal/contracts/workitemcontract"}:                                  "benchmarks use work-item inputs",
	{"internal/tools/bench", "internal/domain/definition"}:                                           "benchmarks seed definitions",
	{"internal/tools/bench", "internal/domain/identity"}:                                             "benchmarks provision identities",
	{"internal/tools/bench", "internal/domain/notification"}:                                         "benchmarks exercise notification delivery",
	{"internal/tools/bench", "internal/domain/openplatform"}:                                         "benchmarks exercise OpenPlatform services",
	{"internal/tools/bench", "internal/domain/planning"}:                                             "benchmarks exercise planning services",
	{"internal/tools/bench", "internal/domain/search"}:                                               "benchmarks exercise search services",
	{"internal/tools/bench", "internal/domain/workitem"}:                                             "benchmarks exercise work-item services",
	{"internal/tools/bench", "internal/kernel/authz"}:                                                "benchmarks construct authorization subjects",
	{"internal/tools/bench", "internal/kernel/configmodel"}:                                          "benchmarks seed project configuration",
	{"internal/tools/bench", "internal/kernel/events"}:                                               "benchmarks exercise event delivery",
	{"internal/tools/bench", "internal/platform/config"}:                                             "benchmarks load runtime configuration",
	{"internal/tools/bench", "internal/platform/db"}:                                                 "benchmarks use managed transactions",
	{"internal/tools/bench", "internal/platform/errs"}:                                               "benchmarks inspect typed errors",
	{"internal/tools/bench", "internal/platform/eventbus"}:                                           "benchmarks exercise event transport",
	{"internal/tools/bench", "internal/platform/schema"}:                                             "benchmarks initialize the schema",
	{"internal/tools/bench", "internal/platform/webhook"}:                                            "benchmarks exercise webhook delivery",
	{"internal/tools/testworld/mediafixture", "internal/platform/filestore"}:                         "media tests provide a private in-memory object store",
	{"internal/tools/testworld/attachmentfixture", "internal/domain/workitem"}:                       "attachment fixtures exercise the production work-item upload lifecycle",
	{"internal/tools/testworld/attachmentfixture", "internal/platform/files"}:                        "attachment fixtures exercise verified upload sessions",
	{"internal/tools/testworld/attachmentfixture", "internal/platform/filestore"}:                    "attachment fixtures simulate S3 multipart transfer",
	{"internal/tools/testworld/projectfixture", "internal/app/command/reviewaction"}:                 "multi-domain integration fixtures execute the review coordinator",
	{"internal/tools/testworld/projectfixture", "internal/domain/views"}:                             "multi-domain integration fixtures exercise view commands",
	{"internal/tools/testworld/projectfixture", "internal/app/query/metrics"}:                        "multi-domain integration fixtures exercise metric projections",
	{"internal/tools/testworld/projectfixture", "internal/app/query/panorama"}:                       "multi-domain integration fixtures exercise panorama reads",
	{"internal/tools/testworld/projectfixture", "internal/app/query/views"}:                          "multi-domain integration fixtures exercise authorized view queries",
	{"internal/tools/testworld/importexportfixture", "internal/tools/testworld/notificationfixture"}: "import fixtures use a real notification channel writer",
	{"internal/tools/testworld/importexportfixture", "internal/tools/testworld/planningfixture"}:     "import fixtures apply date rules through Planning",
	{"internal/tools/testworld/importexportfixture", "internal/tools/testworld/workitemfixture"}:     "import fixtures exercise the work-item transaction pipeline",
	{"internal/tools/testworld/importexportfixture", "internal/app/command/importsession"}:           "import fixtures run the production import coordinator",
	{"internal/tools/testworld/importexportfixture", "internal/app/command/projectevents"}:           "import fixtures share project audit and outbox fan-out",
	{"internal/tools/testworld/projectfixture", "internal/api"}:                                      "multi-domain integration fixtures compose production services",
	{"internal/tools/testworld/projectfixture", "internal/kernel/configengine"}:                      "project fixtures use canonical configuration constants",
	{"internal/tools/testworld/projectfixture", "internal/kernel/configmodel"}:                       "project fixtures publish production definitions and templates",
	{"internal/tools/testworld/projectfixture", "internal/domain/automation"}:                        "multi-domain integration fixtures exercise Automation",
	{"internal/tools/testworld/projectfixture", "internal/domain/crossspace"}:                        "multi-domain integration fixtures exercise CrossSpace",
	{"internal/tools/testworld/projectfixture", "internal/domain/definition"}:                        "multi-domain integration fixtures exercise Definition",
	{"internal/tools/testworld/projectfixture", "internal/tools/testworld/identityfixture"}:          "project fixtures bootstrap tenant roles through identity test fixtures",
	{"internal/tools/testworld/projectfixture", "internal/domain/identity"}:                          "multi-domain integration fixtures exercise Identity",
	{"internal/tools/testworld/projectfixture", "internal/domain/importexport"}:                      "multi-domain integration fixtures exercise ImportExport",
	{"internal/tools/testworld/projectfixture", "internal/domain/notification"}:                      "multi-domain integration fixtures exercise Notification",
	{"internal/tools/testworld/projectfixture", "internal/domain/openplatform"}:                      "multi-domain integration fixtures exercise OpenPlatform",
	{"internal/tools/testworld/projectfixture", "internal/domain/planning"}:                          "multi-domain integration fixtures exercise Planning",
	{"internal/tools/testworld/projectfixture", "internal/domain/search"}:                            "multi-domain integration fixtures index searchable objects",
	{"internal/tools/testworld/projectfixture", "internal/domain/workitem"}:                          "multi-domain integration fixtures exercise WorkItem",
	{"internal/tools/testworld/projectfixture", "internal/platform/db"}:                              "project fixtures assemble transaction managers",
	{"internal/tools/testworld/projectfixture", "internal/app/query/workitem"}:                       "project fixtures query authorized work items",
	{"internal/tools/testworld/projectfixture", "internal/app/query/search"}:                         "project fixtures exercise authorized search",
	{"internal/tools/testworld/projectfixture", "internal/app/command/planschedule"}:                 "project fixtures execute the schedule coordinator",
	{"internal/tools/testworld", "internal/kernel/authz"}:                                            "test actors carry canonical subjects and installation proofs",
	{"internal/tools/testworld/pgfixture", "internal/platform/schema"}:                               "PostgreSQL test fixtures load the production schema",
	{"internal/tools/testworld/pgfixture", "internal/tools/testworld/searchfixture"}:                 "PostgreSQL demo fixtures initialize real search projections",
	{"internal/tools/testworld/crossspacefixture", "internal/kernel/events"}:                         "integration fixtures use the production outbox authorization snapshot statement",
	{"internal/tools/testworld/crossspacefixture", "internal/domain/crossspace"}:                     "integration fixtures exercise cross-space services",
	{"internal/tools/testworld/crossspacefixture", "internal/contracts/crossspacecontract"}:          "integration fixtures share cross-space transaction contracts",
	{"internal/tools/testworld/definitionfixture", "internal/contracts/crossspacecontract"}:          "integration fixtures attach cross-space hooks",
	{"internal/tools/testworld/definitionfixture", "internal/contracts/definitioncontract"}:          "integration fixtures share definition record-flow and audit contracts",
	{"internal/tools/testworld/definitionfixture", "internal/kernel/configmodel"}:                    "integration fixtures share definition configuration models and collaborators",
	{"internal/tools/testworld/definitionfixture", "internal/domain/crossspace"}:                     "integration fixtures attach cross-space field binding writers",
	{"internal/tools/testworld/definitionfixture", "internal/domain/definition"}:                     "integration fixtures exercise Definition services",
	{"internal/tools/testworld/definitionfixture", "internal/domain/identity"}:                       "integration fixtures attach Identity permission group commands",
	{"internal/tools/testworld/definitionfixture", "internal/domain/notification"}:                   "integration fixtures attach space access notification writers",
	{"internal/tools/testworld/definitionfixture", "internal/domain/planning"}:                       "integration fixtures attach planning date-rule binding writers",
	{"internal/tools/testworld/definitionfixture", "internal/domain/search"}:                         "integration fixtures attach search catalog title writers",
	{"internal/tools/testworld/definitionfixture", "internal/domain/views"}:                          "integration fixtures attach views writers",
	{"internal/tools/testworld/definitionfixture", "internal/domain/workitem"}:                       "integration fixtures attach work-item role default binding collaborators",
	{"internal/tools/testworld/definitionfixture", "internal/contracts/planningcontract"}:            "integration fixtures share planning transaction contracts",
	{"internal/tools/testworld/definitionfixture", "internal/platform/db"}:                           "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/definitionfixture", "internal/contracts/viewscontract"}:               "integration fixtures share views transaction contracts",
	{"internal/tools/testworld/automationfixture", "internal/domain/automation"}:                     "integration fixtures exercise automation services",
	{"internal/tools/testworld/automationfixture", "internal/contracts/automationcontract"}:          "integration fixtures share automation contracts",
	{"internal/tools/testworld/automationfixture", "internal/contracts/notificationcontract"}:        "integration fixtures attach notification writers",
	{"internal/tools/testworld/importexportfixture", "internal/domain/importexport"}:                 "integration fixtures exercise the import service and worker",
	{"internal/tools/testworld/importexportfixture", "internal/contracts/importexportcontract"}:      "integration fixtures compose transaction-bound import collaborators",
	{"internal/tools/testworld/importexportfixture", "internal/platform/db"}:                         "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/notificationfixture", "internal/domain/notification"}:                 "integration fixtures exercise the notification service",
	{"internal/tools/testworld/notificationfixture", "internal/contracts/notificationcontract"}:      "integration fixtures expose shared notification writer inputs",
	{"internal/tools/testworld/notificationfixture", "internal/platform/db"}:                         "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/notificationfixture", "internal/platform/webhook"}:                    "integration fixtures use webhook delivery results",
	{"internal/tools/testworld/identityfixture", "internal/domain/identity"}:                         "integration fixtures exercise the identity service",
	{"internal/tools/testworld/identityfixture", "internal/platform/db"}:                             "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/openplatformfixture", "internal/domain/openplatform"}:                 "integration fixtures exercise the OpenPlatform service",
	{"internal/tools/testworld/openplatformfixture", "internal/platform/db"}:                         "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/openplatformfixture", "internal/platform/webhook"}:                    "integration fixtures share webhook delivery result types",
	{"internal/tools/testworld/searchfixture", "internal/domain/search"}:                             "integration fixtures exercise the search write service",
	{"internal/tools/testworld/searchfixture", "internal/app/query/search"}:                          "integration fixtures exercise the search query service",
	{"internal/tools/testworld/searchfixture", "internal/contracts/searchcontract"}:                  "integration fixtures expose the search document writer",
	{"internal/tools/testworld/searchfixture", "internal/platform/db"}:                               "integration fixtures use the search transaction manager",
	{"internal/tools/testworld/searchfixture", "internal/kernel/authz"}:                              "integration fixtures construct search query subjects",
	{"internal/tools/testworld/panoramafixture", "internal/app/query/panorama"}:                      "integration fixtures exercise the panorama query service",
	{"internal/tools/testworld/panoramafixture", "internal/platform/db"}:                             "integration fixtures use the panorama transaction manager",
	{"internal/tools/testworld/panoramafixture", "internal/kernel/authz"}:                            "integration fixtures construct panorama query subjects",
	{"internal/tools/testworld/metricsfixture", "internal/app/query/metrics"}:                        "integration fixtures exercise the metrics query service",
	{"internal/tools/testworld/metricsfixture", "internal/platform/db"}:                              "integration fixtures use the metrics transaction manager",
	{"internal/tools/testworld/metricsfixture", "internal/kernel/authz"}:                             "integration fixtures construct metrics query callers",
	{"internal/tools/testworld/metricsfixture", "internal/contracts/notificationcontract"}:           "integration fixtures share metric chart reference types",
	{"internal/tools/testworld/planningfixture", "internal/domain/planning"}:                         "integration fixtures exercise the planning service",
	{"internal/tools/testworld/planningfixture", "internal/domain/automation"}:                       "planning fixtures attach the automation plan-date writer",
	{"internal/tools/testworld/planningfixture", "internal/app/command/planschedule"}:                "planning fixtures use the production schedule coordinator",
	{"internal/tools/testworld/planningfixture", "internal/contracts/planningcontract"}:              "integration fixtures share planning transaction contracts",
	{"internal/tools/testworld/planningfixture", "internal/contracts/workitemcontract"}:              "integration fixtures wire work-item transactional pipelines into planning",
	{"internal/tools/testworld/planningfixture", "internal/kernel/configmodel"}:                      "integration fixtures share task template and plan configuration models",
	{"internal/tools/testworld/planningfixture", "internal/platform/db"}:                             "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/planningfixture", "internal/kernel/authz"}:                            "integration fixtures construct planning subjects",
	{"internal/tools/testworld/reviewfixture", "internal/domain/review"}:                             "integration fixtures exercise the review service",
	{"internal/tools/testworld/reviewfixture", "internal/app/command/reviewaction"}:                  "integration fixtures exercise the review write transaction orchestration",
	{"internal/tools/testworld/reviewfixture", "internal/contracts/reviewcontract"}:                  "integration fixtures share review transaction contracts",
	{"internal/tools/testworld/reviewfixture", "internal/platform/db"}:                               "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/reviewfixture", "internal/kernel/authz"}:                              "integration fixtures construct review subjects",
	{"internal/tools/testworld/workitemqueryfixture", "internal/app/query/workitem"}:                 "integration fixtures exercise the work-item query service",
	{"internal/tools/testworld/workitemqueryfixture", "internal/app/query/views"}:                    "integration fixtures share query caller and filter types",
	{"internal/tools/testworld/workitemqueryfixture", "internal/platform/db"}:                        "integration fixtures use the work-item query transaction manager",
	{"internal/tools/testworld/workitemqueryfixture", "internal/kernel/authz"}:                       "integration fixtures construct work-item query subjects",
	{"internal/tools/testworld/workitemfixture", "internal/domain/workitem"}:                         "integration fixtures exercise the work-item domain service",
	{"internal/tools/testworld/workitemfixture", "internal/domain/automation"}:                       "work-item fixtures attach the automation record-date writer",
	{"internal/tools/testworld/workitemfixture", "internal/domain/planning"}:                         "work-item fixtures attach the planning node-start writer",
	{"internal/tools/testworld/workitemfixture", "internal/app/command/workitemcreate"}:              "work-item fixtures use the production creation coordinator",
	{"internal/tools/testworld/workitemfixture", "internal/app/command/nodecomplete"}:                "node-intent fixtures run the production worker coordinator",
	{"internal/tools/testworld/workitemfixture", "internal/domain/search"}:                           "integration fixtures attach search comment index writers",
	{"internal/tools/testworld/workitemfixture", "internal/contracts/workitemcontract"}:              "integration fixtures share work-item transaction contracts",
	{"internal/tools/testworld/workitemfixture", "internal/kernel/configmodel"}:                      "integration fixtures share project definition role default models",
	{"internal/tools/testworld/workitemfixture", "internal/contracts/searchcontract"}:                "integration fixtures share search writer contracts",
	{"internal/tools/testworld/workitemfixture", "internal/platform/db"}:                             "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/workitemfixture", "internal/kernel/authz"}:                            "integration fixtures construct work-item subjects",
	{"internal/tools/testworld/viewsfixture", "internal/domain/views"}:                               "integration fixtures exercise the views domain service",
	{"internal/tools/testworld/viewsfixture", "internal/domain/definition"}:                          "integration fixtures attach Definition space audit writers",
	{"internal/tools/testworld/viewsfixture", "internal/domain/search"}:                              "integration fixtures attach search catalog title writers",
	{"internal/tools/testworld/viewsfixture", "internal/contracts/viewscontract"}:                    "integration fixtures share views transaction contracts",
	{"internal/tools/testworld/viewsfixture", "internal/contracts/definitioncontract"}:               "integration fixtures share space audit contracts",
	{"internal/tools/testworld/viewsfixture", "internal/platform/db"}:                                "integration fixtures use the domain transaction manager",
	{"internal/tools/testworld/viewsfixture", "internal/kernel/authz"}:                               "integration fixtures construct views subjects",
	{"cmd/permission-docs", "internal/api"}:                                                          "permission docs enumerate current routes",
	{"cmd/archmap", "internal/tools/archmap"}:                                                        "architecture inventory entry point",
	{"internal/tools/archguard", "internal/tools/archmap"}:                                           "architecture gate reuses the SQL parser",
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
	switch {
	case packageBelow(path, testSupportPath):
		return packagePolicy{role: testSupportPackage, sql: SQLUnmanaged}, true
	case packageBelow(path, "internal/tools"), path == "cmd/archmap", path == "cmd/permission-docs":
		return packagePolicy{role: buildToolPackage, sql: SQLUnmanaged}, true
	case packageBelow(path, "internal/platform"):
		return packagePolicy{layer: 1, sql: SQLOwned, owner: "platform"}, true
	case path == "internal/kernel/events":
		return packagePolicy{layer: 2, sql: SQLOwned, owner: "eventkit"}, true
	case path == "internal/kernel/authzread":
		return packagePolicy{layer: 2, sql: SQLReadOnly}, true
	case path == "api", packageBelow(path, "internal/kernel"), packageBelow(path, "internal/contracts"):
		return packagePolicy{layer: 2, sql: SQLForbidden}, true
	case strings.HasPrefix(path, "internal/domain/"):
		owner, _, _ := strings.Cut(strings.TrimPrefix(path, "internal/domain/"), "/")
		return packagePolicy{layer: 3, sql: SQLOwned, owner: owner}, true
	case packageBelow(path, "internal/app/command"):
		return packagePolicy{layer: 4, sql: SQLForbidden}, true
	case packageBelow(path, "internal/app/query"):
		return packagePolicy{layer: 4, sql: SQLReadOnly}, true
	case path == httpAdapterRoot, path == "cmd/ones":
		// The existing composition roots still execute SQL before wiring is split out.
		return packagePolicy{layer: 5, sql: SQLUnmanaged}, true
	case packageBelow(path, httpAdapterRoot), packageBelow(path, "internal/wiring"):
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
		// The two registered benchmark composition edges predate the tools split.
		if _, allowed := sameLayerEdges[pair]; allowed {
			return ""
		}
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
