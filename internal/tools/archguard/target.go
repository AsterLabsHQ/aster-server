package archguard

import (
	"path"
	"slices"
	"strings"
)

// The target policy is exercised on isolated modules until V1. Never fall back
// to classifyPackage: doing so would silently retain a legacy layer's grants.
type targetPackage struct {
	role, owner, name string
	sql               targetSQL
}

type targetSQL string

const (
	noExecution    targetSQL = ""
	readSQL        targetSQL = "read"
	lockSQL        targetSQL = "locking read"
	ownedSQL       targetSQL = "owner writes"
	transactionSQL targetSQL = "transaction control"
	maintenanceSQL targetSQL = "registered maintenance"
)

var targetModules = []string{
	"agent", "automation", "crossspace", "definition", "events", "identity",
	"importexport", "metrics", "notification", "openplatform", "panorama",
	"planning", "review", "search", "views", "workitem",
}

// classifyTarget accepts module-relative import paths. The owner identifies
// a business boundary even when the role has no permission to write tables.
func classifyTarget(source string) (targetPackage, bool) {
	if source != path.Clean(source) || strings.Contains(source, "\\") {
		return targetPackage{}, false
	}
	switch source {
	case "api":
		return targetPackage{role: "artifact"}, true
	case "cmd/ones":
		return targetPackage{role: "startup", name: "main"}, true
	case "cmd/bench", "cmd/archmap", "cmd/permission-docs":
		return targetPackage{role: "tool", name: "main"}, true
	case "internal/api", "internal/wiring", "internal/ops/backlog",
		"internal/access/scope", "internal/access/predicate", "internal/access/read", "internal/access/lock":
		p := targetPackage{role: strings.TrimPrefix(source, "internal/")}
		switch p.role {
		case "access/read", "ops/backlog":
			p.sql = readSQL
		case "access/lock":
			p.sql = lockSQL
		}
		return p, true
	}
	tree, rest, ok := strings.Cut(strings.TrimPrefix(source, "internal/"), "/")
	if !ok || !strings.HasPrefix(source, "internal/") {
		return targetPackage{}, false
	}
	switch tree {
	case "modules":
		owner, subpath, _ := strings.Cut(rest, "/")
		role, topic, nested := strings.Cut(subpath, "/")
		if !slices.Contains(targetModules, owner) || strings.Contains(topic, "/") ||
			nested && role != "app" && role != "domain" && role != "http" {
			break
		}
		p := targetPackage{role: role, owner: owner, name: owner + role}
		switch role {
		case "contract", "app", "domain", "http":
		case "query":
			p.sql = readSQL
		case "store":
			if owner == "panorama" || owner == "metrics" {
				return targetPackage{}, false
			}
			p.sql = ownedSQL
		default:
			return targetPackage{}, false
		}
		return p, true
	case "flows":
		return targetPackage{role: "flow"}, !strings.Contains(rest, "/")
	case "tools":
		if !allowedTool(source) {
			return targetPackage{}, false
		}
		if packageBelow(source, testSupportPath) {
			return targetPackage{role: "fixture"}, true
		}
		return targetPackage{role: "tool"}, true
	case "kernel":
		return targetPackage{role: "kernel"}, true
	case "platform":
		p := targetPackage{role: "platform", owner: "platform"}
		switch rest {
		case "db":
			p.sql = transactionSQL
		case "schema":
			p.sql = maintenanceSQL
		case "files", "jobs", "media":
			p.sql = ownedSQL
		}
		return p, true
	}
	return targetPackage{}, false
}

// Each allowed contract import is a distinct pair. Permission to use a
// contract never grants access to another implementation of that module.
func targetAllows(pair packagePair, kind string, contracts map[packagePair]string) bool {
	from, ok := classifyTarget(pair.source)
	to, known := classifyTarget(pair.target)
	if !ok || !known {
		return false
	}
	if kind == externalTestImport {
		return pair.source == pair.target || to.role == "fixture" || from.role == "wiring"
	}
	if to.role == "fixture" {
		return kind == internalTestImport || from.role == "fixture"
	}
	if from.role == "fixture" || from.role == "tool" {
		return true
	}
	if to.role == "tool" || to.role == "startup" {
		return false
	}
	sameDomain := to.role == "domain" && from.owner == to.owner
	port := to.role == "contract" && (from.owner == to.owner || contracts[pair] != "")
	value := to.role == "kernel"
	access := strings.HasPrefix(to.role, "access/")
	technical := to.role == "platform" && to.sql != maintenanceSQL && to.sql != ownedSQL
	switch from.role {
	case "platform":
		return to.role == "platform" && sameLayerEdges[pair] != ""
	case "kernel", "contract":
		return value
	case "access/scope", "access/predicate", "access/read", "access/lock":
		order := []string{"access/scope", "access/predicate", "access/read", "access/lock"}
		return value || technical || access && slices.Index(order, to.role) < slices.Index(order, from.role)
	case "domain":
		return sameDomain || value
	case "app":
		return sameDomain || port || value || access || technical
	case "store":
		return sameDomain || value || access || technical
	case "ops/backlog", "query":
		return sameDomain || port || value || access && to.role != "access/lock" || pair.target == "internal/platform/db"
	case "flow":
		return port || value || access || pair.target == "internal/platform/db"
	case "http":
		return to.role == "api" || port || value || sameDomain || to.role == "app" && from.owner == to.owner
	case "api":
		return to.role == "artifact" || value || technical
	case "wiring":
		return to.role != "wiring"
	case "startup":
		return to.role == "wiring" || pair.target == "internal/platform/config"
	}
	return false
}
