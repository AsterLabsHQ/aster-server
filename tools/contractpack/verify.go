package contractpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type baseline struct {
	openapi     []byte
	permissions []string
	catalog     catalog
}

// Verify checks a pulled artifact against its embedded manifest. The caller
// separately verifies the OCI digest and provenance, which cover manifest.json.
func Verify(dir string) error {
	_, err := load(dir)
	return err
}

func load(dir string) (baseline, error) {
	var base baseline
	entries, err := os.ReadDir(dir)
	if err != nil {
		return base, err
	}
	if len(entries) != len(payloads)+1 {
		return base, errors.New("expected exactly five artifact files")
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return base, fmt.Errorf("%s is not a regular file", entry.Name())
		}
	}
	var m manifest
	var diff report
	targets := map[string]any{
		"manifest.json": &m, "permissions.json": &base.permissions,
		"events.json": &base.catalog, "diff.json": &diff,
	}
	for _, name := range append([]string{"manifest.json"}, payloads...) {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return base, err
		}
		if name != "manifest.json" && fmt.Sprintf("%x", sha256.Sum256(raw)) != m.Files[name] {
			return base, fmt.Errorf("%s: SHA-256 mismatch", name)
		}
		if name == "openapi.yaml" {
			if len(raw) == 0 {
				return base, errors.New("empty openapi.yaml")
			}
			base.openapi = raw
			continue
		}
		// A typed round trip also rejects missing, duplicate and unexpected keys.
		target := targets[name]
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(target); err != nil {
			return base, fmt.Errorf("%s: %w", name, err)
		}
		if name == "events.json" {
			if err := base.catalog.normalizeSchemas(); err != nil {
				return base, err
			}
		}
		if expected, err := canonical(target); err != nil || !bytes.Equal(raw, expected) {
			return base, fmt.Errorf("%s: noncanonical JSON or invalid fields", name)
		}
	}
	if err := m.validate(); err != nil {
		return base, err
	}
	if m.EventVersion != base.catalog.Version {
		return base, errors.New("eventVersion differs from events.json")
	}
	if err := diff.validate(m.PreviousDigest); err != nil {
		return base, err
	}
	return base, validateCatalog(base.permissions, base.catalog.Events)
}
