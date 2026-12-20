package schema

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

// The status view exposes applied migrations in version order. Its floor also
// covers in-flight contracts, which must never count towards the applied prefix.
type migration struct {
	Version  int64  `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

type runtimeStatus struct {
	Baseline        string         `json:"baseline_checksum"`
	Migrations      []migration    `json:"migrations"`
	Minimum         *int64         `json:"min_compatible_version"`
	PrivilegesReady bool           `json:"privileges_ready"`
	Checksum        string         `json:"role_grants_checksum"`
	GrantsVersion   *int64         `json:"grants_version"`
	GrantsMinimum   *int64         `json:"min_compatible_grants_version"`
	Active          []runtimeGrant `json:"active_grants"`
}

func (s runtimeStatus) checkSchema(known []migration) error {
	if s.Migrations == nil && s.Minimum == nil {
		// B2 exposes a digest only for a single, correctly named baseline.
		if len(known) == 1 && s.Baseline == known[0].Checksum &&
			s.GrantsVersion == nil && s.GrantsMinimum == nil {
			return nil
		}
		return RuntimeSchemaBehind
	}
	if s.Minimum != nil && *s.Minimum > int64(len(known)) {
		return RuntimeSchemaUpgradeRequired
	}
	if s.Minimum == nil || *s.Minimum < 0 || len(s.Migrations) < len(known) {
		return RuntimeSchemaBehind
	}
	for i, want := range known {
		if s.Migrations[i] != want {
			return RuntimeSchemaBehind
		}
	}
	return nil
}

// B2 service manifests are version 1. The shared policy is implicit in the
// frozen baseline, so its v1 identity is the baseline digest. Compare only the
// active manifest; desired may have advanced before this role is provisioned.
func (s runtimeStatus) checkGrants(role string) error {
	versions := currentGrantVersions()
	if versions == nil {
		return RuntimeSchemaBehind
	}
	return s.checkGrantRelease(role, versions[grantKey(role)], serviceGrantsSQL)
}

func (s runtimeStatus) checkGrantRelease(role string, binary grantVersion, manifest string) error {
	shared := sharedRuntime(role)
	if shared && s.Migrations == nil {
		return nil
	}
	if s.Checksum == "" {
		return RuntimeSchemaBehind
	}
	// Until a binary registers a new role its version is zero. Only
	// min=0 permits that binary to rely on active and the real ACL alone.
	want, binaryVersion := binary.Checksum, binary.Version
	if s.Migrations == nil {
		if binaryVersion == 0 || s.Checksum != want {
			return RuntimeSchemaBehind
		}
		return nil
	}
	if err := s.checkGrantVersions(binaryVersion); err != nil {
		return err
	}
	same := *s.GrantsVersion == binaryVersion
	if same && s.Checksum != want {
		return RuntimeSchemaBehind
	}
	if !shared && binaryVersion != 0 && !s.coversGrants(manifestGrants(manifest, role), want, same) {
		return RuntimeSchemaBehind
	}
	return nil
}

func (s runtimeStatus) checkGrantVersions(binaryVersion int64) error {
	if s.GrantsVersion == nil || *s.GrantsVersion < 1 || *s.GrantsVersion < binaryVersion ||
		s.GrantsMinimum == nil || *s.GrantsMinimum < 0 || *s.GrantsMinimum > *s.GrantsVersion {
		return RuntimeSchemaBehind
	}
	if *s.GrantsMinimum > binaryVersion {
		return RuntimeSchemaUpgradeRequired
	}
	return nil
}

type runtimeGrant struct {
	Object      string `json:"object"`
	Permissions string `json:"permissions"`
	LockColumn  string `json:"lock_column"`
}

// Read only the fixed VALUES rows emitted in object-name order by
// archmap.WriteServiceGrants. Check their digest before using them as a
// minimum, so a format change cannot silently drop a required grant.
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

func (s runtimeStatus) coversGrants(required []runtimeGrant, checksum string, same bool) bool {
	if grantChecksum(required) != checksum || same && len(s.Active) != len(required) {
		return false
	}
	active := make(map[string]runtimeGrant, len(s.Active))
	for _, g := range s.Active {
		if _, duplicate := active[g.Object]; duplicate {
			return false
		}
		active[g.Object] = g
	}
	for _, want := range required {
		got, ok := active[want.Object]
		if !ok || (same && got != want) || (!same && !got.covers(want)) {
			return false
		}
	}
	return true
}

func (g runtimeGrant) covers(want runtimeGrant) bool {
	// Only table modes compose. The ACL projection compares routine and
	// sequence permissions as whole tokens.
	if want.Permissions == "x" || want.Permissions == "USAGE" {
		return g.Permissions == want.Permissions
	}
	// Table UPDATE covers lock reads even if archmap no longer emits l.
	tableUpdate := strings.ContainsRune(g.Permissions, 'u')
	for _, mode := range want.Permissions {
		if mode == 'l' && tableUpdate {
			continue
		}
		if !strings.ContainsRune(g.Permissions, mode) {
			return false
		}
	}
	if tableUpdate {
		return g.LockColumn == ""
	}
	return want.LockColumn == "" || g.LockColumn == want.LockColumn
}
