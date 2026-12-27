// Package cli parses and runs operator commands for the server executable.
package cli

import (
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

type invocation struct {
	name           string
	args           []string
	role           conf.Role
	reindexProject string
	recovery       int64
	confirmedOID   uint32
}

func parseCommand(args []string) (invocation, error) {
	command := "serve"
	if len(args) != 0 {
		command = args[0]
	}
	usage := operatorInputError("usage: ones [serve|run-workflow-jobs|run-file-jobs|run-media-jobs|file-lifecycle|relay-events|relay-messages|project-events|rebuild-event-projection|inspect-event-pipeline|deliver-events|run-automation|migrate [--recover=VERSION [--confirm-index-oid=OID]]|seed-demo|search-reindex [--project=ID]|bench-seed --scale=S|M|M10|L|SQ6 --seed=N|bench-run [--tenant=SLUG] --scenarios=... --duration=...|bench-write [--tenant=SLUG] --duration=60s|bench-fast --seed=42|create-tenant SLUG NAME (--owner-email EMAIL|--owner-login LOGIN) --owner-name NAME|issue-password-setup (--email EMAIL|--phone PHONE|--tenant TENANT --member MEMBER)|create-platform-admin EMAIL NAME|set-account-contact USER_ID (--email EMAIL|--phone PHONE)|disable-sso-required TENANT|import-holidays REGION YEAR FILE_PATH]")
	var reindexProject string
	var recovery int64
	var confirmedOID uint32
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "file-lifecycle", "relay-events", "relay-messages", "project-events", "rebuild-event-projection", "inspect-event-pipeline", "deliver-events", "run-automation", "seed-demo":
		if len(args) > 1 {
			return invocation{}, usage
		}
	case "migrate":
		if len(args) >= 2 {
			value, ok := strings.CutPrefix(args[1], "--recover=")
			version, err := strconv.ParseUint(value, 10, 16)
			if !ok || err != nil || version == 0 || version > 9999 {
				return invocation{}, usage
			}
			recovery = int64(version)
		}
		if len(args) == 3 {
			value, ok := strings.CutPrefix(args[2], "--confirm-index-oid=")
			oid, err := strconv.ParseUint(value, 10, 32)
			if !ok || err != nil || oid == 0 {
				return invocation{}, usage
			}
			confirmedOID = uint32(oid)
		} else if len(args) > 3 {
			return invocation{}, usage
		}
	case "bench-seed", "bench-run", "bench-write", "bench-fast":
	case "search-reindex":
		if len(args) == 2 {
			var ok bool
			reindexProject, ok = strings.CutPrefix(args[1], "--project=")
			if !ok || reindexProject == "" {
				return invocation{}, usage
			}
		} else if len(args) != 1 {
			return invocation{}, usage
		}
	case "create-platform-admin":
		if len(args) != 3 {
			return invocation{}, usage
		}
	case "issue-password-setup":
		personal := len(args) == 3 && (args[1] == "--email" || args[1] == "--phone")
		managed := len(args) == 5 && args[1] == "--tenant" && args[3] == "--member"
		if !personal && !managed {
			return invocation{}, usage
		}
	case "set-account-contact":
		if len(args) != 4 || (args[2] != "--email" && args[2] != "--phone") {
			return invocation{}, usage
		}
		if _, err := uuid.Parse(args[1]); err != nil {
			return invocation{}, usage
		}
	case "import-holidays":
		if len(args) != 4 {
			return invocation{}, usage
		}
	case "create-tenant":
		if len(args) != 7 || (args[3] != "--owner-email" && args[3] != "--owner-login") || args[5] != "--owner-name" {
			return invocation{}, usage
		}
	case "disable-sso-required":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			return invocation{}, usage
		}
	default:
		return invocation{}, usage
	}

	role, ok := conf.RoleForCommand(command)
	if !ok {
		return invocation{}, usage
	}
	return invocation{name: command, args: args, role: role, reindexProject: reindexProject, recovery: recovery, confirmedOID: confirmedOID}, nil
}
