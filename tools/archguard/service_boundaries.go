package archguard

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	yaml "gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

const serviceRegistryPath = "docs/arch/service-boundaries.yaml"
const sampleManifestPath = sampleFixture + "/manifest.yaml"
const assemblyPrefix = "internal/data/assembly/"
const sharedAssembly = "shared_assembly"

type serviceBoundaries struct {
	sample           sampleManifest
	DBLockColumns    map[string]string                 `yaml:"db_lock_columns"`
	DBExceptionTasks map[string]archmap.ExceptionTasks `yaml:"db_exception_tasks"`
	Version          int                               `yaml:"version"`
	Services         map[string]serviceEntry           `yaml:"services"`
	SharedAssemblies map[string][]string               `yaml:"shared_assemblies"`
	Assemblies       map[string]string                 `yaml:"assemblies"`
	Candidates       map[string]string                 `yaml:"candidates"`
	Domains          map[string]string                 `yaml:"domains"`
	Tables           map[string]string                 `yaml:"tables"`
	Jobs             map[string]string                 `yaml:"jobs"`
	JobKinds         map[string][]string               `yaml:"job_kinds"`
	JobWriters       map[string]string                 `yaml:"job_writers"`
}

// The sample is a test executable. Its jobs must never become production
// service registrations or affect the generated dependency and grant reports.
type sampleManifest struct {
	Version int               `yaml:"version"`
	Entry   string            `yaml:"entry"`
	Jobs    map[string]string `yaml:"jobs"`
}

type serviceEntry struct {
	Status    string `yaml:"status"`
	Entry     string `yaml:"entry"`
	SplitFrom string `yaml:"split_from"`
}

func readServiceBoundaries(root string) (serviceBoundaries, error) {
	var b serviceBoundaries
	file, err := os.Open(filepath.Join(root, serviceRegistryPath))
	if err != nil {
		return b, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&b); err != nil {
		return b, fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	if decoder.Decode(new(any)) != io.EOF || b.Version != 1 {
		return b, fmt.Errorf("%s: expected one version 1 document", serviceRegistryPath)
	}
	sampleFile, err := os.Open(filepath.Join(root, sampleManifestPath))
	if os.IsNotExist(err) {
		return b, nil // checkEntries rejects an executable without its manifest.
	}
	if err != nil {
		return b, err
	}
	defer sampleFile.Close()
	decoder = yaml.NewDecoder(sampleFile)
	decoder.KnownFields(true)
	if err := decoder.Decode(&b.sample); err != nil {
		return b, fmt.Errorf("%s: %w", sampleManifestPath, err)
	}
	if decoder.Decode(new(any)) != io.EOF || b.sample.Version != 1 || b.sample.Entry != sampleEntry ||
		len(b.sample.Jobs) != 1 || b.sample.Jobs["sample_noop"] != "sample" {
		return b, fmt.Errorf("%s: expected one version 1 document with entry %s and jobs {sample_noop: sample}", sampleManifestPath, sampleEntry)
	}
	return b, nil
}

// EmbedFiles are relative to the importing package. Index them by module path
// so that an ancestor embedding a subtree cannot hide a second copy.
func embedOwners(module string, packages []listedPackage) map[string][]string {
	owners := make(map[string][]string)
	for _, pkg := range packages {
		dir := path.Clean(strings.TrimPrefix(pkg.ImportPath+"/", module+"/"))
		for _, file := range pkg.EmbedFiles {
			name := path.Join(dir, filepath.ToSlash(file))
			owners[name] = append(owners[name], dir)
		}
	}
	return owners
}

// go list omits directories without Go files, including SQL-only migration
// baselines. Start from disk and require each baseline in its own production package.
func (b serviceBoundaries) checkSchemaDirectories(root, module string, packages []listedPackage) error {
	base := filepath.Join(root, archmap.ActiveSchemaPath)
	baselines := make(map[string][]string)
	err := filepath.WalkDir(base, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil || filename == base {
			return err
		}
		rel, err := filepath.Rel(base, filename)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		top, rest, nested := strings.Cut(rel, "/")
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("unexpected link in schema tree: %s", rel)
		}
		if top == "template" {
			if !nested && entry.IsDir() {
				return nil
			}
			if entry.Type().IsRegular() && archmap.ActiveSchemaPath+"/"+rel == archmap.InfraTemplateSQL {
				return nil
			}
			return fmt.Errorf("unregistered schema template %s", rel)
		}
		if entry.IsDir() {
			if !nested && top != "migrations" {
				_, err := b.dataService(archmap.ActiveSchemaPath + "/" + top)
				return err
			}
			if nested && (rest != "migrations" || top == "migrate" || top == "migrations") {
				return fmt.Errorf("unexpected schema directory %s", rel)
			}
			baselines[archmap.ActiveSchemaPath+"/"+rel] = nil
			return nil
		}
		dir := archmap.ActiveSchemaPath + "/" + path.Dir(rel)
		if _, ok := baselines[dir]; !ok {
			if !strings.EqualFold(filepath.Ext(rel), ".sql") || rel == "demo.sql" || rel == "runtime_status.sql" || rel == "service_grants.sql" {
				return nil
			}
			return fmt.Errorf("unregistered SQL asset %s/%s", archmap.ActiveSchemaPath, rel)
		}
		if !entry.Type().IsRegular() || entry.Name() != path.Base(archmap.ActiveBaselineSQL) {
			return fmt.Errorf("%s: expected only %s", dir, path.Base(archmap.ActiveBaselineSQL))
		}
		baselines[dir] = append(baselines[dir], entry.Name())
		return nil
	})
	if err != nil {
		return err
	}
	embedded := make(map[string][]string)
	for file, owners := range embedOwners(module, packages) {
		if strings.HasPrefix(file, archmap.ActiveSchemaPath+"/template/") {
			return fmt.Errorf("%s: copy the template into service migrations before embedding it, got %v", file, owners)
		}
		dir := path.Dir(file)
		if _, ok := baselines[dir]; !ok {
			continue
		}
		if len(owners) != 1 || owners[0] != path.Dir(dir) {
			return fmt.Errorf("%s: only %s may go:embed this migration, got %v", file, path.Dir(dir), owners)
		}
		embedded[dir] = append(embedded[dir], path.Base(file))
	}
	for _, pkg := range packages {
		dir := strings.TrimPrefix(pkg.ImportPath, module+"/") + "/migrations"
		disk, ok := baselines[dir]
		if !ok {
			continue
		}
		slices.Sort(embedded[dir]) // WalkDir already visits files in lexical order.
		if len(disk) != 1 || !slices.Equal(embedded[dir], disk) {
			return fmt.Errorf("%s: go:embed files %v differ from baseline %v", dir, embedded[dir], disk)
		}
		delete(baselines, dir)
	}
	for dir := range baselines {
		return fmt.Errorf("%s: missing Go package to embed migrations", dir)
	}
	return nil
}

func (b serviceBoundaries) checkEntries(module string, packages []listedPackage) error {
	if _, exists := b.Services["sample"]; exists {
		return fmt.Errorf("test service sample belongs only in %s", sampleManifestPath)
	}
	if _, exists := b.Jobs["sample_noop"]; exists {
		return fmt.Errorf("test job sample_noop belongs only in %s", sampleManifestPath)
	}
	mains := make(map[string]bool)
	assemblies := make(map[string]bool)
	for _, pkg := range packages {
		path := strings.TrimPrefix(pkg.ImportPath, module+"/")
		if policy, _ := classifyPackage(path); policy.layer == sampleLayer {
			if b.sample.Entry == "" || (pkg.Name == "main") != (path == b.sample.Entry) {
				return fmt.Errorf("%s: expected executable %s registered in %s", path, sampleEntry, sampleManifestPath)
			}
		}
		// Validate even unreachable packages and adapters without SQL.
		if _, err := b.dataService(path); err != nil {
			return err
		}
		if strings.HasPrefix(path, assemblyPrefix) {
			assemblies[path] = true
		}
		if pkg.Name == "main" {
			mains[path] = true
			if policy, _ := classifyPackage(path); policy.layer == "backend" && b.Services[strings.TrimPrefix(path, "cmd/")].Status != "deployed" {
				return fmt.Errorf("unregistered deployed service entry %s", path)
			}
		}
	}
	if b.sample.Entry != "" && !mains[b.sample.Entry] {
		return fmt.Errorf("%s: missing executable %s", sampleManifestPath, b.sample.Entry)
	}
	for path, service := range b.Assemblies {
		if path != assemblyPrefix+service || b.Services[service].Status != "deployed" {
			return fmt.Errorf("assembly %s requires a matching deployed service, got %q", path, service)
		}
		if !assemblies[path] {
			return fmt.Errorf("missing registered assembly package %s", path)
		}
	}
	// Shared providers have multiple entry points. Check their exact production
	// consumers separately, including dependencies through other assemblies.
	if len(b.SharedAssemblies) != 0 {
		actual := make(map[string][]string)
		b.walkBinaries(module, packages, func(entry, path, target string) {
			if target == sharedAssembly {
				actual[entry] = append(actual[entry], path)
			}
		})
		for path, consumers := range b.SharedAssemblies {
			_, reserved := b.Services[strings.TrimPrefix(path, assemblyPrefix)]
			if reserved || !assemblies[path] || b.Assemblies[path] != "" || len(consumers) < 2 {
				return fmt.Errorf("shared assembly %s requires a separate package and at least two deployed consumers", path)
			}
			for i, name := range consumers {
				if b.Services[name].Status != "deployed" || slices.Contains(consumers[:i], name) {
					return fmt.Errorf("invalid shared assembly consumer %q for %s", name, path)
				}
			}
			for name, service := range b.Services {
				entry := service.Entry
				if service.Status == "deployed" && slices.Contains(actual[entry], path) != slices.Contains(consumers, name) {
					return fmt.Errorf("shared assembly %s consumer mismatch for %s", path, entry)
				}
			}
		}
	}
	owns := make(map[string]bool)
	for _, entries := range []map[string]string{b.Domains, b.Tables, b.Jobs} {
		for _, service := range entries {
			owns[service] = true
		}
	}
	for name, service := range b.Services {
		path := "cmd/" + name
		if name == "" || name == archmap.PerServiceInfra || name == sharedAssembly || strings.Contains(name, "/") {
			return fmt.Errorf("invalid service name %q", name)
		}
		switch service.Status {
		case "deployed":
			if service.Entry != path || !mains[path] || service.SplitFrom != "" {
				return fmt.Errorf("deployed service %s requires executable entry %s and no split_from", name, path)
			}
		case "planned":
			if service.Entry != "" || mains[path] || b.Services[service.SplitFrom].Status != "deployed" {
				return fmt.Errorf("planned service %s requires a deployed split_from and no entry %s", name, path)
			}
			if !owns[name] {
				return fmt.Errorf("planned service %s must own a domain, table or job", name)
			}
		default:
			return fmt.Errorf("invalid status for service %s", name)
		}
	}
	for name, service := range b.Candidates {
		if _, exists := b.Services[name]; exists || service == "" || b.Domains[name] != service {
			return fmt.Errorf("candidate %s must remain with its domain's target service", name)
		}
	}
	for name, service := range b.Jobs {
		if _, ok := b.Services[service]; !ok {
			return fmt.Errorf("job %s names unknown service %q", name, service)
		}
	}
	classified := make(map[string]string)
	for kind, names := range b.JobKinds {
		if kind != "backlog" && kind != "periodic" && kind != "execution" {
			return fmt.Errorf("job_kinds names unknown kind %q", kind)
		}
		for _, name := range names {
			if _, ok := b.Jobs[name]; !ok {
				return fmt.Errorf("job_kinds names unregistered job %q", name)
			}
			if other := classified[name]; other != "" {
				return fmt.Errorf("job %q classified twice in job_kinds (%s, %s)", name, other, kind)
			}
			classified[name] = kind
		}
	}
	for name := range b.Jobs {
		if classified[name] == "" {
			return fmt.Errorf("job %q missing from job_kinds", name)
		}
	}
	for name, service := range b.JobWriters {
		scheduler, ok := b.Jobs[name]
		if !ok {
			return fmt.Errorf("job_writers names unregistered job %q", name)
		}
		if scheduler == service {
			return fmt.Errorf("job %s writer must differ from scheduler %s", name, scheduler)
		}
		if _, ok := b.Services[service]; !ok {
			return fmt.Errorf("job %s names unknown writer service %q", name, service)
		}
	}
	return nil
}

func (b serviceBoundaries) tableServices(tables []archmap.SQLTable) (map[string]string, error) {
	owners := make(map[string]string)
	domains := make(map[string]bool)
	for _, table := range tables {
		domains[table.Owner] = true
		target, byDomain := b.Domains[table.Owner]
		override, byTable := b.Tables[table.Name]
		// A domain-owned table may become local infrastructure (e.g. receipts).
		// Keep rejecting competing business owners.
		if byDomain && byTable && override != archmap.PerServiceInfra {
			return nil, fmt.Errorf("table %s registered both individually and through domain %s", table.Name, table.Owner)
		}
		if byTable {
			target = override
		}
		if _, ok := b.Services[target]; !ok && !(byTable && target == archmap.PerServiceInfra) {
			return nil, fmt.Errorf("table %s (owner %s) has no registered target service: %q", table.Name, table.Owner, target)
		}
		owners[table.Name] = target
	}
	for domain := range b.Domains {
		if !domains[domain] || domain == "platform" || domain == "eventkit" {
			return nil, fmt.Errorf("unknown or individually mapped domain %s in domains", domain)
		}
	}
	for table := range b.Tables {
		if _, ok := owners[table]; !ok {
			return nil, fmt.Errorf("unknown application table %s in tables", table)
		}
	}
	return owners, nil
}

// Use the same build target for the import graph and all three typed scans.
// CheckArchitecture continues to use the caller's target.
var serviceTarget = []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}

func loadProduction(ctx context.Context, root string, listed []listedPackage) ([]*packages.Package, error) {
	imports := make([]string, 0, len(listed))
	for _, pkg := range listed {
		imports = append(imports, pkg.ImportPath)
	}
	return loadTypedPackages(ctx, root, imports, serviceTarget)
}

// WriteServiceCoupling generates the target-service inventory for the working tree.
func WriteServiceCoupling(ctx context.Context, root string, output io.Writer, grants *archmap.GrantReports) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	b, err := readServiceBoundaries(root)
	if err != nil {
		return err
	}
	module, packages, err := listPackagesFor(ctx, root, serviceTarget)
	if err != nil {
		return err
	}
	if err := b.checkSchemaDirectories(root, module, packages); err != nil {
		return err
	}
	inventory, err := archmap.InspectSQLInventory(root)
	if err != nil {
		return err
	}
	if err := checkOwnership(inventory, indexSQLRegistry(inventory)); err != nil {
		return err
	}
	tables, err := b.tableServices(inventory.Tables)
	if err != nil {
		return fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	if err := b.checkEntries(module, packages); err != nil {
		return fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	managed, err := checkPackageDependencies(module, packages)
	if err != nil {
		return err
	}
	loaded, err := loadProduction(ctx, root, packages)
	if err != nil {
		return err
	}
	if err := checkServiceJobs(root, module, loaded, b.Jobs, b.sample.Jobs); err != nil {
		return fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	effects := make(sqlSites)
	reads, err := scanServiceSQL(root, module, managed, loaded, inventory, effects.record)
	if err != nil {
		return err
	}
	report := archmap.ServiceCoupling{Version: 1}
	report.AddForeignKeys(inventory.ForeignKeys, tables)
	report.AddDatabaseObjects(inventory, tables)
	for path, targets := range reads {
		service, err := b.dataService(path)
		if err != nil {
			return err
		}
		if service == "" && len(targets) > 0 {
			return fmt.Errorf("missing SQL reader classification for %s", path)
		}
		report.AddReads(path, service, targets, tables)
	}
	report.BinaryDependencies = b.binaryDependencies(module, packages)
	report.TransactionCollaborators, err = b.transactionCollaborators(module, packages, loaded)
	if err != nil {
		return err
	}
	if err := report.Write(output); err != nil {
		return err
	}
	return b.writeGrants(module, loaded, inventory, tables, effects, grants)
}

// Query adapters follow their domain. Shared readers have their own labels and
// never count as another service's data packages in the binary inventory.
func (b serviceBoundaries) dataService(path string) (string, error) {
	sub, ok := strings.CutPrefix(path, "internal/data/")
	if !ok {
		return "", nil
	}
	if name, ok := strings.CutPrefix(sub, "schema/"); ok {
		if name == "migrate" || name == "sample" && b.sample.Entry != "" {
			return archmap.PerServiceInfra, nil
		}
		if _, registered := b.Services[name]; registered {
			return name, nil
		}
		return "", fmt.Errorf("unregistered service schema %s: see docs/arch/architecture-guard.md for service registration", path)
	}
	if strings.HasPrefix(path, assemblyPrefix) {
		if _, shared := b.SharedAssemblies[path]; shared {
			return sharedAssembly, nil
		}
		if service := b.Assemblies[path]; service != "" {
			return service, nil
		}
		return "", fmt.Errorf("unregistered assembly %s: see docs/arch/architecture-guard.md for service registration", path)
	}
	domain := sub
	switch sub {
	case "query/metrics", "query/panorama", "query/schedule":
		domain = "views"
	case "query/backlog", "query/backlog/queues":
		return "backlog", nil
	case "crossspace/snapshot":
		domain = "crossspace"
	case "tx/configmodel", "importsession", "nodecomplete":
		// configmodel's four contracts write work items for definition.
		domain = "workitem"
	case "tx/agent", "tx/automation", "tx/crossspace", "tx/definition", "tx/importexport", "tx/notification",
		"tx/planning", "tx/review", "tx/search", "tx/views", "tx/workitem":
		domain = strings.TrimPrefix(sub, "tx/")
	case "files", "filestore", "media":
		if service := b.Tables["file_objects"]; service != "" {
			return service, nil
		}
		return "", fmt.Errorf("missing file_objects owner for %s", path)
	case "webhook":
		domain = "openplatform"
	case "authzread", "authzsql":
		return sub, nil
	case "db", "jobs", "outbox", "schema", "eventbus", "filtersql", "kafkaevents", "projectevents", "searchtext", "statussql":
		return archmap.PerServiceInfra, nil
	default:
		domain = strings.TrimPrefix(sub, "query/")
	}
	if service := b.Domains[domain]; service != "" {
		return service, nil
	}
	return "", fmt.Errorf("unclassified data package %s: see docs/arch/architecture-guard.md for service registration", path)
}

func (b serviceBoundaries) binaryDependencies(module string, packages []listedPackage) map[string]map[string][]string {
	result := make(map[string]map[string][]string)
	b.walkBinaries(module, packages, func(entry, path, target string) {
		if result[entry] == nil {
			result[entry] = make(map[string][]string)
		}
		if _, ok := b.Services[target]; ok && entry != "cmd/"+target && !strings.HasPrefix(path, "internal/data/tx/") {
			result[entry][target] = append(result[entry][target], path)
		}
	})
	return result
}

func (b serviceBoundaries) walkBinaries(module string, packages []listedPackage, record func(entry, path, target string)) {
	imports := make(map[string][]string)
	for _, pkg := range packages {
		imports[pkg.ImportPath] = pkg.Imports
	}

	for _, service := range b.Services {
		if service.Status != "deployed" {
			continue
		}

		seen := make(map[string]bool)
		var visit func(string)
		visit = func(path string) {
			if seen[path] {
				return
			}
			seen[path] = true
			local := strings.TrimPrefix(path, module+"/")
			// checkEntries already validated all packages. Transaction contracts
			// are classified for assembly, but aren't data implementations.
			target, _ := b.dataService(local)
			record(service.Entry, local, target)
			for _, dep := range imports[path] {
				if _, ok := imports[dep]; ok {
					visit(dep)
				}
			}
		}
		visit(module + "/" + service.Entry)
	}
}
