package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
)

func deterministicBenchToken(prefix, label string) string {
	sum := sha256.Sum256([]byte("ones-bench-token:" + label))
	return prefix + base64.RawURLEncoding.EncodeToString(sum[:])
}

// Derive opaque benchmark credentials from the same tenant key used for
// addressing. Project and member IDs intentionally repeat across tenants.
func (m Manifest) AdminToken() string {
	return deterministicBenchToken(identitybiz.MemberAccessTokenPrefix, m.TenantID+":admin")
}

func (m Manifest) RestrictedMemberToken() string {
	return deterministicBenchToken(identitybiz.MemberAccessTokenPrefix, m.TenantID+":restricted-member")
}

func (m Manifest) AppToken() string {
	return deterministicBenchToken(openplatformbiz.ApplicationTokenPrefix, m.TenantID+":app")
}

// Manifest holds the discovered identities and target IDs inside a seeded benchmark database.
type Manifest struct {
	ScaleName            string
	Seed                 int64
	TenantID             string
	TenantSlug           string
	Admin                workitemmodel.Actor
	RestrictedMember     workitemmodel.Actor
	App                  workitemmodel.Actor
	SpaceIDs             []string
	ProjectIDs           []string
	LargestProjectID     string
	PlanRootRecordID     string
	DetailRecordID       string
	PanoramaViewID       string
	PanoramaSourceCount  int
	PanoramaChartIDs     []string
	ProjectViewID        string
	ProjectViewChartIDs  []string
	TreeViewID           string
	TreeWideParentID     string
	ScheduleViewID       string
	MetricBoardID        string
	MetricBoardChartIDs  []string
	AutomationProjectIDs []string
	MemberIDs            []string
}

// LoadManifest resolves one organization. A shared fixture requires an
// explicit slug because project and member IDs are tenant-local.
func LoadManifest(ctx context.Context, db *sql.DB, slug string) (Manifest, error) {
	tenants, err := benchmarkTenants(ctx, db)
	if err != nil {
		return Manifest{}, err
	}
	if slug == "" && len(tenants) != 1 {
		return Manifest{}, fmt.Errorf("expected one benchmark tenant, found %d; select a tenant with --tenant=SLUG", len(tenants))
	}
	for _, tenant := range tenants {
		if slug == "" || tenant.TenantSlug == slug {
			return loadTenantManifest(ctx, db, tenant)
		}
	}
	return Manifest{}, fmt.Errorf("unknown benchmark tenant %q", slug)
}

// LoadManifests discovers all tenants in seed order, with the hot tenant first.
func LoadManifests(ctx context.Context, db *sql.DB) ([]Manifest, error) {
	manifests, err := benchmarkTenants(ctx, db)
	if err != nil {
		return nil, err
	}
	for i, m := range manifests {
		manifests[i], err = loadTenantManifest(ctx, db, m)
		if err != nil {
			return nil, fmt.Errorf("load benchmark tenant %s: %w", m.TenantSlug, err)
		}
	}
	return manifests, nil
}

func tenantSlug(scale string, seed int64, index, count int) string {
	slug := fmt.Sprintf("bench-%s-s%d", strings.ToLower(scale), seed)
	if count > 1 {
		slug += fmt.Sprintf("-t%02d", index+1)
	}
	return slug
}

func benchmarkTenants(ctx context.Context, db *sql.DB) ([]Manifest, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, slug FROM tenants ORDER BY slug COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	manifests, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (Manifest, error) {
		var m Manifest
		err := row.Scan(&m.TenantID, &m.TenantSlug)
		return m, err
	})
	if err != nil {
		return nil, err
	}
	if len(manifests) == 0 {
		return nil, fmt.Errorf("benchmark database contains no tenants")
	}
	// Slug format: bench-<scale>-s<signed seed>[-t<ordinal>]. Reject
	// interrupted M10 seeds before starting a partial benchmark.
	label, _ := strings.CutPrefix(manifests[0].TenantSlug, "bench-")
	scale, suffix, _ := strings.Cut(label, "-s")
	seedText, _, _ := strings.Cut(suffix, "-t")
	seed, err := strconv.ParseInt(seedText, 10, 64)
	if scale == "" || err != nil {
		return nil, fmt.Errorf("invalid benchmark slug %q", manifests[0].TenantSlug)
	}
	if spec, err := ParseScale(scale); err == nil && len(manifests) != spec.Tenants {
		return nil, fmt.Errorf("benchmark %s requires %d tenants, found %d", spec.Name, spec.Tenants, len(manifests))
	}
	for i := range manifests {
		m := &manifests[i]
		if m.TenantSlug != tenantSlug(scale, seed, i, len(manifests)) {
			return nil, fmt.Errorf("unexpected benchmark tenant %q at position %d", m.TenantSlug, i+1)
		}
		m.ScaleName, m.Seed = strings.ToUpper(scale), seed
	}
	return manifests, nil
}

func scanManifestIDs(rows *sql.Rows) ([]string, error) {
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func loadTenantManifest(ctx context.Context, db *sql.DB, m Manifest) (Manifest, error) {
	// Members: deterministic order by id (mem-00000 = admin, mem-00001 = restricted member).
	rows, err := db.QueryContext(ctx, `SELECT id FROM tenant_members WHERE tenant_id = $1 ORDER BY id`, m.TenantID)
	if err != nil {
		return Manifest{}, fmt.Errorf("load bench members: %w", err)
	}
	if m.MemberIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}
	if len(m.MemberIDs) < 2 {
		return Manifest{}, fmt.Errorf("bench database needs at least 2 members, found %d", len(m.MemberIDs))
	}
	admin, err := authz.NewMemberSubject(m.TenantID, m.MemberIDs[0])
	if err != nil {
		return Manifest{}, fmt.Errorf("identify bench admin: %w", err)
	}
	restricted, err := authz.NewMemberSubject(m.TenantID, m.MemberIDs[1])
	if err != nil {
		return Manifest{}, fmt.Errorf("identify bench member: %w", err)
	}
	m.Admin = workitemmodel.Actor{Subject: admin}
	m.RestrictedMember = workitemmodel.Actor{Subject: restricted}

	platform := openplatform.NewService(platformdb.NewTxManager(db))
	bearer, err := platform.ResolveApplicationToken(ctx, m.AppToken())
	if err != nil {
		return Manifest{}, fmt.Errorf("resolve bench application token: %w", err)
	}
	m.App = workitemmodel.Actor{Subject: bearer.Subject(), Bearer: bearer}
	if m.App.TenantID() != m.TenantID {
		return Manifest{}, fmt.Errorf("bench application token belongs to another tenant")
	}

	// Spaces
	rows, err = db.QueryContext(ctx, `SELECT id FROM spaces WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY id`, m.TenantID)
	if err != nil {
		return Manifest{}, err
	}
	if m.SpaceIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}

	// Projects
	rows, err = db.QueryContext(ctx, `SELECT id FROM projects WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY id`, m.TenantID)
	if err != nil {
		return Manifest{}, err
	}
	if m.ProjectIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}
	if len(m.ProjectIDs) == 0 {
		return Manifest{}, fmt.Errorf("no projects found in bench database")
	}
	m.LargestProjectID = m.ProjectIDs[0]

	// Dedicated Plan Root and Detail Record in LargestProjectID (identified by deterministic title prefix)
	if err := db.QueryRowContext(ctx, `SELECT id::text FROM records
		WHERE tenant_id = $1 AND project_id = $2 AND title = 'Bench Plan Root Requirement'
		ORDER BY id LIMIT 1`, m.TenantID, m.LargestProjectID).Scan(&m.PlanRootRecordID); err != nil {
		return Manifest{}, fmt.Errorf("load plan root record: %w", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id::text FROM records
		WHERE tenant_id = $1 AND project_id = $2 AND title = 'Bench Detail Requirement'
		ORDER BY id LIMIT 1`, m.TenantID, m.LargestProjectID).Scan(&m.DetailRecordID); err != nil {
		return Manifest{}, fmt.Errorf("load detail record: %w", err)
	}

	// Panorama view and charts
	if err := db.QueryRowContext(ctx, `SELECT id, jsonb_array_length(settings->'sources') FROM panorama_views
		WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY id LIMIT 1`, m.TenantID).Scan(&m.PanoramaViewID, &m.PanoramaSourceCount); err != nil {
		return Manifest{}, fmt.Errorf("load panorama view: %w", err)
	}
	rows, err = db.QueryContext(ctx, `SELECT id::text FROM metric_charts
		WHERE tenant_id = $1 AND owner_kind = 'panorama_view' AND panorama_view_id = $2 AND deleted_at IS NULL
		ORDER BY name COLLATE "C", id`, m.TenantID, m.PanoramaViewID)
	if err != nil {
		return Manifest{}, err
	}
	if m.PanoramaChartIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}

	// Project view and charts
	if err := db.QueryRowContext(ctx, `SELECT id FROM project_views
		WHERE tenant_id = $1 AND project_id = $2 AND deleted_at IS NULL AND id = 'bench-project-view'`,
		m.TenantID, m.LargestProjectID).Scan(&m.ProjectViewID); err != nil {
		return Manifest{}, fmt.Errorf("load project view: %w", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT tree.id,schedule.id FROM project_views tree JOIN project_views schedule
		ON (schedule.tenant_id,schedule.project_id)=(tree.tenant_id,tree.project_id)
		WHERE (tree.tenant_id,tree.project_id,tree.id,schedule.id)=($1,$2,$3,$4)
		AND tree.deleted_at IS NULL AND schedule.deleted_at IS NULL`,
		m.TenantID, m.LargestProjectID, benchTreeViewID, benchScheduleViewID).Scan(&m.TreeViewID, &m.ScheduleViewID); err != nil {
		return Manifest{}, fmt.Errorf("load tree and schedule views: %w", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT source_id::text FROM record_links
		WHERE (tenant_id,project_id,relation_id)=($1,$2,$3) AND hierarchy
		GROUP BY source_id ORDER BY count(*) DESC,source_id LIMIT 1`,
		m.TenantID, m.LargestProjectID, benchTreeRelationID).Scan(&m.TreeWideParentID); err != nil {
		return Manifest{}, fmt.Errorf("load wide hierarchy parent: %w", err)
	}
	rows, err = db.QueryContext(ctx, `SELECT id::text FROM metric_charts
		WHERE tenant_id = $1 AND owner_kind = 'project_view' AND project_id = $2 AND project_view_id = $3 AND deleted_at IS NULL
		ORDER BY name COLLATE "C", id`, m.TenantID, m.LargestProjectID, m.ProjectViewID)
	if err != nil {
		return Manifest{}, err
	}
	if m.ProjectViewChartIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}

	// Metric board and 10 charts
	if err := db.QueryRowContext(ctx, `SELECT id::text FROM metric_boards
		WHERE tenant_id = $1 AND project_id = $2 AND deleted_at IS NULL ORDER BY id LIMIT 1`,
		m.TenantID, m.LargestProjectID).Scan(&m.MetricBoardID); err != nil {
		return Manifest{}, fmt.Errorf("load metric board: %w", err)
	}
	rows, err = db.QueryContext(ctx, `SELECT id::text FROM metric_charts
		WHERE tenant_id = $1 AND owner_kind = 'metric_board' AND metric_board_id = $2::uuid AND deleted_at IS NULL
		ORDER BY name COLLATE "C", id`, m.TenantID, m.MetricBoardID)
	if err != nil {
		return Manifest{}, err
	}
	if m.MetricBoardChartIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}

	// Automation-enabled projects
	rows, err = db.QueryContext(ctx, `SELECT DISTINCT project_id FROM automation_rules
		WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY project_id`, m.TenantID)
	if err != nil {
		return Manifest{}, err
	}
	if m.AutomationProjectIDs, err = scanManifestIDs(rows); err != nil {
		return Manifest{}, err
	}

	return m, nil
}
