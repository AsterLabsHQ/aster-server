package schema

// The status view exposes applied migrations in version order. Its floor also
// covers in-flight contracts, which must never count towards the applied prefix.
type migration struct {
	Version  int64  `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

type runtimeStatus struct {
	Baseline        string      `json:"baseline_checksum"`
	Migrations      []migration `json:"migrations"`
	Minimum         *int64      `json:"min_compatible_version"`
	PrivilegesReady bool        `json:"privileges_ready"`
	Checksum        string      `json:"role_grants_checksum"`
	GrantsVersion   *int64      `json:"grants_version"`
	GrantsMinimum   *int64      `json:"min_compatible_grants_version"`
}

func (s runtimeStatus) matchesSchema(known []migration) bool {
	if s.Migrations == nil && s.Minimum == nil {
		// B2 exposes a digest only for a single, correctly named baseline.
		return len(known) == 1 && s.Baseline == known[0].Checksum &&
			s.GrantsVersion == nil && s.GrantsMinimum == nil
	}
	if s.Minimum == nil || *s.Minimum < 0 || *s.Minimum > int64(len(known)) || len(s.Migrations) < len(known) {
		return false
	}
	for i, want := range known {
		if s.Migrations[i] != want {
			return false
		}
	}
	return true
}

// B2 service manifests are version 1. The shared policy is implicit in the
// frozen baseline, so its v1 identity is the baseline digest. Compare only the
// active manifest; desired may have advanced before this role is provisioned.
func (s runtimeStatus) checkGrants(role string) error {
	const binaryGrantsVersion = 1
	if s.Migrations != nil {
		if s.GrantsVersion == nil || s.GrantsMinimum == nil || s.Checksum == "" ||
			*s.GrantsVersion < binaryGrantsVersion || *s.GrantsMinimum < 0 || *s.GrantsMinimum > binaryGrantsVersion {
			return RuntimeSchemaBehind
		}
		if *s.GrantsVersion > binaryGrantsVersion {
			return nil
		}
	} else if sharedRuntime(role) {
		return nil
	}
	want := baselineChecksum
	if !sharedRuntime(role) {
		var err error
		want, err = serviceChecksum(serviceGrantsSQL, role)
		if err != nil {
			return err
		}
	}
	if s.Checksum != want {
		return RuntimeSchemaBehind
	}
	return nil
}
