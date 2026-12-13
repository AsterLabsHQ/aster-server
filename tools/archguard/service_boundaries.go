package archguard

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	yaml "gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

const serviceRegistryPath = "docs/arch/service-boundaries.yaml"
const retiring = "retiring"

type serviceBoundaries struct {
	Version    int                     `yaml:"version"`
	Services   map[string]serviceEntry `yaml:"services"`
	Candidates map[string]string       `yaml:"candidates"`
	Domains    map[string]string       `yaml:"domains"`
	Tables     map[string]string       `yaml:"tables"`
	Jobs       map[string]string       `yaml:"jobs"`
	JobWriters map[string]string       `yaml:"job_writers"`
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
	return b, nil
}

func (b serviceBoundaries) checkEntries(module string, packages []listedPackage) error {
	mains := make(map[string]bool)
	for _, pkg := range packages {
		if pkg.Name == "main" {
			path := strings.TrimPrefix(pkg.ImportPath, module+"/")
			mains[path] = true
			if policy, _ := classifyPackage(path); policy.layer == "backend" && b.Services[strings.TrimPrefix(path, "cmd/")].Status != "deployed" {
				return fmt.Errorf("unregistered deployed service entry %s", path)
			}
		}
	}
	for name, service := range b.Services {
		path := "cmd/" + name
		if name == "" || name == archmap.PerServiceInfra || name == retiring || strings.Contains(name, "/") {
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
	for name, service := range b.JobWriters {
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
		if override == retiring {
			override = archmap.PerServiceInfra
		}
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

// WriteServiceCoupling uses the same production build and SQL policy as CheckArchitecture.
func WriteServiceCoupling(ctx context.Context, root string, output io.Writer) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	b, err := readServiceBoundaries(root)
	if err != nil {
		return err
	}
	inventory, err := archmap.InspectSQLInventory(root)
	if err != nil {
		return err
	}
	tables, err := b.tableServices(inventory.Tables)
	if err != nil {
		return fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	module, packages, err := listPackages(ctx, root)
	if err != nil {
		return err
	}
	if err := b.checkEntries(module, packages); err != nil {
		return fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	if err := checkServiceJobs(ctx, root, module, packages, b.Jobs); err != nil {
		return fmt.Errorf("%s: %w", serviceRegistryPath, err)
	}
	managed, err := checkPackageDependencies(module, packages)
	if err != nil {
		return err
	}
	reads, err := serviceReads(ctx, root, module, managed, inventory)
	if err != nil {
		return err
	}
	report := archmap.ServiceCoupling{Version: 1}
	report.AddForeignKeys(inventory.ForeignKeys, tables)
	report.AddDatabaseObjects(inventory, tables)
	for path, targets := range reads {
		service := b.dataService(path)
		if service == "" && len(targets) > 0 {
			return fmt.Errorf("missing SQL reader classification for %s", path)
		}
		report.AddReads(path, service, targets, tables)
	}
	report.BinaryDependencies = b.binaryDependencies(module, packages)
	report.TransactionCollaborators, err = b.transactionCollaborators(ctx, root, module, packages)
	if err != nil {
		return err
	}
	return report.Write(output)
}

// Query adapters follow their domain. Shared readers have their own labels and
// never count as another service's data packages in the binary inventory.
func (b serviceBoundaries) dataService(path string) string {
	sub, ok := strings.CutPrefix(path, "internal/data/")
	if !ok {
		return ""
	}
	domain, _, _ := strings.Cut(strings.TrimPrefix(sub, "query/"), "/")
	switch domain {
	case "metrics", "panorama", "schedule":
		return b.Domains["views"]
	case "importsession", "nodecomplete":
		return b.Domains["workitem"]
	case "files", "filestore", "media":
		return b.Tables["file_objects"]
	case "webhook":
		return b.Domains["openplatform"]
	case "authzread", "authzsql", "backlog":
		return domain
	case "db", "jobs", "outbox", "schema":
		return archmap.PerServiceInfra
	}
	return b.Domains[domain]
}

func (b serviceBoundaries) binaryDependencies(module string, packages []listedPackage) map[string]map[string][]string {
	imports := make(map[string][]string)
	for _, pkg := range packages {
		imports[pkg.ImportPath] = pkg.Imports
	}
	result := make(map[string]map[string][]string)
	for name, service := range b.Services {
		if service.Status != "deployed" {
			continue
		}
		deps := make(map[string][]string)
		seen := make(map[string]bool)
		var visit func(string)
		visit = func(path string) {
			if seen[path] {
				return
			}
			seen[path] = true
			local := strings.TrimPrefix(path, module+"/")
			target := b.dataService(local)
			if _, ok := b.Services[target]; ok && name != target {
				deps[target] = append(deps[target], local)
			}
			for _, dep := range imports[path] {
				if _, ok := imports[dep]; ok {
					visit(dep)
				}
			}
		}
		visit(module + "/" + service.Entry)
		result[service.Entry] = deps
	}
	return result
}
