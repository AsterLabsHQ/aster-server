// Package contractpack writes and verifies the five layers of a contract artifact.
package contractpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const repository = "AsterLabsHQ/aster-server"

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	payloads      = []string{"openapi.yaml", "permissions.json", "events.json", "diff.json"}
)

// Options identifies the source checkout, output directory and optional master baseline.
type Options struct {
	Root, Out, Commit, CommittedAt         string
	Previous, PreviousDigest, OASDiff      string
	GoVersion, ORASVersion, OASDiffVersion string
}

// Event is the public subset of a subscription event descriptor.
type Event struct {
	Name          string         `json:"name"`
	SchemaVersion int            `json:"schemaVersion"`
	RequiredScope string         `json:"requiredScope"`
	DataSchema    map[string]any `json:"dataSchema"`
}

type catalog struct {
	Version int     `json:"version"`
	Events  []Event `json:"events"`
}

func (c catalog) normalizeSchemas() error {
	for _, e := range c.Events {
		if err := normalizeSchema(e.DataSchema); err != nil {
			return fmt.Errorf("event %q: %w", e.Name, err)
		}
	}
	return nil
}

// Only sort required and type arrays on schema nodes, not properties
// that happen to have those names.
func normalizeSchema(schema map[string]any) error {
	for _, key := range []string{"required", "type"} {
		value, exists := schema[key]
		if !exists {
			continue
		}
		fields, ok := value.([]any)
		if !ok {
			if key == "type" {
				continue
			}
			return errors.New("required must be an array")
		}
		names := make([]string, len(fields))
		for i, field := range fields {
			name, ok := field.(string)
			if !ok {
				return fmt.Errorf("%s must contain only strings", key)
			}
			names[i] = name
		}
		slices.Sort(names)
		if key == "type" {
			schema[key] = names
		} else if len(names) == 0 {
			delete(schema, key)
		} else {
			schema[key] = slices.Compact(names)
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	for _, value := range properties {
		if child, ok := value.(map[string]any); ok {
			if err := normalizeSchema(child); err != nil {
				return err
			}
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		return normalizeSchema(items)
	}
	return nil
}

type manifest struct {
	SchemaVersion  int               `json:"schemaVersion"`
	Repository     string            `json:"repository"`
	Commit         string            `json:"commit"`
	CommittedAt    string            `json:"committedAt"`
	EventVersion   int               `json:"eventVersion"`
	Files          map[string]string `json:"files"`
	PreviousDigest *string           `json:"previousDigest"`
	Tools          map[string]string `json:"tools"`
}

// Convert structs as well as nested objects to maps so encoding/json sorts
// every key. Keep schema numbers intact, including integers larger than 2^53.
func canonical(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object any
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(object); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (m manifest) validate() error {
	if m.SchemaVersion != 1 || m.Repository != repository || m.EventVersion <= 0 {
		return errors.New("invalid contract metadata")
	}
	if m.PreviousDigest == nil && m.EventVersion != 1 {
		return errors.New("first artifact must have eventVersion 1")
	}
	if !commitPattern.MatchString(m.Commit) || m.Tools["contractpack"] != m.Commit {
		return errors.New("invalid commit or contractpack revision")
	}
	if t, err := time.Parse(time.RFC3339, m.CommittedAt); err != nil || !strings.HasSuffix(m.CommittedAt, "Z") || t.Year() < 1 {
		return errors.New("committedAt must be an RFC 3339 UTC timestamp")
	}
	if m.PreviousDigest != nil && !digestPattern.MatchString(*m.PreviousDigest) {
		return errors.New("invalid previousDigest")
	}
	if len(m.Tools) != 4 || len(m.Files) != len(payloads) {
		return errors.New("invalid tools or files inventory")
	}
	for _, tool := range []string{"go", "oasdiff", "oras"} {
		if v := m.Tools[tool]; !utf8.ValidString(v) || strings.TrimSpace(v) == "" {
			return fmt.Errorf("invalid %s version", tool)
		}
	}
	return nil
}

func validateCatalog(permissions []string, events []Event) error {
	if len(permissions) == 0 || events == nil {
		return errors.New("missing permission or event catalog")
	}
	for i, id := range permissions {
		if !utf8.ValidString(id) || strings.TrimSpace(id) == "" || (i > 0 && id <= permissions[i-1]) {
			return fmt.Errorf("invalid, duplicate or unsorted permission %q", id)
		}
	}
	for i, e := range events {
		if !utf8.ValidString(e.Name) || strings.TrimSpace(e.Name) == "" || (i > 0 && e.Name <= events[i-1].Name) ||
			e.SchemaVersion < 1 || !utf8.ValidString(e.RequiredScope) || strings.TrimSpace(e.RequiredScope) == "" || e.DataSchema == nil {
			return fmt.Errorf("invalid, duplicate or unsorted event %q", e.Name)
		}
	}
	return nil
}

// Pack creates a new artifact in an empty directory. The previous digest is
// the OCI manifest digest resolved by the caller, not a hash of manifest.json.
func Pack(opts Options, permissions []string, events []Event) error {
	t, err := time.Parse(time.RFC3339, opts.CommittedAt)
	if err != nil {
		return fmt.Errorf("committedAt: %w", err)
	}
	if opts.Root == "" || opts.Out == "" {
		return errors.New("root and output directories are required")
	}
	if opts.Previous == "" && (opts.PreviousDigest != "" || opts.OASDiff != "") {
		return errors.New("previousDigest and oasdiff input require a previous artifact")
	}
	m := manifest{
		SchemaVersion: 1, Repository: repository, Commit: opts.Commit,
		CommittedAt: t.UTC().Format(time.RFC3339Nano),
		Tools:       map[string]string{"contractpack": opts.Commit, "go": opts.GoVersion, "oras": opts.ORASVersion, "oasdiff": opts.OASDiffVersion},
		Files:       make(map[string]string),
	}
	if opts.Previous != "" {
		m.PreviousDigest = &opts.PreviousDigest
	}
	permissions = slices.Clone(permissions)
	slices.Sort(permissions)
	permissions = slices.Compact(permissions)
	events = slices.Clone(events)
	slices.SortFunc(events, func(a, b Event) int { return strings.Compare(a.Name, b.Name) })
	if err := validateCatalog(permissions, events); err != nil {
		return err
	}
	// Work on a private copy with the same JSON value types as the baseline.
	raw, err := json.Marshal(events)
	if err != nil {
		return fmt.Errorf("events.json: %w", err)
	}
	c := catalog{Version: 1}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&c.Events); err != nil {
		return err
	}
	if err := c.normalizeSchemas(); err != nil {
		return err
	}
	openapi, err := os.ReadFile(filepath.Join(opts.Root, "api", "openapi.yaml"))
	if err != nil {
		return err
	}
	if len(openapi) == 0 {
		return errors.New("empty openapi.yaml")
	}
	diff := report{SchemaVersion: 1, Base: m.PreviousDigest, Breaking: []Change{}, Changes: []Change{}}
	if opts.Previous != "" {
		base, err := load(opts.Previous)
		if err != nil {
			return fmt.Errorf("previous artifact: %w", err)
		}
		if !bytes.Equal(openapi, base.openapi) {
			if opts.OASDiff == "" {
				return errors.New("OpenAPI changed without an oasdiff report")
			}
			if err := diff.compareClosedResponses(base.openapi, openapi); err != nil {
				return err
			}
		}
		if opts.OASDiff != "" {
			changes, breaking, err := readHTTP(opts.OASDiff)
			if err != nil {
				return err
			}
			diff.Changes = append(diff.Changes, changes...)
			diff.Breaking = append(diff.Breaking, breaking...)
		}
		c.Version = base.catalog.Version
		if !reflect.DeepEqual(c.Events, base.catalog.Events) {
			c.Version++
		}
		diff.compareCatalogs(base, permissions, c.Events)
		slices.SortFunc(diff.Changes, compareChange)
		slices.SortFunc(diff.Breaking, compareChange)
	}
	m.EventVersion = c.Version
	files := map[string][]byte{"openapi.yaml": openapi}
	for name, v := range map[string]any{"permissions.json": permissions, "events.json": c, "diff.json": diff} {
		files[name], err = canonical(v)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, raw := range files {
		m.Files[name] = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	if err := m.validate(); err != nil {
		return err
	}
	files["manifest.json"], err = canonical(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(opts.Out, 0o755); err != nil {
		return err
	}
	if entries, err := os.ReadDir(opts.Out); err != nil {
		return err
	} else if len(entries) != 0 {
		return errors.New("output directory must be empty")
	}
	for _, name := range append(slices.Clone(payloads), "manifest.json") {
		if err := os.WriteFile(filepath.Join(opts.Out, name), files[name], 0o644); err != nil {
			return err
		}
	}
	return nil
}
