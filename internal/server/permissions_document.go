package server

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

//go:generate go run -mod=readonly ../../cmd/permission-docs -out ../../api/permissions.md
func AuthorizationDocument() string {
	var result strings.Builder
	result.WriteString("# Authorization catalog\n\n")
	result.WriteString("Generated from the backend catalogs with `go generate ./internal/server`.\n\n")
	result.WriteString("HTTP credentials control entry to the handler. Domain policies control which objects, fields and operations are available. ")
	result.WriteString("The permission points below describe decisions at the domain boundary. Equal HTTP credentials do not imply equal object access.\n\n")
	result.WriteString("## Permission points\n\n")
	result.WriteString("| Resource | Action | Parent | Subjects | Installation scope | Default policy | Lifecycle | Denial | Preview, apply and replay |\n")
	result.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	points := authz.Permissions()
	slices.SortFunc(points, func(a, b authz.Permission) int { return cmp.Compare(a.ID(), b.ID()) })
	for _, point := range points {
		writePermissionRow(&result, point.Resource, point.Action, point.Parent,
			strings.Join(point.Subjects.Names(), ", "), point.InstallationScopeLabel(), point.Policy,
			point.Lifecycle, string(point.Denial), point.Execution)
	}

	result.WriteString("\n## HTTP entries\n\n")
	result.WriteString("Only entries marked `member-token (human or agent)` accept agent member tokens. Other `member-token` entries require a human. ")
	result.WriteString("Agent reads still require normal resource permissions. Runtime credentials are accepted only on the HTTPS runtime control routes. ")
	result.WriteString("Run credentials allow HTTPS POST to the matching run's questions endpoint and to `/open/v1/agent-runtime/v1/mcp`. Each tool requires a live delegation and the configured tool grant. Both participants' permissions apply.\n\n")
	result.WriteString("| Method | Path | Entry class | Allowed credentials | Installation scope alternatives |\n")
	result.WriteString("| --- | --- | --- | --- | --- |\n")
	entries := AuthorizationHTTPEntries()
	slices.SortFunc(entries, func(a, b routeauth.HTTPEntry) int {
		if path := cmp.Compare(a.Path, b.Path); path != 0 {
			return path
		}
		return cmp.Compare(a.Method, b.Method)
	})
	for _, entry := range entries {
		var alternatives []string
		for _, scopes := range entry.ApplicationScopes {
			scope := "none"
			if len(scopes) != 0 {
				scope = strings.Join(scopes, " + ")
			}
			alternatives = append(alternatives, scope)
		}
		credentials := entry.Credentials.Names()
		if agentTokenRead(entry) {
			if i := slices.Index(credentials, "member-token"); i >= 0 {
				credentials[i] = "member-token (human or agent)"
			}
		}
		writePermissionRow(&result, entry.Method, "`"+entry.Path+"`", entry.Credentials.Class(),
			strings.Join(credentials, ", "), strings.Join(alternatives, " or "))
	}

	result.WriteString("\n## Workers and operators\n\n")
	result.WriteString("| Command | Entry class | Trust boundary |\n")
	result.WriteString("| --- | --- | --- |\n")
	processes := authz.ProcessEntries()
	slices.SortFunc(processes, func(a, b authz.ProcessEntry) int { return cmp.Compare(a.Name, b.Name) })
	for _, entry := range processes {
		writePermissionRow(&result, "`ones "+entry.Name+"`", entry.Class, entry.Boundary)
	}

	result.WriteString("\n### Workflow tasks\n\n")
	result.WriteString("`ones run-workflow-jobs` and `ones serve` with inline workflow jobs enabled use the same launcher.\n\n")
	result.WriteString("| Worker | Trust boundary |\n")
	result.WriteString("| --- | --- |\n")
	workers := authz.WorkflowWorkerEntries()
	slices.SortFunc(workers, func(a, b authz.WorkflowWorkerEntry) int { return cmp.Compare(a.Method, b.Method) })
	for _, entry := range workers {
		writePermissionRow(&result, "`"+entry.Method+"`", entry.Boundary)
	}
	return result.String()
}

func writePermissionRow(result *strings.Builder, cells ...string) {
	result.WriteString("|")
	for _, cell := range cells {
		if cell == "" {
			cell = "—"
		}
		fmt.Fprintf(result, " %s |", strings.ReplaceAll(cell, "|", "\\|"))
	}
	result.WriteByte('\n')
}
