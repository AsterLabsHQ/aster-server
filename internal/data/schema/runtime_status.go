package schema

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

type runtimeStatus struct {
	BaselineName     string         `json:"baseline_name"`
	BaselineChecksum string         `json:"baseline_checksum"`
	PrivilegesReady  bool           `json:"privileges_ready"`
	Checksum         string         `json:"role_grants_checksum"`
	Grants           []runtimeGrant `json:"grants"`
}

func (s runtimeStatus) checkSchema(checksum string) error {
	if s.BaselineName != migrate.Name || checksum == "" || s.BaselineChecksum != checksum {
		return RuntimeSchemaMismatch
	}
	return nil
}

// Verify the rows independently of both the SQL manifest's advertised
// checksum and the checksum recorded when this login was provisioned.
func (s runtimeStatus) checkGrants(role string) error {
	want, err := serviceChecksum(serviceGrantsSQL, role)
	if err != nil {
		return err
	}
	expected := embeddedGrants(role)
	if len(expected) == 0 || s.Checksum != want || grantChecksum(expected) != want || !slices.Equal(s.Grants, expected) {
		return RuntimeGrantMismatch
	}
	return nil
}

type runtimeGrant struct {
	Object      string `json:"object"`
	Permissions string `json:"permissions"`
	LockColumn  string `json:"lock_column"`
}

// Read only the fixed VALUES rows emitted in object-name order by
// archmap.WriteServiceGrants. Keep the lock column in the digest.
var grantRow = regexp.MustCompile(`^    \('([^']+)', '((?:[^']|'')+)', '(?:[^']|'')*', '([^']+)', '(?:[^']|'')*', (?:NULL|'([^']+)')\),?\r?$`)

func embeddedGrants(role string) []runtimeGrant {
	return manifestGrants(serviceGrantsSQL, role)
}

func manifestGrants(manifest, role string) []runtimeGrant {
	var grants []runtimeGrant
	for line := range strings.SplitSeq(manifest, "\n") {
		if row := grantRow.FindStringSubmatch(line); row != nil && row[1] == role {
			grants = append(grants, runtimeGrant{strings.ReplaceAll(row[2], "''", "'"), row[3], row[4]})
		}
	}
	return grants
}

func grantChecksum(grants []runtimeGrant) string {
	digest := sha256.New()
	for _, g := range grants {
		fmt.Fprintf(digest, "%s\x00%s\x00", g.Object, g.Permissions)
		if g.LockColumn != "" {
			fmt.Fprintf(digest, "%s\x00", g.LockColumn)
		}
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}
