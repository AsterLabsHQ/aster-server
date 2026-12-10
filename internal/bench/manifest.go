package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/openplatform"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/workitemkit"
)

func deterministicBenchToken(prefix, label string) string {
	sum := sha256.Sum256([]byte("ones-bench-token:" + label))
	return prefix + base64.RawURLEncoding.EncodeToString(sum[:])
}

var (
	// Deterministic HTTP tokens seeded for benchmark HTTP control scenarios (valid 32-byte opaque credentials).
	BenchAdminToken            = deterministicBenchToken(identity.MemberAccessTokenPrefix, "admin")
	BenchRestrictedMemberToken = deterministicBenchToken(identity.MemberAccessTokenPrefix, "restricted-member")
	BenchAppAccessToken        = deterministicBenchToken(openplatform.ApplicationTokenPrefix, "app")
)

// Manifest holds the discovered identities and target IDs inside a seeded benchmark database.
type Manifest struct {
	ScaleName            string
	Seed                 int64
	TenantID             string
	TenantSlug           string
	Admin                workitemkit.Actor
	RestrictedMember     workitemkit.Actor
	App                  workitemkit.Actor
	SpaceIDs             []string
	ProjectIDs           []string
	LargestProjectID     string
	PlanRootRecordID     string
	DetailRecordID       string
	PanoramaViewID       string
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

// LoadManifest inspects a seeded benchmark database and returns the deterministic benchmark targets.
func LoadManifest(ctx context.Context, db *sql.DB) (Manifest, error) {
	var m Manifest
	if err := db.QueryRowContext(ctx, `SELECT id, slug FROM tenants ORDER BY id LIMIT 1`).Scan(&m.TenantID, &m.TenantSlug); err != nil {
		return Manifest{}, fmt.Errorf("load bench tenant: %w", err)
	}
	// Slug format: bench-<scale>-s<seed>
	parts := strings.Split(m.TenantSlug, "-")
	if len(parts) >= 3 && parts[0] == "bench" {
		m.ScaleName = strings.ToUpper(parts[1])
		if seedText, ok := strings.CutPrefix(parts[2], "s"); ok {
			if parsed, err := strconv.ParseInt(seedText, 10, 64); err == nil {
				m.Seed = parsed
			}
		}
	}

	// Members: deterministic order by id (mem-00000 = admin, mem-00001 = restricted member).
	rows, err := db.QueryContext(ctx, `SELECT id FROM tenant_members WHERE tenant_id = $1 ORDER BY id`, m.TenantID)
	if err != nil {
		return Manifest{}, fmt.Errorf("load bench members: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.MemberIDs = append(m.MemberIDs, id)
	}
	rows.Close()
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
	m.Admin = workitemkit.Actor{Subject: admin}
	m.RestrictedMember = workitemkit.Actor{Subject: restricted}

	platform := openplatform.NewService(platformdb.NewTxManager(db))
	bearer, err := platform.ResolveApplicationToken(ctx, BenchAppAccessToken)
	if err != nil {
		return Manifest{}, fmt.Errorf("resolve bench application token: %w", err)
	}
	m.App = workitemkit.Actor{Subject: bearer.Subject(), Bearer: bearer}
	if m.App.TenantID() != m.TenantID {
		return Manifest{}, fmt.Errorf("bench application token belongs to another tenant")
	}

	// Spaces
	rows, err = db.QueryContext(ctx, `SELECT id FROM spaces WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY id`, m.TenantID)
	if err != nil {
		return Manifest{}, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.SpaceIDs = append(m.SpaceIDs, id)
	}
	rows.Close()

	// Projects
	rows, err = db.QueryContext(ctx, `SELECT id FROM projects WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY id`, m.TenantID)
	if err != nil {
		return Manifest{}, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.ProjectIDs = append(m.ProjectIDs, id)
	}
	rows.Close()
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
	if err := db.QueryRowContext(ctx, `SELECT id FROM panorama_views
		WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY id LIMIT 1`, m.TenantID).Scan(&m.PanoramaViewID); err != nil {
		return Manifest{}, fmt.Errorf("load panorama view: %w", err)
	}
	rows, err = db.QueryContext(ctx, `SELECT id::text FROM metric_charts
		WHERE tenant_id = $1 AND owner_kind = 'panorama_view' AND panorama_view_id = $2 AND deleted_at IS NULL
		ORDER BY name COLLATE "C", id`, m.TenantID, m.PanoramaViewID)
	if err != nil {
		return Manifest{}, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.PanoramaChartIDs = append(m.PanoramaChartIDs, id)
	}
	rows.Close()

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
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.ProjectViewChartIDs = append(m.ProjectViewChartIDs, id)
	}
	rows.Close()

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
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.MetricBoardChartIDs = append(m.MetricBoardChartIDs, id)
	}
	rows.Close()

	// Automation-enabled projects
	rows, err = db.QueryContext(ctx, `SELECT DISTINCT project_id FROM automation_rules
		WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY project_id`, m.TenantID)
	if err != nil {
		return Manifest{}, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Manifest{}, err
		}
		m.AutomationProjectIDs = append(m.AutomationProjectIDs, id)
	}
	rows.Close()

	return m, nil
}
