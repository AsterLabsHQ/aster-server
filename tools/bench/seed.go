package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

const copyBatchLimit = 10_000

// SeedOptions configures the scale benchmark data generator.
type SeedOptions struct {
	Scale Scale
	Seed  int64
	// Reset drops and recreates the public schema and runs schema.Migrate before seeding.
	// Enabled by default for `ones bench-seed`.
	Reset bool
	// Verify runs post-seed business API and permission spot-checks.
	Verify bool
}

// TenantSeedReport identifies one isolated workload and its deterministic data.
type TenantSeedReport struct {
	TenantID   string           `json:"tenantId"`
	TenantSlug string           `json:"tenantSlug"`
	RowCounts  map[string]int64 `json:"rowCounts"`
	Checksum   string           `json:"checksum"`
}

// SeedReport summarizes a completed benchmark seed run across all tenants.
type SeedReport struct {
	Scale              string             `json:"scale"`
	Seed               int64              `json:"seed"`
	Tenants            []TenantSeedReport `json:"tenants"`
	DurationSeconds    float64            `json:"durationSeconds"`
	PhaseSeconds       map[string]float64 `json:"phaseSeconds,omitempty"`
	PeakHeapAllocBytes uint64             `json:"peakHeapAllocBytes"`
	PeakSysBytes       uint64             `json:"peakSysBytes"`
	RowCounts          map[string]int64   `json:"rowCounts"`
	Checksum           string             `json:"checksum"`
	SQ6Fixture         *SQ6FixtureVolumes `json:"sq6Fixture,omitempty"`
	VerificationPassed bool               `json:"verificationPassed"`
}

// Seed populates the dedicated `ones_bench` PostgreSQL database with deterministic scale data.
// It refuses to run against any database whose name is not `ones_bench`.
func Seed(ctx context.Context, dsn string, opts SeedOptions) (SeedReport, error) {
	if err := ValidateDSN(dsn); err != nil {
		return SeedReport{}, err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return SeedReport{}, fmt.Errorf("open benchmark database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)

	if err := db.PingContext(ctx); err != nil {
		return SeedReport{}, fmt.Errorf("ping benchmark database: %w", err)
	}
	if err := VerifyDatabase(ctx, db); err != nil {
		return SeedReport{}, err
	}
	return seedDatabase(ctx, db, opts)
}

type memTracker struct {
	peakHeap uint64
	peakSys  uint64
}

func (m *memTracker) sample() {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	if stats.HeapAlloc > m.peakHeap {
		m.peakHeap = stats.HeapAlloc
	}
	if stats.Sys > m.peakSys {
		m.peakSys = stats.Sys
	}
}

type copyTable struct {
	table string
	cols  []string
	rows  [][]any
}

func newCopyTable(table string, cols ...string) *copyTable {
	return &copyTable{table: table, cols: cols, rows: make([][]any, 0, min(copyBatchLimit, 2048))}
}

func (c *copyTable) add(ctx context.Context, conn *pgx.Conn, vals ...any) error {
	c.rows = append(c.rows, vals)
	if len(c.rows) >= copyBatchLimit {
		return c.flush(ctx, conn)
	}
	return nil
}

// addBuffered appends a row without auto-flushing; callers flush parent and child tables
// together in FK dependency order.
func (c *copyTable) addBuffered(vals ...any) {
	c.rows = append(c.rows, vals)
}

func (c *copyTable) flush(ctx context.Context, conn *pgx.Conn) error {
	if len(c.rows) == 0 {
		return nil
	}
	if _, err := conn.CopyFrom(ctx, pgx.Identifier{c.table}, c.cols, pgx.CopyFromRows(c.rows)); err != nil {
		return fmt.Errorf("copy into %s (%d rows): %w", c.table, len(c.rows), err)
	}
	for i := range c.rows {
		c.rows[i] = nil
	}
	c.rows = c.rows[:0]
	return nil
}

type notifEventRef struct {
	projectIdx int32
	recordID   uuid.UUID
	eventID    string
	isBug      bool
}

func seedDatabase(ctx context.Context, db *sql.DB, opts SeedOptions) (SeedReport, error) {
	started := time.Now()
	phaseSec := make(map[string]float64)
	phaseStart := started
	markPhase := func(name string) {
		now := time.Now()
		phaseSec[name] += now.Sub(phaseStart).Seconds()
		phaseStart = now
	}
	var mem memTracker
	mem.sample()

	scale := opts.Scale
	n := scale.Tenants
	if n < 1 || scale.Projects < n || scale.Members < 2*n || scale.Spaces < n ||
		scale.Projects%n != 0 || scale.Members%n != 0 || scale.Spaces%n != 0 ||
		scale.AutomationProjects != min(50, scale.Projects) || scale.AutomationProjects%n != 0 ||
		scale.PanoramaSources%n != 0 || scale.PlanRows%n != 0 {
		return SeedReport{}, fmt.Errorf("invalid tenant split: %+v", scale)
	}
	for i := range n {
		local := scale.tenantScale(i)
		if local.LargestProjectRecords < local.PlanRows+2 || local.TotalRecords < local.LargestProjectRecords ||
			local.TotalRecords > local.Projects*local.LargestProjectRecords {
			return SeedReport{}, fmt.Errorf("invalid record allocation for tenant %d: %+v", i+1, local)
		}
	}

	if opts.Reset {
		if _, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public`); err != nil {
			return SeedReport{}, fmt.Errorf("reset public schema: %w", err)
		}
		if err := migrateBenchDB(ctx, db); err != nil {
			return SeedReport{}, fmt.Errorf("migrate benchmark database: %w", err)
		}
	}

	proto, err := buildPrototypeProjectConfig(ctx, db)
	if err != nil {
		return SeedReport{}, fmt.Errorf("build prototype config: %w", err)
	}
	markPhase("reset_and_prototype")
	mem.sample()

	rng := newSeedRNG(opts.Seed)
	tenants := make([]Manifest, n)
	for i := range tenants {
		m := &tenants[i]
		m.TenantID = rng.nextUUIDv7(benchBaseTime).String()
		m.TenantSlug = tenantSlug(scale.Name, opts.Seed, i, n)
		m.ScaleName, m.Seed = scale.Name, opts.Seed
		if err := seedTenant(ctx, db, m, scale.tenantScale(i), proto, rng, markPhase, &mem); err != nil {
			return SeedReport{}, fmt.Errorf("seed tenant %s: %w", m.TenantSlug, err)
		}
	}

	// Run ANALYZE once, after all tenants share the same planner statistics.
	if _, err := db.ExecContext(ctx, `ANALYZE`); err != nil {
		return SeedReport{}, fmt.Errorf("analyze benchmark database: %w", err)
	}
	markPhase("analyze")
	mem.sample()

	report := SeedReport{Scale: scale.Name, Seed: opts.Seed, PhaseSeconds: phaseSec, RowCounts: make(map[string]int64)}
	h := sha256.New()
	for i, m := range tenants {
		counts, err := collectRowCounts(ctx, db, m.TenantID)
		if err != nil {
			return SeedReport{}, err
		}
		local := scale.tenantScale(i)
		links := m.treeShape().childCount()
		for table, want := range map[string]int{
			"projects":               local.Projects,
			"spaces":                 local.Spaces,
			"space_access_policies":  local.Spaces,
			"tenant_members":         local.Members,
			"automation_rules":       local.AutomationProjects * 2,
			"records":                local.TotalRecords,
			"member_notifications":   local.NotificationsPerMember * local.Members,
			"record_hierarchy_links": links,
			"record_plan_revisions":  links / 2,
		} {
			if counts[table] != int64(want) {
				return SeedReport{}, fmt.Errorf("tenant %s: seeded %d %s, expected %d", m.TenantSlug, counts[table], table, want)
			}
		}
		checksum, err := computeDatasetChecksum(ctx, db, m.TenantID)
		if err != nil {
			return SeedReport{}, err
		}
		for table, count := range counts {
			report.RowCounts[table] += count
		}
		report.Tenants = append(report.Tenants, TenantSeedReport{
			TenantID: m.TenantID, TenantSlug: m.TenantSlug, RowCounts: counts, Checksum: checksum,
		})
		if n == 1 {
			report.Checksum = checksum
		} else {
			fmt.Fprintf(h, "%s|%s|%s\n", m.TenantID, m.TenantSlug, checksum)
		}
	}
	if n > 1 {
		report.Checksum = hex.EncodeToString(h.Sum(nil))
	}
	if scale.Name == SQ6SignoffScale.Name {
		volumes, err := LoadSQ6FixtureVolumes(ctx, db, tenants[0])
		if err != nil {
			return SeedReport{}, err
		}
		report.SQ6Fixture = &volumes
	}
	markPhase("counts_and_checksum")

	if opts.Verify {
		if err := VerifySeededData(ctx, db); err != nil {
			return SeedReport{}, fmt.Errorf("post-seed verification failed: %w", err)
		}
		report.VerificationPassed = true
		markPhase("verify")
	}
	mem.sample()
	report.DurationSeconds = time.Since(started).Seconds()
	report.PeakHeapAllocBytes, report.PeakSysBytes = mem.peakHeap, mem.peakSys
	return report, nil
}

func seedTenant(ctx context.Context, db *sql.DB, m *Manifest, scale Scale, proto prototypeProjectConfig,
	rng *seedRNG, markPhase func(string), mem *memTracker,
) error {
	tenantID, tenantSlug := m.TenantID, m.TenantSlug
	tenantName := "Benchmark Workspace (" + tenantSlug + ")"

	sqlConn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer sqlConn.Close()

	// Seed core entities via pgx.Conn COPY in bounded streaming batches.
	var (
		memberIDs         = make([]string, scale.Members)
		spaceIDs          = make([]string, scale.Spaces)
		projectIDs        = make([]string, scale.Projects)
		projectSpaceIdx   = make([]int, scale.Projects)
		appID             = "app-" + tenantSlug
		instID            = "inst-" + tenantSlug
		planRootRecordID  uuid.UUID
		detailRecordID    uuid.UUID
		planTaskIDs       []uuid.UUID
		project1ReqIDs    []uuid.UUID
		spaceEventPoolCap = scale.NotificationsPerMember + 200
		spaceEventPools   = make([][]notifEventRef, scale.Spaces)
	)
	for i := range spaceEventPools {
		spaceEventPools[i] = make([]notifEventRef, 0, min(spaceEventPoolCap, 256))
	}

	return sqlConn.Raw(func(driverConn any) error {
		pgxConn := driverConn.(*stdlib.Conn).Conn()
		if _, err := pgxConn.Exec(ctx, `SET synchronous_commit = off`); err != nil {
			return fmt.Errorf("configure bench seed session: %w", err)
		}
		defer func() {
			_, _ = pgxConn.Exec(context.Background(), `SET synchronous_commit = on`)
		}()

		// 1. Tenant
		if _, err := pgxConn.Exec(ctx,
			`INSERT INTO tenants (id, name, slug, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`,
			tenantID, tenantName, tenantSlug, benchBaseTime); err != nil {
			return fmt.Errorf("insert tenant: %w", err)
		}

		// 2. Users & tenant_members & tenant_admins
		usersCopy := newCopyTable("users", "id", "name", "created_at", "updated_at", "creation_source", "status", "revision")
		membersCopy := newCopyTable("tenant_members", "tenant_id", "id", "kind", "user_id", "created_at", "updated_at", "name", "revision")
		for i := 0; i < scale.Members; i++ {
			ts := benchBaseTime.Add(time.Duration(i) * time.Millisecond)
			uid := rng.nextUUIDv7(ts)
			mid := fmt.Sprintf("mem-%05d", i)
			memberIDs[i] = mid
			displayName := fmt.Sprintf("Bench Member %05d", i)
			if i == 0 {
				displayName = "Bench Admin"
			} else if i == 1 {
				displayName = "Bench Restricted Member"
			}
			usersCopy.addBuffered(uid, displayName, ts, ts, "operator", "active", int64(1))
			membersCopy.addBuffered(tenantID, mid, "human", uid, ts, ts, displayName, int64(1))
			if len(usersCopy.rows) >= copyBatchLimit {
				if err := usersCopy.flush(ctx, pgxConn); err != nil {
					return err
				}
				if err := membersCopy.flush(ctx, pgxConn); err != nil {
					return err
				}
			}
		}
		if err := usersCopy.flush(ctx, pgxConn); err != nil {
			return err
		}
		if err := membersCopy.flush(ctx, pgxConn); err != nil {
			return err
		}
		if _, err := pgxConn.Exec(ctx,
			`INSERT INTO tenant_admins (tenant_id, member_id, granted_at, role) VALUES ($1, $2, $3, 'owner')`,
			tenantID, memberIDs[0], benchBaseTime); err != nil {
			return fmt.Errorf("insert tenant admin: %w", err)
		}

		// Deterministic member access tokens for HTTP benchmark control scenarios
		adminTokenDigest := sha256.Sum256([]byte(m.AdminToken()))
		memberTokenDigest := sha256.Sum256([]byte(m.RestrictedMemberToken()))
		tokenExpiry := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
		if _, err := pgxConn.Exec(ctx,
			`INSERT INTO member_access_tokens (id, tenant_id, member_id, name, digest, issued_by_member_id, created_at, expires_at)
			 VALUES ($1, $2, $3, 'bench-admin-token', $4, $3, $5, $6),
			        ($7, $2, $8, 'bench-member-token', $9, $3, $5, $6)`,
			rng.nextUUIDv7(benchBaseTime), tenantID, memberIDs[0], adminTokenDigest[:], benchBaseTime, tokenExpiry,
			rng.nextUUIDv7(benchBaseTime), memberIDs[1], memberTokenDigest[:]); err != nil {
			return fmt.Errorf("insert member access tokens: %w", err)
		}

		// 3. Application, installation, and deterministic access token
		appScopes := []string{"projects:read", "work_items:read", "work_items:write", "events:read", "events:manage"}
		appSecretDigest := sha256.Sum256([]byte("bench-app-secret-" + tenantSlug))
		appTokenDigest := sha256.Sum256([]byte(m.AppToken()))
		if _, err := pgxConn.Exec(ctx,
			`INSERT INTO applications (id, tenant_id, name, visibility, scopes, created_at)
			 VALUES ($1, $2, 'Bench Integration App', 'private', $3, $4)`,
			appID, tenantID, appScopes, benchBaseTime); err != nil {
			return fmt.Errorf("insert application: %w", err)
		}
		if _, err := pgxConn.Exec(ctx,
			`INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, credential_revision, secret_digest, created_at)
			 VALUES ($1, $2, $3, $4, 1, $5, $6)`,
			tenantID, instID, appID, appScopes, appSecretDigest[:], benchBaseTime); err != nil {
			return fmt.Errorf("insert application installation: %w", err)
		}
		if _, err := pgxConn.Exec(ctx,
			`INSERT INTO application_access_tokens (digest, tenant_id, installation_id, credential_revision, scopes, expires_at)
			 VALUES ($1, $2, $3, 1, $4, $5)`,
			appTokenDigest[:], tenantID, instID, appScopes, tokenExpiry); err != nil {
			return fmt.Errorf("insert application access token: %w", err)
		}

		// 4. Spaces & space_members
		spacesCopy := newCopyTable("spaces", "tenant_id", "id", "name", "icon_key", "base_time_zone", "show_late_nodes", "settings_revision", "created_at", "updated_at", "lifecycle_revision")
		policiesCopy := newCopyTable("space_access_policies", "tenant_id", "space_id", "revision")
		spaceMembersCopy := newCopyTable("space_members", "tenant_id", "space_id", "member_id", "role")
		for s := 0; s < scale.Spaces; s++ {
			sid := fmt.Sprintf("space-%04d", s)
			spaceIDs[s] = sid
			ts := benchBaseTime.Add(time.Duration(s) * time.Second)
			spacesCopy.addBuffered(tenantID, sid, fmt.Sprintf("Bench Space %04d", s), "layers", "Asia/Shanghai", false, int64(1), ts, ts, int64(1))
			policiesCopy.addBuffered(tenantID, sid, int64(1))
			// Admin is admin in every space; restrictedMember is normal member in every space.
			spaceMembersCopy.addBuffered(tenantID, sid, memberIDs[0], "admin")
			spaceMembersCopy.addBuffered(tenantID, sid, memberIDs[1], "member")
		}
		if err := spacesCopy.flush(ctx, pgxConn); err != nil {
			return err
		}
		if err := policiesCopy.flush(ctx, pgxConn); err != nil {
			return err
		}
		for m := 2; m < scale.Members; m++ {
			sid := spaceIDs[m%scale.Spaces]
			role := "member"
			if m%25 == 0 {
				role = "admin"
			}
			if err := spaceMembersCopy.add(ctx, pgxConn, tenantID, sid, memberIDs[m], role); err != nil {
				return err
			}
		}
		if err := spaceMembersCopy.flush(ctx, pgxConn); err != nil {
			return err
		}

		// 5. Projects & replicated prototype configuration tables & memberships & app grants
		projectsCopy := newCopyTable("projects", "tenant_id", "id", "name", "current_config_revision", "space_id", "template_id", "template_revision", "created_at", "updated_at", "lifecycle_revision")
		entityTypesCopy := newCopyTable("entity_types", "tenant_id", "project_id", "id", "key", "name", "is_task", "position", "workflow", "visibility", "action_policy", "read_group_ids", "visibility_rules", "disabled", "work_time_tracking", "overall_schedule")
		fieldDefsCopy := newCopyTable("field_defs", "tenant_id", "project_id", "type_id", "id", "key", "name", "help_text", "kind", "position", "required", "read_role_ids", "write_role_ids", "read_group_ids", "write_group_ids", "compound_children", "compound_layout", "formula", "help_links")
		fieldOptsCopy := newCopyTable("field_options", "tenant_id", "project_id", "type_id", "field_id", "id", "label", "position")
		moduleDefsCopy := newCopyTable("module_defs", "tenant_id", "project_id", "id", "type_id", "name", "position", "hidden", "icon", "default_view_id", "visible_group_ids")
		relDefsCopy := newCopyTable("relation_defs", "tenant_id", "project_id", "id", "name", "reverse_name", "source_type_id", "target_type_id", "target_field_id", "target_option_id", "source_max", "target_max", "hierarchy")
		cfgRevsCopy := newCopyTable("project_config_revisions", "tenant_id", "project_id", "revision", "snapshot", "published_at", "definition")
		flowsCopy := newCopyTable("project_record_flows", "tenant_id", "project_id", "config_revision", "type_id", "flow_key", "snapshot")
		projMembersCopy := newCopyTable("project_members", "tenant_id", "project_id", "member_id", "role")
		appGrantsCopy := newCopyTable("application_project_grants", "tenant_id", "installation_id", "project_id", "role", "automation_assign")

		spaceMembersBySpace := make([][]int, scale.Spaces)
		for m := 2; m < scale.Members; m++ {
			sp := m % scale.Spaces
			spaceMembersBySpace[sp] = append(spaceMembersBySpace[sp], m)
		}

		flushProjectTables := func() error {
			for _, ct := range []*copyTable{projectsCopy, entityTypesCopy, fieldDefsCopy, fieldOptsCopy, moduleDefsCopy, relDefsCopy, cfgRevsCopy, flowsCopy, projMembersCopy, appGrantsCopy} {
				if err := ct.flush(ctx, pgxConn); err != nil {
					return err
				}
			}
			return nil
		}

		for p := 0; p < scale.Projects; p++ {
			pid := fmt.Sprintf("proj-%04d", p)
			projectIDs[p] = pid
			sp := p % scale.Spaces
			projectSpaceIdx[p] = sp
			ts := benchBaseTime.Add(time.Duration(p) * time.Second)
			projectsCopy.addBuffered(tenantID, pid, fmt.Sprintf("Bench Project %04d", p), nil, spaceIDs[sp], nil, nil, ts, ts, int64(1))
			for _, t := range proto.entityTypes {
				entityTypesCopy.addBuffered(tenantID, pid, t.id, t.key, t.name, t.isTask, t.position,
					nullableJSON(t.workflow), t.visibility, nullableJSON(t.actionPolicy), nonNilStrings(t.readGroupIDs),
					nullableJSON(t.visibilityRules), t.disabled, t.workTimeTracking, nullableJSON(t.overallSchedule))
			}
			for _, f := range proto.fieldDefs {
				fieldDefsCopy.addBuffered(tenantID, pid, f.typeID, f.id, f.key, f.name,
					nullStr(f.helpText), f.kind, f.position, f.required,
					nonNilStrings(f.readRoleIDs), nonNilStrings(f.writeRoleIDs), nonNilStrings(f.readGroupIDs), nonNilStrings(f.writeGroupIDs),
					nullableJSON(f.compoundChildren), nullStr(f.compoundLayout), nullableJSON(f.formula), nullableJSON(f.helpLinks))
			}
			for _, o := range proto.fieldOptions {
				fieldOptsCopy.addBuffered(tenantID, pid, o.typeID, o.fieldID, o.id, o.label, o.position)
			}
			for _, md := range proto.moduleDefs {
				moduleDefsCopy.addBuffered(tenantID, pid, md.id, md.typeID, md.name, md.position, md.hidden,
					nullStr(md.icon), nullStr(md.defaultViewID), nonNilStrings(md.visibleGroupIDs))
			}
			for _, rel := range proto.relationDefs {
				relDefsCopy.addBuffered(tenantID, pid, rel.id, rel.name, rel.reverseName, rel.sourceTypeID, rel.targetTypeID,
					nullStr(rel.targetFieldID), nullStr(rel.targetOptionID), nullInt32(rel.sourceMax), nullInt32(rel.targetMax), rel.hierarchy)
			}
			for _, rev := range proto.revisions {
				cfgRevsCopy.addBuffered(tenantID, pid, rev.revision, string(rev.snapshot), ts, string(rev.definition))
			}
			for _, fl := range proto.recordFlows {
				flowsCopy.addBuffered(tenantID, pid, fl.configRevision, fl.typeID, fl.flowKey, string(fl.snapshot))
			}
			// Admin & RestrictedMember belong to every project; space members belong to projects in their space.
			projMembersCopy.addBuffered(tenantID, pid, memberIDs[0], "admin")
			projMembersCopy.addBuffered(tenantID, pid, memberIDs[1], "editor")
			for idx, mIdx := range spaceMembersBySpace[sp] {
				role := "editor"
				if idx%10 == 0 {
					role = "admin"
				} else if idx%5 == 4 {
					role = "viewer"
				}
				projMembersCopy.addBuffered(tenantID, pid, memberIDs[mIdx], role)
			}
			appGrantsCopy.addBuffered(tenantID, instID, pid, "editor", false)
			if len(projMembersCopy.rows) >= copyBatchLimit || len(fieldOptsCopy.rows) >= copyBatchLimit {
				if err := flushProjectTables(); err != nil {
					return err
				}
			}
		}
		if err := flushProjectTables(); err != nil {
			return err
		}
		m.ProjectIDs, m.LargestProjectID = projectIDs, projectIDs[0]
		if _, err := pgxConn.Exec(ctx, `UPDATE projects SET current_config_revision = $1 WHERE tenant_id = $2`, proto.activeRev, tenantID); err != nil {
			return fmt.Errorf("activate project config revisions: %w", err)
		}
		markPhase("members_spaces_projects")
		mem.sample()

		// 6. Stream records, hierarchy, links, node flows, assignees, followers, comments, audit events project-by-project
		projCounts := scale.ProjectRecordCounts()
		recordsCopy := newCopyTable("records",
			"tenant_id", "project_id", "id", "type_id", "title", "status", "attributes",
			"revision", "config_revision", "created_at", "archived_at",
			"planned_start_date", "planned_due_date", "estimate_minutes",
			"flow_key", "created_by_member_id", "status_entered_at", "status_entered_revision",
			"deleted_at", "deleted_by_member_id", "record_recycle_stamp", "recovered_revision", "updated_at")
		tasksCopy := newCopyTable("tasks", "tenant_id", "project_id", "id", "owner_id", "base_duration_workdays")
		taskDepsCopy := newCopyTable("task_dependencies", "tenant_id", "project_id", "task_id", "predecessor_id", "kind", "schedule_linked")
		linksCopy := newCopyTable("record_links", "tenant_id", "project_id", "relation_id", "source_type_id", "target_type_id", "source_id", "target_id", "hierarchy")
		assigneesCopy := newCopyTable("record_assignees", "tenant_id", "project_id", "record_id", "member_id")
		followersCopy := newCopyTable("record_followers", "tenant_id", "project_id", "record_id", "member_id", "created_at")
		nodeAttemptsCopy := newCopyTable("record_node_attempts", "tenant_id", "project_id", "record_id", "node_id", "attempt", "snapshot")
		nodeAssigneesCopy := newCopyTable("record_node_assignees", "tenant_id", "project_id", "record_id", "type_id", "flow_config_revision", "flow_key", "node_id", "member_id")
		roleAssignCopy := newCopyTable("record_role_assignments", "tenant_id", "project_id", "record_id", "role_id", "member_id")
		commentsCopy := newCopyTable("record_comments", "id", "tenant_id", "project_id", "record_id", "author_member_id", "body", "revision", "created_at", "updated_at")
		auditCopy := newCopyTable("audit_events", "id", "tenant_id", "project_id", "actor_member_id", "request_id", "event_type", "resource_type", "resource_id", "resource_revision", "details", "occurred_at")

		priorities := []string{"normal", "low", "high"}
		priorityWeights := []float64{0.65, 0.20, 0.15}
		categories := []string{"feature", "enhancement", "tech_debt", "ops"}
		categoryWeights := []float64{0.55, 0.25, 0.15, 0.05}
		severities := []string{"minor", "major", "blocking"}
		severityWeights := []float64{0.60, 0.30, 0.10}
		reqStatuses := []string{"backlog", "review", "development", "released"}
		reqStatusWeights := []float64{0.20, 0.25, 0.30, 0.25}
		bugStatuses := []string{"reported", "fixing", "verification", "closed"}
		bugStatusWeights := []float64{0.20, 0.35, 0.20, 0.25}
		taskStatuses := []string{"todo", "in_progress", "done"}
		taskStatusWeights := []float64{0.25, 0.45, 0.30}

		flushRecordTables := func() error {
			// Respect FK dependency order: records -> tasks/links/assignees/followers/node_attempts/role_assignments/comments/audit -> task_dependencies
			for _, ct := range []*copyTable{recordsCopy, tasksCopy, taskDepsCopy, linksCopy, assigneesCopy, followersCopy, nodeAttemptsCopy, nodeAssigneesCopy, roleAssignCopy, commentsCopy, auditCopy} {
				if err := ct.flush(ctx, pgxConn); err != nil {
					return err
				}
			}
			return nil
		}

		for p := 0; p < scale.Projects; p++ {
			pid := projectIDs[p]
			sp := projectSpaceIdx[p]
			spMembers := spaceMembersBySpace[sp]
			pickMember := func() string {
				if len(spMembers) == 0 {
					return memberIDs[0]
				}
				return memberIDs[spMembers[rng.intN(len(spMembers))]]
			}

			totalInProj := projCounts[p]
			createdCount := 0
			var iterIDs []uuid.UUID
			var reqIDs []uuid.UUID
			// Cap sampled parent lists so even a 100K-record project uses minimal memory.
			const maxParentSample = 512

			recordCreatedBase := benchBaseTime.Add(time.Duration(p*30) * time.Second)
			planStartBase := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

			// Special benchmark records in Project 0:
			// (a) Plan Root Requirement + scale.PlanRows descendant tasks with DAG dependencies
			// (b) Detail Benchmark Requirement with 25 audit history events and 5 comments
			if p == 0 {
				planRootTs := recordCreatedBase
				planRootRecordID = rng.nextUUIDv7(planRootTs)
				planRootAttrs := `{"requirement_priority":"high","requirement_category":"feature","requirement_score":950,"requirement_acceptance":"All milestone deliverables verified"}`
				planEnd := planStartBase.AddDate(0, 0, 120)
				if err := recordsCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "requirement",
					"Bench Plan Root Requirement", "development", planRootAttrs, int64(2), int64(1),
					planRootTs, nil, planStartBase, planEnd, int32(4800),
					"requirement-node-flow", memberIDs[0], planRootTs, int64(1), nil, nil, nil, int64(0), planRootTs); err != nil {
					return err
				}
				if err := assigneesCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, memberIDs[0]); err != nil {
					return err
				}
				if err := assigneesCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, memberIDs[1]); err != nil {
					return err
				}
				if err := roleAssignCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "requirement-planner", memberIDs[0]); err != nil {
					return err
				}
				if err := roleAssignCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "requirement-developer", memberIDs[1]); err != nil {
					return err
				}
				if err := nodeAssigneesCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "requirement", int64(1), "requirement-node-flow", "plan", memberIDs[0]); err != nil {
					return err
				}
				if err := nodeAssigneesCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "requirement", int64(1), "requirement-node-flow", "implement", memberIDs[1]); err != nil {
					return err
				}
				planClosedAt := planRootTs.Add(2 * time.Hour)
				planSnap, _ := json.Marshal(configmodel.RecordNodeAttempt{
					NodeID: "plan", Attempt: 1, State: "completed",
					Votes:                []configmodel.RecordNodeVote{{MemberID: memberIDs[0], ConfirmedAt: planClosedAt}},
					SelectedSuccessorIDs: []string{"implement"},
					OpenedAt:             planRootTs, ClosedAt: &planClosedAt,
				})
				implSnap, _ := json.Marshal(configmodel.RecordNodeAttempt{
					NodeID: "implement", Attempt: 1, State: "active",
					Votes: []configmodel.RecordNodeVote{}, SelectedSuccessorIDs: []string{},
					OpenedAt: planClosedAt,
				})
				if err := nodeAttemptsCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "plan", int32(1), string(planSnap)); err != nil {
					return err
				}
				if err := nodeAttemptsCopy.add(ctx, pgxConn, tenantID, pid, planRootRecordID, "implement", int32(1), string(implSnap)); err != nil {
					return err
				}
				evID := rng.nextUUIDv7(planRootTs).String()
				if err := auditCopy.add(ctx, pgxConn, evID, tenantID, pid, memberIDs[0], "bench-seed", "work_item.created", "work_item", planRootRecordID.String(), int64(1), `{"typeId":"requirement"}`, planRootTs); err != nil {
					return err
				}
				createdCount++

				// Plan descendant tasks (scale.PlanRows rows, arranged in 2-level WBS DAG)
				planRows := min(scale.PlanRows, totalInProj-2)
				numPhases := max(4, planRows/25)
				if numPhases > planRows {
					numPhases = planRows
				}
				phaseIDs := make([]uuid.UUID, numPhases)
				planTaskIDs = make([]uuid.UUID, 0, min(planRows, 20))
				for i := 0; i < numPhases; i++ {
					ts := planRootTs.Add(time.Duration(i+1) * time.Second)
					tid := rng.nextUUIDv7(ts)
					phaseIDs[i] = tid
					if len(planTaskIDs) < 20 {
						planTaskIDs = append(planTaskIDs, tid)
					}
					sd := planStartBase.AddDate(0, 0, (i%12)*5)
					dd := sd.AddDate(0, 0, 14)
					if err := recordsCopy.add(ctx, pgxConn, tenantID, pid, tid, "task",
						fmt.Sprintf("Plan Phase %03d", i+1), "in_progress", `{"task_estimate":40}`, int64(1), int64(1),
						ts, nil, sd, dd, int32(2400), "task-flow", memberIDs[0], ts, int64(1), nil, nil, nil, int64(0), ts); err != nil {
						return err
					}
					if err := tasksCopy.add(ctx, pgxConn, tenantID, pid, tid, planRootRecordID, int32(10)); err != nil {
						return err
					}
					if i > 0 && i%4 != 0 {
						if err := taskDepsCopy.add(ctx, pgxConn, tenantID, pid, tid, phaseIDs[i-1], "finish_to_start", true); err != nil {
							return err
						}
					}
					createdCount++
				}
				var prevLeafInPhase = make([]uuid.UUID, numPhases)
				for i := numPhases; i < planRows; i++ {
					ts := planRootTs.Add(time.Duration(i+1) * time.Second)
					tid := rng.nextUUIDv7(ts)
					phaseIdx := (i - numPhases) % numPhases
					stepInPhase := (i - numPhases) / numPhases
					sd := planStartBase.AddDate(0, 0, (phaseIdx%12)*5+stepInPhase*2)
					dur := 2 + (i % 5)
					dd := sd.AddDate(0, 0, dur)
					status := "in_progress"
					if stepInPhase == 0 && i%3 == 0 {
						status = "done"
					} else if stepInPhase > 3 {
						status = "todo"
					}
					if err := recordsCopy.add(ctx, pgxConn, tenantID, pid, tid, "task",
						fmt.Sprintf("Plan Task %04d", i+1), status, fmt.Sprintf(`{"task_estimate":%d}`, dur*8), int64(1), int64(1),
						ts, nil, sd, dd, int32(dur*480), "task-flow", memberIDs[0], ts, int64(1), nil, nil, nil, int64(0), ts); err != nil {
						return err
					}
					if err := tasksCopy.add(ctx, pgxConn, tenantID, pid, tid, phaseIDs[phaseIdx], int32(dur)); err != nil {
						return err
					}
					if prevLeafInPhase[phaseIdx] != uuid.Nil {
						depKind := "finish_to_start"
						if i%7 == 0 {
							depKind = "finish_to_finish"
						}
						if err := taskDepsCopy.add(ctx, pgxConn, tenantID, pid, tid, prevLeafInPhase[phaseIdx], depKind, true); err != nil {
							return err
						}
					}
					prevLeafInPhase[phaseIdx] = tid
					createdCount++
				}

				// Detail Benchmark Requirement with 25 audit history events and 5 comments
				detailTs := planRootTs.Add(time.Duration(planRows+2) * time.Second)
				detailRecordID = rng.nextUUIDv7(detailTs)
				detailAttrs := `{"requirement_priority":"high","requirement_category":"feature","requirement_score":880,"requirement_acceptance":"Detail & history benchmark item"}`
				if err := recordsCopy.add(ctx, pgxConn, tenantID, pid, detailRecordID, "requirement",
					"Bench Detail Requirement", "development", detailAttrs, int64(25), int64(1),
					detailTs, nil, planStartBase, planStartBase.AddDate(0, 0, 21), int32(960),
					"requirement-flow", memberIDs[0], detailTs.Add(24*time.Minute), int64(25), nil, nil, nil, int64(0), detailTs.Add(24*time.Minute)); err != nil {
					return err
				}
				if err := assigneesCopy.add(ctx, pgxConn, tenantID, pid, detailRecordID, memberIDs[0]); err != nil {
					return err
				}
				if err := assigneesCopy.add(ctx, pgxConn, tenantID, pid, detailRecordID, memberIDs[1]); err != nil {
					return err
				}
				if err := followersCopy.add(ctx, pgxConn, tenantID, pid, detailRecordID, memberIDs[0], detailTs); err != nil {
					return err
				}
				if err := followersCopy.add(ctx, pgxConn, tenantID, pid, detailRecordID, memberIDs[1], detailTs); err != nil {
					return err
				}
				for h := 0; h < 25; h++ {
					hts := detailTs.Add(time.Duration(h) * time.Minute)
					hevid := rng.nextUUIDv7(hts).String()
					evType := "work_item.updated"
					details := fmt.Sprintf(`{"field":"requirement_score","revision":%d}`, h+1)
					if h == 0 {
						evType = "work_item.created"
						details = `{"typeId":"requirement"}`
					} else if h%5 == 0 {
						evType = "work_item.status_changed"
						details = `{"from":"review","to":"development"}`
					}
					if err := auditCopy.add(ctx, pgxConn, hevid, tenantID, pid, memberIDs[0], fmt.Sprintf("bench-detail-%02d", h), evType, "work_item", detailRecordID.String(), int64(h+1), details, hts); err != nil {
						return err
					}
				}
				for c := 0; c < 5; c++ {
					cts := detailTs.Add(time.Duration(c+1) * time.Minute)
					cid := rng.nextUUIDv7(cts)
					if err := commentsCopy.add(ctx, pgxConn, cid, tenantID, pid, detailRecordID, memberIDs[c%2],
						fmt.Sprintf("Benchmark detail comment #%d discussing acceptance criteria.", c+1), int64(1), cts, cts); err != nil {
						return err
					}
				}
				createdCount++
				if err := flushRecordTables(); err != nil {
					return err
				}
			}

			// Remaining records in this project
			remaining := totalInProj - createdCount
			for rIdx := 0; rIdx < remaining; rIdx++ {
				ts := recordCreatedBase.Add(time.Duration(createdCount+rIdx+1) * time.Millisecond * 250)
				recID := rng.nextUUIDv7(ts)

				// Type distribution: 5% iteration (first few guaranteed), 55% requirement, 20% bug (participants), 20% task
				var typeID, flowKey, status, attrsJSON string
				isNodeFlow := false
				if rIdx < 3 || (rIdx%20 == 0 && len(iterIDs) < 64) {
					typeID = "iteration"
					flowKey = "iteration-flow"
					status = rng.pickWeighted([]string{"todo", "in_progress", "done"}, []float64{0.2, 0.5, 0.3})
					attrsJSON = fmt.Sprintf(`{"iteration_goal":"Sprint %d delivery goal"}`, rIdx+1)
				} else {
					roll := rng.float64()
					switch {
					case roll < 0.58 || len(reqIDs) < 4:
						typeID = "requirement"
						prio := rng.pickWeighted(priorities, priorityWeights)
						cat := rng.pickWeighted(categories, categoryWeights)
						// Skewed score: 70% in 10..300, 30% in 301..1000
						score := 10 + rng.intN(291)
						if rng.float64() < 0.30 {
							score = 301 + rng.intN(700)
						}
						attrsJSON = fmt.Sprintf(`{"requirement_priority":%q,"requirement_category":%q,"requirement_score":%d,"requirement_acceptance":"Verify %s item"}`, prio, cat, score, cat)
						if rng.float64() < 0.40 {
							isNodeFlow = true
							flowKey = "requirement-node-flow"
							status = rng.pickWeighted([]string{"development", "released"}, []float64{0.75, 0.25})
						} else {
							flowKey = "requirement-flow"
							status = rng.pickWeighted(reqStatuses, reqStatusWeights)
						}
					case roll < 0.78:
						typeID = "bug"
						flowKey = "bug-flow"
						status = rng.pickWeighted(bugStatuses, bugStatusWeights)
						sev := rng.pickWeighted(severities, severityWeights)
						attrsJSON = fmt.Sprintf(`{"bug_severity":%q,"bug_steps":"Reproduce step %d"}`, sev, rIdx+1)
					default:
						typeID = "task"
						flowKey = "task-flow"
						status = rng.pickWeighted(taskStatuses, taskStatusWeights)
						attrsJSON = fmt.Sprintf(`{"task_estimate":%d}`, 4+rng.intN(36))
					}
				}

				// Lifecycle distribution: 93% active, 5% archived, 2% deleted (recycle bin)
				var archivedAt, deletedAt any
				var deletedBy, recycleStamp any
				lifeRoll := rng.float64()
				// Keep early records active so links, hierarchy, and node flows stay active.
				if rIdx > 10 && typeID != "iteration" {
					if lifeRoll < 0.05 {
						archivedAt = ts.Add(48 * time.Hour)
					} else if lifeRoll < 0.07 {
						deletedAt = ts.Add(72 * time.Hour)
						deletedBy = memberIDs[0]
						// COPY inserts a deleted record without running the deletion update trigger.
						recycleStamp = uuid.NewSHA1(recID, []byte("benchmark-recycle-stamp"))
					}
				}

				// Creator: for restricted bugs, only ~15% involve restrictedMember so permission filtering is meaningful.
				creator := pickMember()
				if typeID == "bug" {
					if rIdx%7 == 0 {
						creator = memberIDs[1]
					} else {
						creator = memberIDs[0]
					}
				}

				var startDate, dueDate any
				var estMin any
				if rng.float64() < 0.70 {
					sd := planStartBase.AddDate(0, 0, rng.intN(180))
					dd := sd.AddDate(0, 0, 1+rng.intN(21))
					startDate = sd
					dueDate = dd
					estMin = int32((1 + rng.intN(10)) * 240)
				}

				title := fmt.Sprintf("[%s] %s #%d", pid, typeID, rIdx+1)
				recordsCopy.addBuffered(tenantID, pid, recID, typeID, title, status, attrsJSON,
					int64(1), int64(1), ts, archivedAt, startDate, dueDate, estMin,
					flowKey, creator, ts, int64(1), deletedAt, deletedBy, recycleStamp, int64(0), ts)

				if typeID == "iteration" && len(iterIDs) < 64 {
					iterIDs = append(iterIDs, recID)
				}
				if typeID == "requirement" {
					if len(reqIDs) < maxParentSample {
						reqIDs = append(reqIDs, recID)
					}
					if p == 1 && isNodeFlow && archivedAt == nil && deletedAt == nil && len(project1ReqIDs) < 10 {
						project1ReqIDs = append(project1ReqIDs, recID)
					}
				}

				// Tasks hierarchy (owner_id -> requirement)
				if typeID == "task" {
					var ownerID any
					if len(reqIDs) > 0 && rng.float64() < 0.85 {
						ownerID = reqIDs[rng.intN(len(reqIDs))]
					}
					tasksCopy.addBuffered(tenantID, pid, recID, ownerID, int32(1+rng.intN(10)))
				}

				// Record links (iteration_requirement, requirement_bug)
				if typeID == "requirement" && len(iterIDs) > 0 && rng.float64() < 0.70 {
					iterID := iterIDs[rng.intN(len(iterIDs))]
					linksCopy.addBuffered(tenantID, pid, "iteration_requirement", "iteration", "requirement", iterID, recID, false)
				} else if typeID == "bug" && len(reqIDs) > 0 && rng.float64() < 0.60 {
					reqID := reqIDs[rng.intN(len(reqIDs))]
					linksCopy.addBuffered(tenantID, pid, "requirement_bug", "requirement", "bug", reqID, recID, false)
				}

				// Assignees: ensure admin & restrictedMember have active assigned work across projects for MyWork.
				assignee1 := pickMember()
				if archivedAt == nil && deletedAt == nil {
					if rIdx == 5 {
						assignee1 = memberIDs[0]
					} else if rIdx == 6 && typeID != "bug" {
						assignee1 = memberIDs[1]
					} else if typeID == "bug" && creator != memberIDs[1] && assignee1 == memberIDs[1] {
						assignee1 = memberIDs[0]
					}
				}
				assigneesCopy.addBuffered(tenantID, pid, recID, assignee1)
				if rng.float64() < 0.25 {
					assignee2 := pickMember()
					if assignee2 != assignee1 && !(typeID == "bug" && assignee2 == memberIDs[1]) {
						assigneesCopy.addBuffered(tenantID, pid, recID, assignee2)
					}
				}

				// Followers (~40%)
				if rng.float64() < 0.40 {
					followersCopy.addBuffered(tenantID, pid, recID, assignee1, ts)
				}

				// Node flow state for requirement-node-flow
				if isNodeFlow {
					planner := memberIDs[0]
					developer := assignee1
					roleAssignCopy.addBuffered(tenantID, pid, recID, "requirement-planner", planner)
					roleAssignCopy.addBuffered(tenantID, pid, recID, "requirement-developer", developer)
					nodeAssigneesCopy.addBuffered(tenantID, pid, recID, "requirement", int64(1), "requirement-node-flow", "plan", planner)
					nodeAssigneesCopy.addBuffered(tenantID, pid, recID, "requirement", int64(1), "requirement-node-flow", "implement", developer)
					if status == "released" {
						c1 := ts.Add(time.Hour)
						c2 := ts.Add(2 * time.Hour)
						s1, _ := json.Marshal(configmodel.RecordNodeAttempt{
							NodeID: "plan", Attempt: 1, State: "completed",
							Votes:                []configmodel.RecordNodeVote{{MemberID: planner, ConfirmedAt: c1}},
							SelectedSuccessorIDs: []string{"implement"},
							OpenedAt:             ts, ClosedAt: &c1,
						})
						s2, _ := json.Marshal(configmodel.RecordNodeAttempt{
							NodeID: "implement", Attempt: 1, State: "completed",
							Votes:                []configmodel.RecordNodeVote{{MemberID: developer, ConfirmedAt: c2}},
							SelectedSuccessorIDs: []string{},
							OpenedAt:             c1, ClosedAt: &c2,
						})
						nodeAttemptsCopy.addBuffered(tenantID, pid, recID, "plan", int32(1), string(s1))
						nodeAttemptsCopy.addBuffered(tenantID, pid, recID, "implement", int32(1), string(s2))
					} else if rng.float64() < 0.50 {
						// Active at plan
						s1, _ := json.Marshal(configmodel.RecordNodeAttempt{
							NodeID: "plan", Attempt: 1, State: "active",
							Votes: []configmodel.RecordNodeVote{}, SelectedSuccessorIDs: []string{},
							OpenedAt: ts,
						})
						nodeAttemptsCopy.addBuffered(tenantID, pid, recID, "plan", int32(1), string(s1))
					} else {
						// plan completed, implement active
						c1 := ts.Add(time.Hour)
						s1, _ := json.Marshal(configmodel.RecordNodeAttempt{
							NodeID: "plan", Attempt: 1, State: "completed",
							Votes:                []configmodel.RecordNodeVote{{MemberID: planner, ConfirmedAt: c1}},
							SelectedSuccessorIDs: []string{"implement"},
							OpenedAt:             ts, ClosedAt: &c1,
						})
						s2, _ := json.Marshal(configmodel.RecordNodeAttempt{
							NodeID: "implement", Attempt: 1, State: "active",
							Votes: []configmodel.RecordNodeVote{}, SelectedSuccessorIDs: []string{},
							OpenedAt: c1,
						})
						nodeAttemptsCopy.addBuffered(tenantID, pid, recID, "plan", int32(1), string(s1))
						nodeAttemptsCopy.addBuffered(tenantID, pid, recID, "implement", int32(1), string(s2))
					}
				}

				// Comments: 0..5 per record
				commentCount := scale.CommentsMin
				if scale.CommentsMax > scale.CommentsMin {
					commentCount += rng.intN(scale.CommentsMax - scale.CommentsMin + 1)
				}
				for c := 0; c < commentCount; c++ {
					cts := ts.Add(time.Duration(c+1) * time.Minute)
					cid := rng.nextUUIDv7(cts)
					commentsCopy.addBuffered(cid, tenantID, pid, recID, assignee1,
						fmt.Sprintf("Comment %d on %s", c+1, title), int64(1), cts, cts)
				}

				// Audit event for record creation/status change (also supplies valid FKs for notifications)
				evID := rng.nextUUIDv7(ts).String()
				auditCopy.addBuffered(evID, tenantID, pid, creator, "bench-seed", "work_item.status_changed", "work_item", recID.String(), int64(1),
					fmt.Sprintf(`{"to":%q}`, status), ts)
				if len(spaceEventPools[sp]) < spaceEventPoolCap && deletedAt == nil {
					spaceEventPools[sp] = append(spaceEventPools[sp], notifEventRef{
						projectIdx: int32(p),
						recordID:   recID,
						eventID:    evID,
						isBug:      typeID == "bug",
					})
				}

				// Flush periodically on FK boundaries so batches stay small and bounded in memory.
				if len(recordsCopy.rows) >= copyBatchLimit || len(commentsCopy.rows) >= copyBatchLimit || len(nodeAttemptsCopy.rows) >= copyBatchLimit {
					if err := flushRecordTables(); err != nil {
						return err
					}
				}
			}

			if p == 0 || p%50 == 0 {
				mem.sample()
			}
		}
		if err := flushRecordTables(); err != nil {
			return err
		}
		if _, err := pgxConn.Exec(ctx, `INSERT INTO automation_record_date_values (tenant_id, project_id, type_id, record_id, field_id, value_date)
			SELECT r.tenant_id, r.project_id, r.type_id, r.id, dates.field_id, dates.value_date
			FROM records r
			CROSS JOIN LATERAL automation_extract_iso_date_attributes(r.attributes) dates
			WHERE r.tenant_id = $1 AND r.archived_at IS NULL AND r.deleted_at IS NULL AND r.attributes <> '{}'::jsonb
			ON CONFLICT DO NOTHING`, tenantID); err != nil {
			return fmt.Errorf("sync automation date projection: %w", err)
		}
		if _, err := pgxConn.Exec(ctx, `WITH clocks AS MATERIALIZED (
			SELECT project_id, record_id, node_id, attempt, automation_active_node_dwell_opened_at(snapshot) AS opened_at
			FROM record_node_attempts WHERE tenant_id = $1
		)
		UPDATE record_node_attempts a SET dwell_opened_at = clocks.opened_at FROM clocks
		WHERE (a.tenant_id, a.project_id, a.record_id, a.node_id, a.attempt) =
		      ($1, clocks.project_id, clocks.record_id, clocks.node_id, clocks.attempt)
		  AND clocks.opened_at IS NOT NULL`, tenantID); err != nil {
			return fmt.Errorf("sync automation node dwell clocks: %w", err)
		}
		markPhase("records_and_children")

		// 7. Cross-project plan dependencies (Project 0 plan tasks depend on Project 1 requirements)
		if scale.Projects >= 2 && len(planTaskIDs) > 0 && len(project1ReqIDs) > 0 {
			depCount := min(len(planTaskIDs), len(project1ReqIDs), 5)
			for i := 0; i < depCount; i++ {
				depID := rng.nextUUIDv7(benchBaseTime.Add(time.Duration(i) * time.Second))
				if _, err := pgxConn.Exec(ctx,
					`INSERT INTO cross_project_plan_dependencies
					 (tenant_id, id, target_project_id, target_root_record_id, target_record_id, target_node_id,
					  predecessor_project_id, predecessor_root_record_id, predecessor_record_id, predecessor_node_id,
					  kind, schedule_linked)
					 VALUES ($1, $2, $3, $4, $5, '', $6, $7, $7, 'plan', 'finish_to_start', true)`,
					tenantID, depID, projectIDs[0], planRootRecordID, planTaskIDs[i], projectIDs[1], project1ReqIDs[i]); err != nil {
					return fmt.Errorf("insert cross-project plan dependency %d: %w", i, err)
				}
			}
		}

		// 8. Member notifications (streamed member-by-member via COPY)
		notifHeaderCopy := newCopyTable("member_notifications",
			"tenant_id", "id", "recipient_member_id", "kind", "created_at", "latest_at", "latest_source_id", "merge_count", "read_at")
		notifFollowerCopy := newCopyTable("member_follower_notifications",
			"tenant_id", "notification_id", "recipient_member_id", "kind", "project_id", "record_id", "event_id", "event_type")

		flushNotifs := func() error {
			if err := notifHeaderCopy.flush(ctx, pgxConn); err != nil {
				return err
			}
			return notifFollowerCopy.flush(ctx, pgxConn)
		}

		// Iterate by k (timestamp) outside and member inside so every generated UUIDv7 and
		// timestamp is strictly monotonically increasing, avoiding random B-tree page thrashing.
		maxPoolN := 0
		memberNotifCounts := make([]int, scale.Members)
		for m := 0; m < scale.Members; m++ {
			sp := m % scale.Spaces
			pool := spaceEventPools[sp]
			if len(pool) == 0 {
				pool = spaceEventPools[0]
			}
			nCount := min(scale.NotificationsPerMember, len(pool))
			memberNotifCounts[m] = nCount
			if nCount > maxPoolN {
				maxPoolN = nCount
			}
		}
		for k := 0; k < maxPoolN; k++ {
			for m := 0; m < scale.Members; m++ {
				if k >= memberNotifCounts[m] {
					continue
				}
				mid := memberIDs[m]
				sp := m % scale.Spaces
				pool := spaceEventPools[sp]
				if len(pool) == 0 {
					pool = spaceEventPools[0]
				}
				offset := (m * 17) % len(pool)
				ref := pool[(offset+k)%len(pool)]
				ts := benchBaseTime.Add(time.Duration(k)*time.Minute + time.Duration(m)*time.Millisecond)
				nid := rng.nextUUIDv7(ts).String()
				var readAt any
				// ~25% unread, ~75% read
				if k%4 != 0 {
					readAt = ts.Add(15 * time.Minute)
				}
				notifHeaderCopy.addBuffered(tenantID, nid, mid, "followed_work_item", ts, ts, ref.eventID, int32(1), readAt)
				notifFollowerCopy.addBuffered(tenantID, nid, mid, "followed_work_item", projectIDs[ref.projectIdx], ref.recordID, ref.eventID, "work_item.status_changed")
				if len(notifHeaderCopy.rows) >= 25_000 {
					if err := flushNotifs(); err != nil {
						return err
					}
				}
			}
			if k%200 == 0 {
				mem.sample()
			}
		}
		if err := flushNotifs(); err != nil {
			return err
		}
		markPhase("notifications")
		mem.sample()

		// 9. Panorama view, project view, metric board (10 charts), and automation rules
		if err := seedAnalyticsAndAutomation(ctx, pgxConn, rng, tenantID, memberIDs[0], instID, spaceIDs[0], projectIDs, scale); err != nil {
			return err
		}
		markPhase("analytics_and_automation")
		if err := seedBenchTree(ctx, pgxConn, proto, tenantID, projectIDs[0], memberIDs[0], m.treeShape(), planRootRecordID, detailRecordID); err != nil {
			return fmt.Errorf("seed tree and schedule fixture: %w", err)
		}
		markPhase("tree_and_schedule")
		return nil
	})
}

func seedAnalyticsAndAutomation(ctx context.Context, conn *pgx.Conn, rng *seedRNG, tenantID, adminID, instID, space0 string, projectIDs []string, scale Scale) error {
	// A. Panorama view with scale.PanoramaSources sources + mapped columns
	srcCount := min(scale.PanoramaSources, len(projectIDs))
	sources := make([]viewsmodel.PanoramaViewSource, srcCount)
	prioMaps := make([]viewsmodel.PanoramaViewColumnMapping, srcCount)
	catMaps := make([]viewsmodel.PanoramaViewColumnMapping, srcCount)
	scoreMaps := make([]viewsmodel.PanoramaViewColumnMapping, srcCount)
	for i := 0; i < srcCount; i++ {
		pid := projectIDs[i]
		sources[i] = viewsmodel.PanoramaViewSource{ProjectID: pid, TypeID: "requirement"}
		prioMaps[i] = viewsmodel.PanoramaViewColumnMapping{ProjectID: pid, TypeID: "requirement", FieldID: "requirement_priority"}
		catMaps[i] = viewsmodel.PanoramaViewColumnMapping{ProjectID: pid, TypeID: "requirement", FieldID: "requirement_category"}
		scoreMaps[i] = viewsmodel.PanoramaViewColumnMapping{ProjectID: pid, TypeID: "requirement", FieldID: "requirement_score"}
	}
	panoramaID := "bench-panorama-view"
	panoramaSettings := map[string]any{
		"scope":      "condition",
		"name":       "Bench Panorama View",
		"spaceId":    space0,
		"visibility": "shared",
		"sort":       "created_desc",
		"sources":    sources,
		"columns": []viewsmodel.PanoramaViewColumn{
			{ID: "col_priority", Name: "优先级", Mappings: prioMaps, OperationsKind: "select"},
			{ID: "col_category", Name: "需求分类", Mappings: catMaps, OperationsKind: "select"},
			{ID: "col_score", Name: "价值分", Mappings: scoreMaps, OperationsKind: "number"},
		},
		"columnKinds": map[string]string{
			"col_priority": "select",
			"col_category": "select",
			"col_score":    "number",
		},
	}
	panoramaSettingsJSON, err := json.Marshal(panoramaSettings)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx,
		`INSERT INTO panorama_views (tenant_id, space_id, id, created_by_member_id, visibility, revision, settings, access_mode, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, 'shared', 1, $5::jsonb, 'space', $6, $6)`,
		tenantID, space0, panoramaID, adminID, string(panoramaSettingsJSON), benchBaseTime); err != nil {
		return fmt.Errorf("insert panorama view: %w", err)
	}

	// Panorama metric charts (2D grouped pivot + bar)
	insertChart := func(ownerKind string, panID, projID, pvID any, boardID any, name string, query viewsmodel.PanoramaMetricQueryInput, display viewsmodel.MetricChartDisplay, boardSettings any) error {
		query.Object = "work_item"
		qJSON, err := json.Marshal(query)
		if err != nil {
			return err
		}
		dJSON, err := json.Marshal(display)
		if err != nil {
			return err
		}
		var bsJSON any
		if boardSettings != nil {
			raw, err := json.Marshal(boardSettings)
			if err != nil {
				return err
			}
			bsJSON = string(raw)
		}
		cid := rng.nextUUIDv7(benchBaseTime)
		_, err = conn.Exec(ctx,
			`INSERT INTO metric_charts
			 (tenant_id, id, owner_kind, panorama_view_id, project_id, project_view_id, metric_board_id,
			  name, revision, query_definition, display, board_settings, update_mode, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9::jsonb, $10::jsonb, $11::jsonb, 'live', $12, $12)`,
			tenantID, cid, ownerKind, panID, projID, pvID, boardID, name, string(qJSON), string(dJSON), bsJSON, benchBaseTime)
		return err
	}

	if err := insertChart("panorama_view", panoramaID, nil, nil, nil, "Panorama 2D Category x Priority Pivot",
		viewsmodel.PanoramaMetricQueryInput{
			Dimensions: []viewsmodel.PanoramaMetricDimension{
				{Kind: "column", ColumnID: "col_category"},
				{Kind: "column", ColumnID: "col_priority"},
			},
			Measures: []viewsmodel.PanoramaMetricMeasure{
				{ID: "total", Operation: "count"},
			},
		},
		viewsmodel.MetricChartDisplay{
			Type:       "pivot",
			Dimensions: []int{0, 1},
			MeasureIDs: []string{"total"},
			Pivot:      &viewsmodel.MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}},
		}, nil); err != nil {
		return fmt.Errorf("insert panorama chart 1: %w", err)
	}
	if err := insertChart("panorama_view", panoramaID, nil, nil, nil, "Panorama 2D Category x Priority Score",
		viewsmodel.PanoramaMetricQueryInput{
			Dimensions: []viewsmodel.PanoramaMetricDimension{
				{Kind: "column", ColumnID: "col_category"},
				{Kind: "column", ColumnID: "col_priority"},
			},
			Measures: []viewsmodel.PanoramaMetricMeasure{
				{ID: "total", Operation: "count"},
				{ID: "sum_score", Operation: "sum", ColumnID: "col_score"},
			},
		},
		viewsmodel.MetricChartDisplay{
			Type:       "bar",
			Dimensions: []int{0, 1},
			MeasureIDs: []string{"total", "sum_score"},
		}, nil); err != nil {
		return fmt.Errorf("insert panorama chart 2: %w", err)
	}

	// B. Project View (mode=metrics) + 3 Charts on Largest Project (proj-0000)
	proj0 := projectIDs[0]
	pvID := "bench-project-view"
	pvSettings := map[string]any{
		"scope":            "condition",
		"name":             "Bench Requirements Metrics View",
		"typeId":           "requirement",
		"mode":             "metrics",
		"visibility":       "shared",
		"criteriaAudience": "view_readers",
		"columns":          []string{"requirement_priority", "requirement_category", "requirement_score"},
	}
	pvSettingsJSON, err := json.Marshal(pvSettings)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx,
		`INSERT INTO project_views (tenant_id, project_id, id, created_by_member_id, visibility, revision, settings, access_mode, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, 'shared', 1, $5::jsonb, 'project', $6, $6)`,
		tenantID, proj0, pvID, adminID, string(pvSettingsJSON), benchBaseTime); err != nil {
		return fmt.Errorf("insert project view: %w", err)
	}
	pvCharts := []struct {
		name    string
		query   viewsmodel.PanoramaMetricQueryInput
		display viewsmodel.MetricChartDisplay
	}{
		{
			name: "PV-01 Count by Priority",
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}},
				Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "total", Operation: "count"}},
			},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"total"}},
		},
		{
			name: "PV-02 Priority x Category",
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{
					{Kind: "column", ColumnID: "requirement_priority"},
					{Kind: "column", ColumnID: "requirement_category"},
				},
				Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "total", Operation: "count"}},
			},
			display: viewsmodel.MetricChartDisplay{
				Type: "pivot", Dimensions: []int{0, 1}, MeasureIDs: []string{"total"},
				Pivot: &viewsmodel.MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}},
			},
		},
		{
			name: "PV-03 Score Sum & Avg by Category",
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_category"}},
				Measures: []viewsmodel.PanoramaMetricMeasure{
					{ID: "sum_score", Operation: "sum", ColumnID: "requirement_score"},
					{ID: "avg_score", Operation: "avg", ColumnID: "requirement_score"},
				},
			},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"sum_score", "avg_score"}},
		},
	}
	for _, ch := range pvCharts {
		if err := insertChart("project_view", nil, proj0, pvID, nil, ch.name, ch.query, ch.display, nil); err != nil {
			return fmt.Errorf("insert project view chart %s: %w", ch.name, err)
		}
	}

	// C. Metric Board with 10 Charts on proj-0000
	boardID := rng.nextUUIDv7(benchBaseTime)
	if _, err := conn.Exec(ctx,
		`INSERT INTO metric_boards (tenant_id, id, space_id, project_id, name, filters, access_mode, revision, created_at, updated_at, created_by_member_id, updated_by_member_id)
		 VALUES ($1, $2, $3, $4, 'Bench Project Dashboard', '{}'::jsonb, 'project', 1, $5, $5, $6, $6)`,
		tenantID, boardID, space0, proj0, benchBaseTime, adminID); err != nil {
		return fmt.Errorf("insert metric board: %w", err)
	}
	projSource := viewsmodel.MetricBoardChartSource{
		Kind:      "project",
		ProjectID: proj0,
	}
	pvSource := viewsmodel.MetricBoardChartSource{
		Kind:      "project_view",
		ProjectID: proj0,
		ViewID:    pvID,
	}
	crossCount := min(5, len(projectIDs))
	crossSources := make([]viewsmodel.PanoramaViewSource, crossCount)
	crossPrioMaps := make([]viewsmodel.PanoramaViewColumnMapping, crossCount)
	for i := 0; i < crossCount; i++ {
		crossSources[i] = viewsmodel.PanoramaViewSource{ProjectID: projectIDs[i], TypeID: "requirement"}
		crossPrioMaps[i] = viewsmodel.PanoramaViewColumnMapping{ProjectID: projectIDs[i], TypeID: "requirement", FieldID: "requirement_priority"}
	}
	crossSource := viewsmodel.MetricBoardChartSource{
		Kind:    "cross_project",
		Sources: crossSources,
		Columns: []viewsmodel.PanoramaViewColumn{
			{ID: "col_priority", Name: "优先级", Mappings: crossPrioMaps, OperationsKind: "select"},
		},
	}

	boardCharts := []struct {
		name    string
		source  viewsmodel.MetricBoardChartSource
		query   viewsmodel.PanoramaMetricQueryInput
		display viewsmodel.MetricChartDisplay
	}{
		{
			name: "Board-01 Count by Priority", source: projSource,
			query:   viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}}, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "c", Operation: "count"}}},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"c"}},
		},
		{
			name: "Board-02 Count by Category", source: projSource,
			query:   viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_category"}}, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "c", Operation: "count"}}},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"c"}},
		},
		{
			name: "Board-03 Sum Score by Category", source: projSource,
			query:   viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_category"}}, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "s", Operation: "sum", ColumnID: "requirement_score"}}},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"s"}},
		},
		{
			name: "Board-04 Avg Score by Priority", source: projSource,
			query:   viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}}, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "a", Operation: "avg", ColumnID: "requirement_score"}}},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"a"}},
		},
		{
			name: "Board-05 Min Max Score by Priority", source: projSource,
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}},
				Measures: []viewsmodel.PanoramaMetricMeasure{
					{ID: "mn", Operation: "min", ColumnID: "requirement_score"},
					{ID: "mx", Operation: "max", ColumnID: "requirement_score"},
				},
			},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"mn", "mx"}},
		},
		{
			name: "Board-06 Priority x Category Pivot", source: projSource,
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}, {Kind: "column", ColumnID: "requirement_category"}},
				Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "c", Operation: "count"}},
			},
			display: viewsmodel.MetricChartDisplay{Type: "pivot", Dimensions: []int{0, 1}, MeasureIDs: []string{"c"}, Pivot: &viewsmodel.MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}}},
		},
		{
			name: "Board-07 Priority x Category Sum", source: projSource,
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}, {Kind: "column", ColumnID: "requirement_category"}},
				Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "s", Operation: "sum", ColumnID: "requirement_score"}},
			},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0, 1}, MeasureIDs: []string{"s"}},
		},
		{
			name: "Board-08 ProjectView Category Count", source: pvSource,
			query:   viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_category"}}, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "c", Operation: "count"}}},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"c"}},
		},
		{
			name: "Board-09 ProjectView Priority Avg", source: pvSource,
			query:   viewsmodel.PanoramaMetricQueryInput{Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "requirement_priority"}}, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "a", Operation: "avg", ColumnID: "requirement_score"}}},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0}, MeasureIDs: []string{"a"}},
		},
		{
			name: "Board-10 CrossProject Priority Count", source: crossSource,
			query: viewsmodel.PanoramaMetricQueryInput{
				Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "col_priority"}},
				Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "c", Operation: "count"}},
			},
			display: viewsmodel.MetricChartDisplay{Type: "bar", Dimensions: []int{0, 1}, MeasureIDs: []string{"c"}},
		},
	}
	for idx, ch := range boardCharts {
		bs := map[string]any{
			"source": ch.source,
			"layout": map[string]any{"x": (idx % 2) * 6, "y": (idx / 2) * 4, "w": 6, "h": 4},
		}
		if err := insertChart("metric_board", nil, nil, nil, boardID, ch.name, ch.query, ch.display, bs); err != nil {
			return fmt.Errorf("insert board chart %s: %w", ch.name, err)
		}
	}

	// D. Split the database-wide automation budget across tenant-local projects.
	autoCount := scale.AutomationProjects
	trigger1 := `{"eventType":"work_item.node_activated","typeId":"requirement","workflowId":"requirement-node-flow"}`
	actions1 := `[{"kind":"send_notification","recipients":[{"kind":"trigger_node_assignees"}],"notificationTemplate":{"title":"待处理节点：{{node}}","paragraphs":["{{workItem.title}} 已流转至你负责的节点。"]}}]`
	trigger2 := `{"eventType":"work_item.assignees_changed","typeId":"requirement"}`
	actions2 := `[{"kind":"send_notification","recipients":[{"kind":"record_assignees","addedOnly":true}],"notificationTemplate":{"title":"你被设为需求负责人","paragraphs":["你是 {{workItem.title}} 的新增负责人。"]}}]`

	for i := 0; i < autoCount; i++ {
		pid := projectIDs[i]
		var authID int64
		if err := conn.QueryRow(ctx,
			`SELECT authorization_id FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2 AND project_id = $3`,
			tenantID, instID, pid).Scan(&authID); err != nil {
			return fmt.Errorf("lookup automation auth id for %s: %w", pid, err)
		}
		for _, rule := range []struct {
			ruleID, presetID, name, trigger, actions string
		}{
			{fmt.Sprintf("rule-node-%04d", i), "notify-node-assignees", "节点流转后通知负责人", trigger1, actions1},
			{fmt.Sprintf("rule-assign-%04d", i), "notify-added-assignees", "工作项新增负责人通知", trigger2, actions2},
		} {
			if _, err := conn.Exec(ctx,
				`WITH rule AS (
					INSERT INTO automation_rules (tenant_id, project_id, id, current_revision) VALUES ($1, $2, $3, 1)
				)
				INSERT INTO automation_rule_revisions
				 (tenant_id, project_id, rule_id, revision, name, installation_id, authorization_id, enabled, trigger, condition_match, conditions, actions, start_position, created_by_member_id, created_at)
				 VALUES ($1, $2, $3, 1, $4, $5, $6, true, $7::jsonb, 'all', '[]'::jsonb, $8::jsonb, 0, $9, $10)`,
				tenantID, pid, rule.ruleID, rule.name, instID, authID, rule.trigger, rule.actions, adminID, benchBaseTime); err != nil {
				return fmt.Errorf("insert automation rule %s: %w", rule.ruleID, err)
			}
			if _, err := conn.Exec(ctx,
				`INSERT INTO automation_template_activations
				 (tenant_id, project_id, preset_id, project_config_revision, rule_id, activated_rule_revision)
				 VALUES ($1, $2, $3, 1, $4, 1)`,
				tenantID, pid, rule.presetID, rule.ruleID); err != nil {
				return fmt.Errorf("insert automation template activation %s: %w", rule.ruleID, err)
			}
			if _, err := conn.Exec(ctx,
				`INSERT INTO automation_rule_progress (tenant_id, project_id, rule_id, rule_revision, last_position)
				 VALUES ($1, $2, $3, 1, 0) ON CONFLICT DO NOTHING`,
				tenantID, pid, rule.ruleID); err != nil {
				return fmt.Errorf("insert automation rule progress %s: %w", rule.ruleID, err)
			}
		}
	}
	return nil
}

func collectRowCounts(ctx context.Context, db *sql.DB, tenantID string) (map[string]int64, error) {
	tables := []string{
		"tenant_members", "spaces", "space_access_policies", "projects", "records", "tasks",
		"task_dependencies", "record_links", "record_assignees", "record_followers",
		"record_node_attempts", "record_comments", "audit_events",
		"member_notifications", "member_follower_notifications",
		"panorama_views", "project_views", "metric_boards", "metric_charts",
		"cross_project_plan_dependencies", "automation_rules", "record_plan_revisions",
	}
	counts := make(map[string]int64, len(tables))
	for _, tbl := range tables {
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl+` WHERE tenant_id = $1`, tenantID).Scan(&n); err != nil {
			return nil, fmt.Errorf("count %s: %w", tbl, err)
		}
		counts[tbl] = n
	}
	var hierarchyLinks int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM record_links WHERE tenant_id=$1 AND hierarchy`, tenantID).Scan(&hierarchyLinks); err != nil {
		return nil, fmt.Errorf("count hierarchy links: %w", err)
	}
	counts["record_hierarchy_links"] = hierarchyLinks
	return counts, nil
}

func computeDatasetChecksum(ctx context.Context, db *sql.DB, tenantID string) (string, error) {
	h := sha256.New()
	queries := []string{
		`SELECT count(*)::text || '|' || COALESCE(min(id), '') || '|' || COALESCE(max(id), '') FROM tenant_members WHERE tenant_id = $1`,
		`SELECT count(*)::text || '|' || COALESCE(min(id), '') || '|' || COALESCE(max(id), '') FROM projects WHERE tenant_id = $1`,
		`SELECT count(*)::text || '|' || COALESCE(min(id::text), '') || '|' || COALESCE(max(id::text), '') || '|' || COALESCE(sum(octet_length(title))::text, '0') FROM records WHERE tenant_id = $1`,
		`SELECT count(*)::text || '|' || COALESCE(min(id::text), '') || '|' || COALESCE(max(id::text), '') FROM record_comments WHERE tenant_id = $1`,
		`SELECT count(*)::text || '|' || COALESCE(min(id), '') || '|' || COALESCE(max(id), '') FROM member_notifications WHERE tenant_id = $1`,
		`SELECT count(*)::text || '|' || COALESCE(min(id::text), '') || '|' || COALESCE(max(id::text), '') FROM metric_charts WHERE tenant_id = $1`,
		`SELECT count(*)::text || '|' || COALESCE(min(id), '') || '|' || COALESCE(max(id), '') FROM automation_rules WHERE tenant_id = $1`,
		`SELECT md5(COALESCE(string_agg(source_id::text || '>' || target_id::text, ',' ORDER BY source_id,target_id),'')) FROM record_links WHERE tenant_id = $1 AND hierarchy`,
		`SELECT md5(COALESCE(string_agg(record_id::text || ':' || node_schedules::text, ',' ORDER BY record_id,revision),'')) FROM record_plan_revisions WHERE tenant_id = $1`,
		`SELECT md5(COALESCE(string_agg(project_id || '/' || id || ':' || settings::text, ',' ORDER BY project_id,id),'')) FROM project_views WHERE tenant_id = $1`,
	}
	for _, q := range queries {
		var summary string
		if err := db.QueryRowContext(ctx, q, tenantID).Scan(&summary); err != nil {
			return "", fmt.Errorf("compute dataset checksum: %w", err)
		}
		h.Write([]byte(summary))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func nullableJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

func nullStr(s sql.NullString) any {
	if !s.Valid {
		return nil
	}
	return s.String
}

func nullInt32(n sql.NullInt32) any {
	if !n.Valid {
		return nil
	}
	return n.Int32
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
