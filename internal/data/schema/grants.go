package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
)

type grantVersion struct {
	Version  int64  `json:"version"`
	Minimum  int64  `json:"minimum"`
	Checksum string `json:"checksum"`
}

func grantKey(role string) string {
	if sharedRuntime(role) {
		return "aster_runtime"
	}
	return role
}

// Register the first release at v1/min=0. Bump a role independently of the
// migration head, raising its floor only for incompatible revocations.
func currentGrantVersions() map[string]grantVersion {
	digests, err := serviceDigests(serviceGrantsSQL)
	if err != nil {
		return nil
	}
	versions := map[string]grantVersion{"aster_runtime": {1, 0, baselineChecksum}}
	for role, digest := range digests {
		versions[role] = grantVersion{1, 0, digest}
	}
	return versions
}

var grantName = regexp.MustCompile(`^aster_[a-z0-9_]+$`)
var digestHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

type grantJSON string

// CREATE VIEW cannot bind parameters. Only validated identifiers, numbers
// and hex digests go inside the fixed dollar-quoted JSON literal.
func grantPayload(versions map[string]grantVersion) (grantJSON, error) {
	if len(versions) == 0 {
		return "", RuntimeSchemaBehind
	}
	for role, v := range versions {
		if !grantName.MatchString(role) || !digestHex.MatchString(v.Checksum) || v.Version < 1 || v.Minimum < 0 || v.Minimum > v.Version || v.Version == 1 && v.Minimum != 0 {
			return "", fmt.Errorf("invalid grant release for %q", role)
		}
	}
	encoded, err := json.Marshal(versions)
	return grantJSON(encoded), err
}

func (v grantVersion) accepts(installed grantVersion) bool {
	return installed.Version >= 1 && installed.Minimum >= 0 && installed.Minimum <= installed.Version &&
		v.Minimum >= installed.Minimum && (v.Version > installed.Version || v == installed)
}

// Check both sources separately: desired may be ahead of active, and an
// unprovisioned login may not exist in pg_roles or active yet.
func checkInstalled(ctx context.Context, tx *sql.Tx, versions map[string]grantVersion) error {
	rows, err := tx.QueryContext(ctx, `SELECT role_name, grants_version, min_compatible_grants_version, role_grants_checksum
        FROM runtime_service_grants_desired
        UNION
        SELECT role_name, grants_version, min_compatible_grants_version, role_grants_checksum
        FROM runtime_active_grants`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var role string
		var installed grantVersion
		if err := rows.Scan(&role, &installed.Version, &installed.Minimum, &installed.Checksum); err != nil {
			return err
		}
		if !versions[grantKey(role)].accepts(installed) {
			return fmt.Errorf("%w: installed grants for %s at v%d", RuntimeSchemaBehind, role, installed.Version)
		}
	}
	return rows.Err()
}
