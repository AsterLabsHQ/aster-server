package archguard

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

// These rules are independent of the generated inventory. Rebuilding a report
// cannot authorize a new referential write, trigger effect or bootstrap write.
func checkOwnership(inventory archmap.SQLInventory, registry writeRegistry) error {
	return errors.Join(
		checkForeignKeys(inventory.ForeignKeys),
		checkTriggerWrites(inventory.Triggers, registry),
		checkMaintenance(inventory.WritePaths, registry.owners),
	)
}

func checkForeignKeys(keys []archmap.SQLForeignKey) error {
	// Match both sets of columns in order. All approved keys are nondeferrable.
	const (
		noAction      = "no action / no action"
		deleteCascade = "cascade / no action"
		updateCascade = "no action / cascade"
		bothCascade   = "cascade / cascade"
	)
	approved := make(map[string]string)
	require := func(action, parent string, children ...string) {
		for _, child := range children {
			approved[child+" -> "+parent] = action
		}
	}
	// Removing a member must leave assignment cleanup to the owning commands.
	assignments := map[string]string{
		"record_assignees":        "task_assignees_tenant_id_project_id_member_id_fkey",
		"record_node_assignees":   "record_node_assignees_tenant_id_project_id_member_id_fkey",
		"record_role_assignments": "record_role_assignments_tenant_id_project_id_member_id_fkey",
	}
	for table := range assignments {
		require(noAction, "definition.project_members(tenant_id,project_id,member_id)",
			"workitem."+table+"(tenant_id,project_id,member_id)")
	}

	// Cross-owner cascades grouped by parent key.
	require(deleteCascade, "workitem.records(tenant_id,project_id,id)",
		"automation.automation_record_node_dates(tenant_id,project_id,record_id)",
		"planning.cross_project_node_start_jobs(tenant_id,project_id,record_id)",
		"planning.record_plan_activity_durations(tenant_id,project_id,record_id)",
		"planning.record_plan_baselines(tenant_id,project_id,record_id)",
		"planning.record_plan_drafts(tenant_id,project_id,record_id)",
		"planning.record_plan_generated_deliverables(tenant_id,project_id,deliverable_id)",
		"planning.record_plan_generated_deliverables(tenant_id,project_id,source_id)",
		"planning.record_plan_pending_date_rules(tenant_id,project_id,record_id)",
		"planning.record_plan_revisions(tenant_id,project_id,record_id)",
		"planning.record_plan_schedule_applications(tenant_id,project_id,record_id)",
		"review.record_review_issues(tenant_id,project_id,issue_record_id)",
		"views.record_related_view_settings(tenant_id,project_id,record_id)")
	require(deleteCascade, "planning.record_plan_revisions(tenant_id,project_id,record_id,revision)",
		"automation.automation_record_node_dates(tenant_id,project_id,record_id,plan_revision)")
	require(deleteCascade, "eventkit.event_outbox(event_id)",
		"crossspace.cross_space_event_authorizations(event_id)")
	require(deleteCascade, "definition.projects(tenant_id,id)",
		"crossspace.project_cross_space_field_binding_revisions(tenant_id,project_id)",
		"importexport.record_import_sessions(tenant_id,project_id)",
		"planning.cross_project_plan_schedule_applications(tenant_id,initiating_project_id)",
		"planning.project_cross_project_date_rule_bindings(tenant_id,project_id)",
		"search.search_documents(tenant_id,project_id)",
		"search.search_recent_items(tenant_id,project_id)",
		"workitem.project_role_default_binding_revisions(tenant_id,project_id)",
		"workitem.record_node_intents(tenant_id,project_id)")
	require(deleteCascade, "openplatform.application_installations(tenant_id,id,application_id)",
		"importexport.record_import_sessions(tenant_id,actor_installation_id,actor_application_id)")
	require(deleteCascade, "identity.tenant_members(tenant_id,id)",
		"importexport.record_import_sessions(tenant_id,actor_member_id)",
		"search.search_recent_items(tenant_id,member_id)",
		"views.metric_board_member_grants(tenant_id,member_id)",
		"views.panorama_view_member_grants(tenant_id,member_id)",
		"views.panorama_workload_view_pins(tenant_id,member_id)",
		"workitem.record_comment_mentions(tenant_id,member_id)")
	require(deleteCascade, "importexport.record_import_sessions(tenant_id,project_id,id)",
		"notification.member_record_import_notifications(tenant_id,project_id,import_id)")
	require(deleteCascade, "review.record_review_issues(tenant_id,project_id,issue_record_id)",
		"notification.member_review_issue_notifications(tenant_id,project_id,issue_record_id)")
	require(deleteCascade, "identity.tenants(id)",
		"planning.cross_project_plan_schedule_applications(tenant_id)",
		"platform.background_job_leases(tenant_id)",
		"platform.job_delivery_scopes(tenant_id)",
		"search.search_documents(tenant_id)")
	require(deleteCascade, "workitem.record_node_attempts(tenant_id,project_id,record_id,node_id,attempt)",
		"review.record_node_review_stamps(tenant_id,project_id,record_id,node_id,attempt)",
		"review.record_review_issues(tenant_id,project_id,source_record_id,source_node_id,source_node_attempt)")
	require(deleteCascade, "identity.tenant_permission_groups(tenant_id,id)",
		"views.metric_board_group_grants(tenant_id,group_id)",
		"views.panorama_view_group_grants(tenant_id,group_id)",
		"views.project_view_group_grants(tenant_id,group_id)")
	require(deleteCascade, "definition.project_members(tenant_id,project_id,member_id)",
		"views.metric_board_member_grants(tenant_id,project_id,member_id)",
		"views.project_view_member_grants(tenant_id,project_id,member_id)",
		"workitem.project_role_default_binding_members(tenant_id,project_id,member_id)",
		"workitem.record_followers(tenant_id,project_id,member_id)")
	require(deleteCascade, "definition.spaces(tenant_id,id)",
		"views.metric_boards(tenant_id,space_id)",
		"views.panorama_views(tenant_id,space_id)")
	require(deleteCascade, "definition.projects(tenant_id,space_id,id)",
		"views.metric_boards(tenant_id,space_id,project_id)")
	require(deleteCascade, "workitem.records(tenant_id,project_id,type_id,id)",
		"views.metric_chart_snapshot_streams(tenant_id,anchor_project_id,anchor_type_id,anchor_record_id)")
	require(deleteCascade, "definition.entity_types(tenant_id,project_id,id)",
		"views.project_type_detail_chart_ids(tenant_id,project_id,type_id)")
	require(updateCascade, "definition.relation_defs(tenant_id,project_id,id,source_type_id,target_type_id,hierarchy)",
		"workitem.record_links(tenant_id,project_id,relation_id,source_type_id,target_type_id,hierarchy)")
	require(bothCascade, "workitem.records(tenant_id,project_id,type_id,id)",
		"automation.automation_record_date_values(tenant_id,project_id,type_id,record_id)")

	// Only the attribution column is cleared on member deletion.
	nullable := func(child, column string) {
		require("set null / no action ("+column+")", "identity.tenant_members(tenant_id,id)",
			child+"(tenant_id,"+column+")")
	}
	nullable("planning.record_plan_baselines", "created_by_member_id")
	nullable("review.record_review_issues", "raised_by_member_id")
	nullable("views.metric_boards", "created_by_member_id")
	nullable("views.metric_boards", "deleted_by_member_id")
	nullable("views.metric_boards", "updated_by_member_id")
	nullable("views.metric_chart_snapshots", "captured_by_member_id")
	nullable("views.metric_charts", "deleted_by_member_id")
	nullable("views.panorama_views", "deleted_by_member_id")
	nullable("views.project_views", "deleted_by_member_id")
	nullable("workitem.record_comments", "author_member_id")
	nullable("workitem.record_comments", "deleted_by_member_id")
	nullable("workitem.records", "deleted_by_member_id")
	require("set null / no action", "identity.users(id)",
		"planning.platform_holiday_calendars(updated_by_user_id)")
	require("set null / no action (element_record_id)", "planning.record_plan_generated_deliverables(tenant_id,project_id,deliverable_id)",
		"review.record_review_issues(tenant_id,project_id,element_record_id)")
	require("set null / no action (created_record_id)", "workitem.records(tenant_id,project_id,id)",
		"importexport.record_import_rows(tenant_id,project_id,created_record_id)")

	for _, key := range keys {
		ref := fmt.Sprintf("%s.%s(%s) -> %s.%s(%s)", key.Owner, key.Table, strings.Join(key.Columns, ","),
			key.ReferencedOwner, key.Referenced, strings.Join(key.ReferencedColumns, ","))
		action := key.OnDelete + " / " + key.OnUpdate
		if len(key.DeleteSets) > 0 {
			action += " (" + strings.Join(key.DeleteSets, ",") + ")"
		}
		if want, ok := approved[ref]; ok {
			if key.Deferrability != "" {
				return fmt.Errorf("%s: %s must be NOT DEFERRABLE", key.Source, ref)
			}
			if name := assignments[key.Table]; name != "" && key.Constraint != name {
				return fmt.Errorf("%s: %s requires constraint %s", key.Source, ref, name)
			}
			if action != want {
				return fmt.Errorf("%s: %s: DELETE / UPDATE = %s, want %s", key.Source, ref, action, want)
			}
			delete(approved, ref)
			continue
		}
		if key.Owner != key.ReferencedOwner && key.MutatesRows() {
			return fmt.Errorf("%s: unapproved cross-owner action %s on %s", key.Source, action, ref)
		}
		switch key.Referenced {
		case "project_members", "tenant_members", "space_members":
			if action != noAction {
				return fmt.Errorf("%s: %s requires NO ACTION on delete and update", key.Source, ref)
			}
		}
	}
	for ref := range approved {
		return fmt.Errorf("missing required foreign key %s", ref)
	}
	return nil
}

func checkTriggerWrites(triggers []archmap.SQLTrigger, registry writeRegistry) error {
	// These shared helpers may only change NEW on their registered tables.
	expected := make(map[string]bool)
	require := func(function, tables string) {
		for _, table := range strings.Fields(tables) {
			expected[function+" on "+table] = true
		}
	}
	require("platform.set_core_entity_updated_at", `
		definition.project_templates definition.projects definition.space_business_lines definition.spaces
		identity.tenant_departments identity.tenant_permission_groups workitem.records
		views.metric_boards views.metric_charts views.panorama_views views.project_views`)
	require("authz.rotate_node_intent_grant_stamp", `
		definition.project_members definition.space_members identity.tenant_members identity.users workitem.records`)

	for _, trigger := range triggers {
		for _, target := range trigger.Writes {
			if registry.owners[target] != trigger.Owner {
				return fmt.Errorf("%s: trigger %s on %s cannot write %s across owners", trigger.Source, trigger.Name, trigger.Table, target)
			}
		}
		if trigger.FunctionOwner == trigger.Owner {
			continue
		}
		effect := trigger.FunctionOwner + "." + trigger.Function + " on " + trigger.Owner + "." + trigger.Table
		if !expected[effect] || trigger.Scope != "row" || !trigger.MutatesNew || len(registry.writes[trigger.Function]) != 0 ||
			!slices.Equal(trigger.Writes, []string{trigger.Table}) {
			return fmt.Errorf("%s: unapproved shared trigger effect %s", trigger.Source, effect)
		}
		delete(expected, effect)
	}
	for effect := range expected {
		return fmt.Errorf("missing shared trigger effect %s", effect)
	}
	return nil
}

func checkMaintenance(writes []archmap.SQLWritePath, owners map[string]string) error {
	// The schema package initializes several owners' data. Grant only the
	// exact operations at these sites, with no package-wide write exception.
	required := make(map[archmap.SQLWritePath]bool)
	expect := func(file, entry, function, op, tables string) {
		for _, table := range strings.Fields(tables) {
			required[archmap.SQLWritePath{Source: file, Entry: entry, Function: function, Operation: op, Table: table}] = true
		}
	}
	const schema = archmap.ActiveSchemaPath + "/"
	expect(schema+"demo.sql", "seed-demo", "SeedDemo", "insert", `
		tenants users tenant_members managed_logins account_passwords
		spaces space_access_policies projects project_config_revisions project_members space_members
		entity_types module_defs field_defs field_options relation_defs project_record_flows
		records tasks record_assignees record_links`)
	expect(schema+"demo.sql", "seed-demo", "SeedDemo", "update", "projects")
	expect(schema+"migrate.go", "seed-demo", "ensureFixtureTenantAdmin", "insert", "tenant_admins")
	expect(archmap.LedgerFile, "migrate", "install", "insert", "schema_migrations")
	expect("internal/data/planning/holiday_calendar.go", "migrate", "SeedBuiltinHolidayCalendars", "insert",
		"platform_holiday_calendars platform_holiday_calendar_days")

	for _, write := range writes {
		source := write.Source
		write.Source, _, _ = strings.Cut(source, ":")
		inSchema := strings.HasPrefix(write.Source, schema)
		if (inSchema || write.Entry == "migrate") && !required[write] {
			return fmt.Errorf("%s: unexpected maintenance write %s %s in %s", source, write.Operation, write.Table, write.Function)
		}
		if !inSchema {
			policy, ok := classifyPackage(path.Dir(write.Source))
			if !ok || policy.sql != SQLOwned || policy.owner != owners[write.Table] {
				return fmt.Errorf("%s: maintenance write to %s requires owner %s", source, write.Table, owners[write.Table])
			}
		}
		delete(required, write)
	}
	for write := range required {
		return fmt.Errorf("%s: missing maintenance write %s %s in %s", write.Source, write.Operation, write.Table, write.Function)
	}
	return nil
}
