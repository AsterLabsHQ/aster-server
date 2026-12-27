package bench

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

type prototypeEntityType struct {
	id, key, name    string
	isTask           bool
	position         int
	workflow         []byte
	visibility       string
	actionPolicy     []byte
	readGroupIDs     []string
	visibilityRules  []byte
	disabled         bool
	workTimeTracking string
	overallSchedule  []byte
}

type prototypeFieldDef struct {
	typeID, id, key, name string
	helpText              sql.NullString
	kind                  string
	position              int
	required              bool
	readRoleIDs           []string
	writeRoleIDs          []string
	readGroupIDs          []string
	writeGroupIDs         []string
	compoundChildren      []byte
	compoundLayout        sql.NullString
	formula               []byte
	helpLinks             []byte
}

type prototypeFieldOption struct {
	typeID, fieldID, id, label string
	position                   int
}

type prototypeModuleDef struct {
	id, typeID, name string
	position         int
	hidden           bool
	icon             sql.NullString
	defaultViewID    sql.NullString
	visibleGroupIDs  []string
}

type prototypeRelationDef struct {
	id, name, reverseName, sourceTypeID, targetTypeID string
	targetFieldID, targetOptionID                     sql.NullString
	sourceMax, targetMax                              sql.NullInt32
	hierarchy                                         bool
}

type prototypeRecordFlow struct {
	configRevision int64
	typeID         string
	flowKey        string
	snapshot       []byte
}

type prototypeConfigRevision struct {
	revision   int64
	snapshot   []byte
	definition []byte
}

type prototypeProjectConfig struct {
	entityTypes  []prototypeEntityType
	fieldDefs    []prototypeFieldDef
	fieldOptions []prototypeFieldOption
	moduleDefs   []prototypeModuleDef
	relationDefs []prototypeRelationDef
	revisions    []prototypeConfigRevision
	recordFlows  []prototypeRecordFlow
	activeRev    int64

	treeViewSettings, scheduleViewSettings []byte
}

// buildPrototypeProjectConfig uses the real definition.Service CreateProject(software) +
// SaveProjectDefinitionDraft + PublishProjectDefinitionDraft flow on a temporary tenant so
// every replicated project uses 100% business-validated schema rows and JSON snapshots, then
// truncates the temporary tenant before deterministic bulk seeding begins.
func buildPrototypeProjectConfig(ctx context.Context, db *sql.DB) (prototypeProjectConfig, error) {
	if err := truncateBenchTables(ctx, db); err != nil {
		return prototypeProjectConfig{}, err
	}
	tx := platformdb.NewTxManager(db)
	identities := identity.NewService(tx)
	created, err := identities.CreateTenant(ctx, identity.CreateTenantInput{
		Slug:       "bench-proto-tmp",
		Name:       "Bench Prototype",
		OwnerLogin: "benchproto",
		OwnerName:  "Bench Proto Admin",
	})
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("create prototype tenant: %w", err)
	}
	subject, err := authz.NewMemberSubject(created.TenantID, created.MemberID)
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("create prototype space actor: %w", err)
	}
	actor := definitionbiz.Actor{Subject: subject}
	definitions := benchmarkDefinition(tx, identities, benchmarkCrossSpace(db).Hooks())
	space, err := definitions.CreateSpace(ctx, actor, "Prototype Space")
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("create prototype space: %w", err)
	}
	project, err := definitions.CreateProject(ctx, actor, configmodel.CreateProjectInput{
		Name:       "Prototype Software",
		SpaceID:    space.ID,
		TemplateID: "software",
	})
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("create prototype project: %w", err)
	}
	draft, err := definitions.ProjectDefinitionDraft(ctx, actor, project.ID)
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("read prototype definition draft: %w", err)
	}
	def := draft.Configuration
	// Add custom number, select, and formula fields to requirement (for filtering, custom-field
	// sorting, panorama mappings, and metric aggregations) and restrict bug visibility to
	// participants so normal members and apps experience real permission filtering.
	def.Fields = append(def.Fields,
		configmodel.ProjectField{
			ID:   "requirement_score",
			Key:  "score",
			Name: "价值分",
			Kind: "number",
		},
		configmodel.ProjectField{
			ID:   "requirement_category",
			Key:  "category",
			Name: "需求分类",
			Kind: "select",
			Options: []crossspacemodel.CandidateFieldOption{
				{ID: "feature", Label: "新功能"},
				{ID: "enhancement", Label: "体验优化"},
				{ID: "tech_debt", Label: "技术债务"},
				{ID: "ops", Label: "运维保障"},
			},
		},
		configmodel.ProjectField{
			ID:   "requirement_weighted_score",
			Key:  "weighted_score",
			Name: "综合评分",
			Kind: "formula",
			Formula: &configmodel.FormulaDefinition{
				ResultKind: "number",
				Expression: configmodel.FormulaExpression{
					Op:      "field",
					FieldID: "requirement_score",
				},
			},
		},
	)
	for i := range def.Types {
		switch def.Types[i].ID {
		case "requirement":
			def.Types[i].FieldBindings = append(def.Types[i].FieldBindings,
				configmodel.ProjectFieldBinding{FieldID: "requirement_score"},
				configmodel.ProjectFieldBinding{FieldID: "requirement_category"},
				configmodel.ProjectFieldBinding{FieldID: "requirement_weighted_score"},
			)
		case "bug":
			def.Types[i].Visibility = "participants"
		}
	}
	addBenchTreeDefinition(&def)
	savedDraft, err := definitions.SaveProjectDefinitionDraft(ctx, actor, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision:            draft.Revision,
		BaseProjectRevision: draft.BaseProjectRevision,
		Configuration:       def,
	})
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("save prototype definition draft: %w", err)
	}
	preview, err := definitions.PreviewProjectDefinitionDraft(ctx, actor, project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision:            savedDraft.Revision,
		BaseProjectRevision: savedDraft.BaseProjectRevision,
	})
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("preview prototype definition draft: %w", err)
	}
	published, err := definitions.PublishProjectDefinitionDraft(ctx, actor, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision:            savedDraft.Revision,
		BaseProjectRevision: savedDraft.BaseProjectRevision,
		PreviewHash:         preview.PreviewHash,
	})
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("publish prototype definition draft: %w", err)
	}

	proto, err := readPrototypeProjectConfig(ctx, db, created.TenantID, project.ID, published.Revision)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	proto.treeViewSettings, proto.scheduleViewSettings, err = buildBenchTreeViewSettings(ctx, db, subject, project.ID)
	if err != nil {
		return prototypeProjectConfig{}, fmt.Errorf("build prototype tree and schedule views: %w", err)
	}
	if err := truncateBenchTables(ctx, db); err != nil {
		return prototypeProjectConfig{}, err
	}
	return proto, nil
}

func readPrototypeProjectConfig(ctx context.Context, db *sql.DB, tenantID, projectID string, activeRev int64) (prototypeProjectConfig, error) {
	proto := prototypeProjectConfig{activeRev: activeRev}
	pgMap := pgtype.NewMap()

	// entity_types
	rows, err := db.QueryContext(ctx, `SELECT id, key, name, is_task, "position", workflow, visibility,
		action_policy, read_group_ids, visibility_rules, disabled, work_time_tracking, overall_schedule
		FROM entity_types WHERE tenant_id = $1 AND project_id = $2 ORDER BY "position", id`, tenantID, projectID)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	for rows.Next() {
		var t prototypeEntityType
		if err := rows.Scan(&t.id, &t.key, &t.name, &t.isTask, &t.position, &t.workflow, &t.visibility,
			&t.actionPolicy, pgMap.SQLScanner(&t.readGroupIDs), &t.visibilityRules, &t.disabled, &t.workTimeTracking, &t.overallSchedule); err != nil {
			rows.Close()
			return prototypeProjectConfig{}, err
		}
		proto.entityTypes = append(proto.entityTypes, t)
	}
	rows.Close()

	// field_defs
	rows, err = db.QueryContext(ctx, `SELECT type_id, id, key, name, help_text, kind, "position", required,
		read_role_ids, write_role_ids, read_group_ids, write_group_ids, compound_children, compound_layout, formula, help_links
		FROM field_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id, "position", id`, tenantID, projectID)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	for rows.Next() {
		var f prototypeFieldDef
		if err := rows.Scan(&f.typeID, &f.id, &f.key, &f.name, &f.helpText, &f.kind, &f.position, &f.required,
			pgMap.SQLScanner(&f.readRoleIDs), pgMap.SQLScanner(&f.writeRoleIDs), pgMap.SQLScanner(&f.readGroupIDs), pgMap.SQLScanner(&f.writeGroupIDs),
			&f.compoundChildren, &f.compoundLayout, &f.formula, &f.helpLinks); err != nil {
			rows.Close()
			return prototypeProjectConfig{}, err
		}
		proto.fieldDefs = append(proto.fieldDefs, f)
	}
	rows.Close()

	// field_options
	rows, err = db.QueryContext(ctx, `SELECT type_id, field_id, id, label, "position"
		FROM field_options WHERE tenant_id = $1 AND project_id = $2 ORDER BY type_id, field_id, "position", id`, tenantID, projectID)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	for rows.Next() {
		var o prototypeFieldOption
		if err := rows.Scan(&o.typeID, &o.fieldID, &o.id, &o.label, &o.position); err != nil {
			rows.Close()
			return prototypeProjectConfig{}, err
		}
		proto.fieldOptions = append(proto.fieldOptions, o)
	}
	rows.Close()

	// module_defs
	rows, err = db.QueryContext(ctx, `SELECT id, type_id, name, "position", hidden, icon, default_view_id, visible_group_ids
		FROM module_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY "position", id`, tenantID, projectID)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	for rows.Next() {
		var m prototypeModuleDef
		if err := rows.Scan(&m.id, &m.typeID, &m.name, &m.position, &m.hidden, &m.icon, &m.defaultViewID, pgMap.SQLScanner(&m.visibleGroupIDs)); err != nil {
			rows.Close()
			return prototypeProjectConfig{}, err
		}
		proto.moduleDefs = append(proto.moduleDefs, m)
	}
	rows.Close()

	// relation_defs
	rows, err = db.QueryContext(ctx, `SELECT id, name, reverse_name, source_type_id, target_type_id,
		target_field_id, target_option_id, source_max, target_max, hierarchy
		FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 ORDER BY id`, tenantID, projectID)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	for rows.Next() {
		var rel prototypeRelationDef
		if err := rows.Scan(&rel.id, &rel.name, &rel.reverseName, &rel.sourceTypeID, &rel.targetTypeID,
			&rel.targetFieldID, &rel.targetOptionID, &rel.sourceMax, &rel.targetMax, &rel.hierarchy); err != nil {
			rows.Close()
			return prototypeProjectConfig{}, err
		}
		proto.relationDefs = append(proto.relationDefs, rel)
	}
	rows.Close()

	// project_config_revisions (only keep the final active revision normalized to revision=1)
	var snap, def []byte
	if err := db.QueryRowContext(ctx, `SELECT snapshot, definition FROM project_config_revisions
		WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`, tenantID, projectID, activeRev).Scan(&snap, &def); err != nil {
		return prototypeProjectConfig{}, err
	}
	var snapObj map[string]any
	if err := json.Unmarshal(snap, &snapObj); err != nil {
		return prototypeProjectConfig{}, err
	}
	snapObj["revision"] = 1
	normSnap, err := json.Marshal(snapObj)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	proto.revisions = []prototypeConfigRevision{{revision: 1, snapshot: normSnap, definition: def}}
	proto.activeRev = 1

	// project_record_flows for activeRev normalized to config_revision=1
	rows, err = db.QueryContext(ctx, `SELECT type_id, flow_key, snapshot
		FROM project_record_flows WHERE tenant_id = $1 AND project_id = $2 AND config_revision = $3 ORDER BY type_id, flow_key`,
		tenantID, projectID, activeRev)
	if err != nil {
		return prototypeProjectConfig{}, err
	}
	for rows.Next() {
		var fl prototypeRecordFlow
		fl.configRevision = 1
		if err := rows.Scan(&fl.typeID, &fl.flowKey, &fl.snapshot); err != nil {
			rows.Close()
			return prototypeProjectConfig{}, err
		}
		proto.recordFlows = append(proto.recordFlows, fl)
	}
	rows.Close()

	return proto, nil
}

func truncateBenchTables(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `TRUNCATE TABLE
		tenants, users, applications, user_account_audit_events,
		event_log_positions, event_log_streams,
		message_relay_queue, message_relay_streams, message_outbox,
		message_inbox, message_inbox_streams, message_quarantine, message_offsets
		RESTART IDENTITY CASCADE`)
	if err != nil {
		return fmt.Errorf("truncate benchmark tables: %w", err)
	}
	return nil
}
