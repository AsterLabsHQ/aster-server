package archmap

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"slices"
	"strings"
)

const (
	ServiceGrantsFile     = ActiveSchemaPath + "/service_grants.sql"
	ServiceExceptionsFile = "service-db-exceptions.md"
)

// GrantReports keeps the deployable manifest and its review table together.
type GrantReports struct {
	SQL        bytes.Buffer
	Exceptions bytes.Buffer
}

// ExceptionTasks annotates existing SQL effects. A task can never add a grant.
type ExceptionTasks struct {
	Writes      map[string]string `yaml:"writes"`
	Locks       map[string]string `yaml:"locks"`
	WriteTables map[string]string `yaml:"write_tables"`
	LockTables  map[string]string `yaml:"lock_tables"`
}

// The checked-in inventory is also the SQL installed by migrate. Provisioning
// and readiness therefore consume the same rows, including function overloads.
func WriteServiceGrants(output *GrantReports, inventory SQLInventory, owners map[string]string, direct map[string]RuntimeSQL, tasks map[string]ExceptionTasks) error {
	var rows, missing []string
	checksums := make(map[string]string)
	emit := func(digest hash.Hash, role, name, owner, modes, task, column string) {
		// A different lock column changes the effective UPDATE grant.
		fmt.Fprintf(digest, "%s\x00%s\x00", name, modes)
		if column != "" {
			fmt.Fprintf(digest, "%s\x00", column)
		}
		fields := []string{role, name, owner, modes, task}
		for i, v := range fields {
			fields[i] = "'" + strings.ReplaceAll(v, "'", "''") + "'"
		}
		lock := "NULL"
		if column != "" {
			lock = "'" + column + "'"
		}
		rows = append(rows, "    ("+strings.Join(fields, ", ")+", "+lock+")")
	}
	shared := sharedGrants()
	digest := sha256.New()
	for _, name := range sortedSQLNames(shared) {
		emit(digest, "aster_runtime", name, owners[name], shared[name], "", "")
	}
	checksums["aster_runtime"] = fmt.Sprintf("%x", digest.Sum(nil))
	usedLocks := make(map[string]bool)
	type edge struct{ source, kind, owner string }
	unused := make(map[edge]bool)
	for source, t := range tasks {
		for target := range t.Writes {
			unused[edge{source, "write", target}] = true
		}
		for table := range t.WriteTables {
			unused[edge{source, "write_table", table}] = true
		}
		for table := range t.LockTables {
			unused[edge{source, "lock_table", table}] = true
		}
		for target := range t.Locks {
			unused[edge{source, "lock", target}] = true
		}
	}
	report := &output.Exceptions
	fmt.Fprint(report, "# 服务数据库例外清单\n\n由 `cmd/archmap` 生成。按目标归属统计，每个账号每张表只计一次例外，写入与行锁可同时出现。基础设施、视图、函数另见[完整授权](../../internal/data/schema/service_grants.sql)。\n\n")
	fmt.Fprint(report, "S、I、U、D 分别表示 SELECT、INSERT、UPDATE、DELETE，L 表示锁定读取。含 L 且不含 U 时，UPDATE 仅限只能为 NULL 的 `runtime_lock` 列。任务编号见[架构门禁](architecture-guard.md#服务数据库授权)。\n")
	fmt.Fprint(report, "\n来源按 `internal/` 下的包、接收者和函数名列出，匿名函数归入外层函数。`SQL` 表示数据库函数，`VIEW` 表示传递行锁的视图。扫描从各节的 `cmd/<服务名>` 入口展开，也计入自有表允许操作触发的函数。已绑定但未调用的回调、同名同签名接口的其他实现、可达函数内不可达的闭包均可能多计。\n")
	for _, service := range sortedSQLNames(direct) {
		grants, sources, err := serviceGrants(inventory, owners, service, direct[service])
		if err != nil {
			return fmt.Errorf("%s: %w", service, err)
		}
		var own, read, exceptions, writes, locks int
		var detail strings.Builder
		role := "aster_" + service + "_runtime"
		digest := sha256.New()
		taskFor := func(kind, owner, table string, defaults, overrides map[string]string) string {
			if task, ok := overrides[table]; ok {
				delete(unused, edge{service, kind + "_table", table})
				return strings.TrimSpace(task)
			}
			delete(unused, edge{service, kind, owner})
			return strings.TrimSpace(defaults[owner])
		}
		t := tasks[service]
		for _, name := range sortedSQLNames(grants) {
			modes := grants[name]
			column := ""
			if strings.Contains(modes, "l") && !strings.Contains(modes, "u") {
				column = inventory.LockColumns[name]
				if !usedLocks[name] {
					if err := inventory.validateLockColumn(name, column); err != nil {
						return err
					}
					usedLocks[name] = true
				}
			}
			owner := owners[name]
			task := ""
			switch {
			case owner == "" || owner == PerServiceInfra:
			case owner == service:
				own++
			case modes == "s":
				read++
			default:
				exceptions++
				if strings.ContainsAny(modes, "iud") {
					writes++
					task = taskFor("write", owner, name, t.Writes, t.WriteTables)
					if task == "" {
						missing = append(missing, fmt.Sprintf("%s -> %s.%s write (%s)", service, owner, name, modes))
					}
				}
				if strings.Contains(modes, "l") {
					locks++
					lock := taskFor("lock", owner, name, t.Locks, t.LockTables)
					if lock == "" {
						missing = append(missing, fmt.Sprintf("%s -> %s.%s row lock", service, owner, name))
					}
					task = strings.TrimSpace(task + " " + lock)
				}
				fmt.Fprintf(&detail, "| `%s` | %s | %s | %s | `%s` |\n", name, owner, strings.ToUpper(modes), task, strings.Join(sortedUnique(sources[name]), "`、`"))
			}
			emit(digest, role, name, owner, modes, task, column)
		}
		checksums[role] = fmt.Sprintf("%x", digest.Sum(nil))
		fmt.Fprintf(report, "\n## %s\n\n本服务 %d 张，跨服务只读 %d 张，例外 %d 张（写入 %d 张，锁定读取 %d 张）。\n\n", service, own, read, exceptions, writes, locks)
		if exceptions > 0 {
			fmt.Fprint(report, "| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |\n| --- | --- | --- | --- | --- |\n", detail.String())
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("register db_exception_tasks in service-boundaries.yaml for:\n- %s", strings.Join(missing, "\n- "))
	}
	if len(unused) > 0 {
		var stale []string
		for item := range unused {
			stale = append(stale, item.source+" "+item.kind+" -> "+item.owner)
		}
		slices.Sort(stale)
		return fmt.Errorf("remove unused db_exception_tasks from service-boundaries.yaml and regenerate grants: %s", strings.Join(stale, ", "))
	}
	for _, table := range sortedSQLNames(inventory.LockColumns) {
		if !usedLocks[table] {
			return fmt.Errorf("unused db_lock_columns entry for %s", table)
		}
	}
	body := strings.Join(rows, ",\n") + "\n) AS grants(role_name, object_name, owner_service, permissions, task, lock_column);\n"
	header, err := json.Marshal(checksums)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(&output.SQL, `-- Generated by cmd/archmap. See docs/arch/architecture-guard.md.
-- s SELECT, i INSERT, u UPDATE, d DELETE, l row lock, x EXECUTE, USAGE on sequences.
CREATE OR REPLACE VIEW runtime_service_grants AS
SELECT role_name, object_name, owner_service, permissions, task,
       $checksums$%s$checksums$::jsonb ->> grants.role_name AS role_grants_checksum, lock_column
FROM (VALUES
%s`, header, body)
	if err != nil {
		return err
	}
	return validateServiceGrantsSQL(output.SQL.Bytes())
}

// The shared login has an explicit inventory, independent of which services
// happen to use an object. IDENTITY sequences and overloaded routines are
// named individually. Only the relay reads quarantined messages.
func sharedGrants() map[string]string {
	grants := map[string]string{
		"account_credential_audit_events":                 "si",
		"account_credential_audit_events_id_seq":          "USAGE",
		"active_projects":                                 "s",
		"active_spaces":                                   "s",
		"advance_record_node_attempt_stamps()":            "x",
		"advance_record_node_lifecycle_stamp()":           "x",
		"advance_record_node_roster_stamp()":              "x",
		"agent_audits":                                    "si",
		"agent_configs":                                   "si",
		"agent_receipts":                                  "si",
		"agent_run_activities":                            "si",
		"agent_usage":                                     "si",
		"application_management_audit":                    "si",
		"application_management_audit_position_seq":       "USAGE",
		"application_project_grants_authorization_id_seq": "USAGE",
		"audit_events":                                    "si",
		"audit_user_account_lifecycle()":                  "x",
		"automation_active_node_dwell_opened_at(jsonb)":   "x",
		"automation_collection_occurrence(jsonb, timestamp with time zone, timestamp with time zone, date, boolean)": "x",
		"automation_extract_iso_date_attributes(jsonb)":                                                              "x",
		"automation_extract_node_plan_dates(jsonb)":                                                                  "x",
		"automation_rule_revisions":                                                                                  "si",
		"capture_cross_space_event_authorizations(text, text, text, text)":                                           "x",
		"check_cross_space_link_project_endpoints()":                                                                 "x",
		"cross_project_node_start_jobs_id_seq":                                                                       "USAGE",
		"cross_space_candidate_field_condition_result(jsonb, text, text, text, jsonb)":                               "x",
		"cross_space_candidate_path_mediators(text, text, text, uuid, text, text, text, jsonb, boolean)":             "x",
		"cross_space_candidate_scope_allows(jsonb, text, text, text)":                                                "x",
		"cross_space_candidate_scope_allows(jsonb, text, text, text, text, text, text, jsonb)":                       "x",
		"cross_space_candidate_scope_allows(jsonb, text, text, text, text, text, text, jsonb, text, text, jsonb)":    "x",
		"cross_space_event_authorizations":                                                                           "si",
		"customer_event_project_scopes_active(text, text, text, jsonb)":                                              "x",
		"enforce_account_setup_scope()":                                                                              "x",
		"enforce_immutable_account_owner()":                                                                          "x",
		"enforce_member_account_scope()":                                                                             "x",
		"enqueue_cross_project_node_start_jobs(text, text, uuid, text)":                                              "x",
		"event_log_positions":                 "si",
		"event_log_streams":                   "siu",
		"event_outbox":                        "siu",
		"event_outbox_position_seq":           "USAGE",
		"message_outbox":                      "si",
		"message_relay_queue":                 "si",
		"member_notification_mail_deliveries": "siu",
		"message_relay_streams":               "siu",
		"parse_work_item_uuid(text)":          "x",
		"permission_group_space_allows(text, text, text, text, text)":                                                                    "x",
		"preserve_panorama_view_scope()":                                                                                                 "x",
		"preserve_project_view_scope()":                                                                                                  "x",
		"project_config_revisions":                                                                                                       "si",
		"project_configuration_audit_allows(text, text)":                                                                                 "x",
		"project_cross_space_customer_event(text, text, text, jsonb)":                                                                    "x",
		"project_customer_event(text, text, text, jsonb)":                                                                                "x",
		"project_customer_non_link_event(text, text, text, jsonb)":                                                                       "x",
		"project_customer_record_import_event(text, text, jsonb)":                                                                        "x",
		"project_customer_record_recycle_event(text, text, text, jsonb, boolean)":                                                        "x",
		"project_customer_review_element_event(text, text, text, jsonb)":                                                                 "x",
		"project_customer_review_issue_event(text, text, jsonb)":                                                                         "x",
		"project_customer_single_project_event(text, text, text, jsonb)":                                                                 "x",
		"project_customer_work_item_event(text, text, text, jsonb)":                                                                      "x",
		"project_public_field_allows(text[], text[])":                                                                                    "x",
		"project_public_record_allows(text, text, uuid, text, jsonb, text, text[], jsonb)":                                               "x",
		"project_public_record_type_allows(text, text[])":                                                                                "x",
		"project_record_audience_allows(text, text, uuid, text, jsonb, jsonb, text)":                                                     "x",
		"project_record_audience_path_allows(text, text, uuid, text, jsonb, jsonb, text, uuid[])":                                        "x",
		"project_record_audience_path_allows_with_candidate(text, text, uuid, text, jsonb, jsonb, text, uuid[], boolean, text[], jsonb)": "x",
		"project_record_flows": "si",
		"project_record_is_participant(text, text, uuid, text, text)":                                "x",
		"project_record_manager_audience_allows(text, text, uuid, text, text, jsonb, text[], jsonb)": "x",
		"project_record_visibility_condition(jsonb, jsonb)":                                          "x",
		"project_record_visibility_rule_matches(jsonb, jsonb)":                                       "x",
		"project_scope_is_active(text, text)":                                                        "x",
		"project_template_lifecycle_audit":                                                           "si",
		"project_template_revisions":                                                                 "si",
		"record_node_attempt_shared_facts(jsonb)":                                                    "x",
		"record_node_attempts_position_seq":                                                          "USAGE",
		"record_node_personal_plan_revisions":                                                        "si",
		"record_plan_revisions":                                                                      "si",
		"record_workflow_migrations":                                                                 "si",
		"records_collection_position_seq":                                                            "USAGE",
		"reject_record_collection_position_change()":                                                 "x",
		"reject_record_number_series_identity_change()":                                              "x",
		"require_personal_account()":                                                                 "x",
		"revoke_credentials_for_disabled_account()":                                                  "x",
		"rotate_node_intent_grant_stamp()":                                                           "x",
		"rotate_plan_edge_mutation_stamp()":                                                          "x",
		"runtime_object_privileges":                                                                  "s",
		"runtime_schema_status":                                                                      "s",
		"runtime_service_grants":                                                                     "s",
		"runtime_table_write_policy":                                                                 "s",
		"set_core_entity_updated_at()":                                                               "x",
		"set_project_template_draft_updated_at()":                                                    "x",
		"set_tenant_member_updated_at()":                                                             "x",
		"set_tenant_profile_updated_at()":                                                            "x",
		"set_user_profile_updated_at()":                                                              "x",
		"space_audit_actor_is_local(jsonb)":                                                          "x",
		"space_audit_events":                                                                         "si",
		"space_effective_members":                                                                    "s",
		"space_event_outbox":                                                                         "si",
		"space_event_outbox_position_seq":                                                            "USAGE",
		"subscription_customer_event(text, text, text, jsonb, text)":                                 "x",
		"sync_record_assignment_clock()":                                                             "x",
		"sync_record_field_clocks()":                                                                 "x",
		"tenant_member_audit_events":                                                                 "si",
		"tenant_organization_directory_events":                                                       "si",
		"tenant_permission_group_effective_members":                                                  "s",
		"tenant_permission_group_events":                                                             "si",
		"tenant_planning_team_effective_members":                                                     "s",
		"tenant_planning_team_events":                                                                "si",
		"tenant_work_calendar_revisions":                                                             "si",
		"touch_record_header_clock()":                                                                "x",
		"user_account_audit_events":                                                                  "si",
	}
	for _, table := range strings.Fields(`
    account_contacts account_passwords account_sessions account_setups agent_attempts
    agent_limits agent_questions agent_runs agent_runtimes agents application_access_tokens
    application_installations application_project_grants applications
    automation_collection_batches automation_deadline_occurrences automation_deadline_series
    automation_dwell_occurrences automation_record_date_values automation_record_node_dates
    automation_rule_progress automation_rules automation_runs automation_template_activations
    background_job_leases connection_sign_ins cross_project_node_start_jobs
    cross_project_plan_date_rules cross_project_plan_dependencies
    cross_project_plan_schedule_applications cross_space_flow_directions
    cross_space_node_sync_directions cross_space_record_links cross_space_relations
    cross_space_sync_directions cross_space_sync_jobs entity_types event_subscriptions
    event_webhook_deliveries event_webhook_dispatch_progress external_identities field_defs
    field_options file_objects file_quotas file_uploads idempotency_keys identity_audit_events
    identity_connections identity_messages invitation_role_jobs job_delivery_scopes
    managed_logins media_runs media_staging member_access_tokens member_agent_notifications
    member_automation_notifications member_comment_mention_notifications
    member_follower_notifications member_metric_digest_notifications
    member_notification_preferences member_notifications
    member_personal_notifications
    member_project_access_notifications member_record_import_notifications
    member_review_issue_notifications member_sessions member_space_access_notifications
    member_work_times metric_board_group_grants metric_board_member_grants metric_boards
    metric_chart_snapshot_streams metric_chart_snapshots metric_charts
    metric_status_span_progress metric_work_item_status_spans module_defs
    notification_channel_deliveries notification_channels panorama_view_group_grants
    panorama_view_member_grants panorama_view_records panorama_views panorama_workload_view_pins
    platform_admins platform_holiday_calendar_days platform_holiday_calendars platform_settings
    project_access_requests project_creation_idempotency
    project_cross_project_date_rule_bindings project_cross_space_field_binding_revisions
    project_cross_space_field_bindings project_definition_drafts project_members
    project_record_number_series project_role_default_binding_members
    project_role_default_binding_revisions project_template_drafts
    project_template_project_bindings project_template_upgrade_drafts project_templates
    project_type_detail_chart_ids project_view_group_grants project_view_member_grants
    project_view_records project_views project_workflow_upgrade_jobs
    project_workflow_upgrade_results projects record_assignees record_assignment_clocks
    record_batches record_comment_files record_comment_mentions record_comment_reactions
    record_comments record_development_links record_exports record_field_clocks
    record_file_bindings record_followers record_import_rows record_import_sessions record_links
    record_moves record_node_assignees record_node_attempts record_node_intent_items
    record_node_intents record_node_review_stamps record_node_roster_stamps
    record_node_task_bindings record_plan_activity_dependencies record_plan_activity_durations
    record_plan_baselines record_plan_draft_cells record_plan_drafts
    record_plan_generated_deliverables record_plan_pending_date_rules
    record_plan_schedule_applications record_plan_template_date_rules record_presets
    record_related_view_settings record_review_issues record_role_assignments records
    relation_defs search_documents search_recent_items sign_in_tickets sign_in_transactions
    space_access_policies space_access_policy_approvers space_access_request_recipients
    space_access_requests space_business_line_directories
    space_business_line_node_grant_revisions space_business_line_node_grants
    space_business_lines space_department_grant_revisions space_department_grants space_members
    spaces sprint_scope_entries task_dependencies task_template_applications tasks tenant_admins
    tenant_department_ancestors tenant_department_members tenant_departments tenant_domains
    tenant_emergency_accounts tenant_invitations tenant_member_reporting_lines tenant_members
    tenant_organization_directories tenant_permission_group_departments
    tenant_permission_group_members tenant_permission_groups tenant_planning_team_departments
    tenant_planning_team_members tenant_planning_team_spaces tenant_planning_teams
    tenant_sign_in_policies tenants users verification_challenges
    work_item_type_reuse_components work_item_type_reuses work_time_entries
 `) {
		grants[table] = "siud"
	}
	return grants
}

func serviceGrants(inventory SQLInventory, owners map[string]string, service string, direct RuntimeSQL) (map[string]string, map[string][]string, error) {
	// Expand all legitimate owner mutations, even when no current handler
	// performs them. The database may run a trigger on each of these paths.
	for table, owner := range owners {
		if owner != service {
			continue
		}
		direct.Reads = append(direct.Reads, table)
		for _, op := range []string{"insert", "update", "delete"} {
			if column, protected := inventory.writePolicy[table]; protected && (op == "delete" || op == "update" && column == "") {
				continue
			}
			direct.Writes = append(direct.Writes, SQLWrite{Operation: op, Table: table})
		}
	}
	effects, err := ExpandRuntimeSQL(inventory, direct)
	if err != nil {
		return nil, nil, err
	}
	views := indexSQLDependencies(inventory).views
	grants := map[string]string{"runtime_schema_status": "s"}
	for _, table := range effects.Reads {
		if _, view := views[table]; view || owners[table] != "" {
			grants[table] = "s"
		} else if table != "runtime_schema_status" {
			// FROM can name a sequence regardless of its spelling. A read
			// outside the registered tables and views must not disappear.
			return nil, nil, fmt.Errorf("unregistered runtime read %s; sequence privileges require manual registration", table)
		}
	}
	for _, write := range effects.Writes {
		table := write.Table
		if owners[table] == "" {
			return nil, nil, fmt.Errorf("unregistered runtime write %s", table)
		}
		if write.Operation == "lock" {
			return nil, nil, fmt.Errorf("LOCK TABLE %s requires explicit review", table)
		}
		if write.Operation != "insert" {
			grants[table] += "s"
		}
		grants[table] += write.Operation[:1]
	}
	for _, table := range effects.Locks {
		if owners[table] == "" {
			return nil, nil, fmt.Errorf("unregistered row lock %s", table)
		}
		grants[table] += "sl"
		// Each service gets its own copy of these tables, so that a row lock can
		// use the UPDATE privilege of an owner and needs no lock column.
		if owners[table] == PerServiceInfra {
			grants[table] += "u"
		}
	}
	for table, modes := range grants {
		if table == "schema_migrations" || table == "runtime_grant_checksums" {
			return nil, nil, fmt.Errorf("internal table %s cannot be granted to a runtime login", table)
		}
		if column, protected := inventory.writePolicy[table]; protected && (strings.Contains(modes, "d") || column == "" && strings.ContainsAny(modes, "ul")) {
			return nil, nil, fmt.Errorf("runtime_table_write_policy forbids requested privileges on %s", table)
		}
		grants[table] = ""
		for _, mode := range "siudl" {
			if strings.ContainsRune(modes, mode) {
				grants[table] += string(mode)
			}
		}
	}
	for _, fn := range inventory.Functions {
		if slices.Contains(effects.Routines, fn.Name) {
			// The inventory preserves parameter names. PostgreSQL oidvectortypes
			// identifies overloads by their argument types alone.
			args := strings.TrimSuffix(strings.TrimPrefix(fn.Signature, fn.Name+"("), ")")
			var types []string
			if args != "" {
				for _, arg := range strings.Split(args, ",") {
					_, typ, ok := strings.Cut(strings.TrimSpace(arg), " ")
					if !ok {
						return nil, nil, fmt.Errorf("expected named argument in %s", fn.Signature)
					}
					types = append(types, strings.ReplaceAll(typ, " [ ]", "[]"))
				}
			}
			grants[fn.Name+"("+strings.Join(types, ", ")+")"] = "x"
		}
	}
	return grants, effects.sources, nil
}

// Keep repeatable grants separate from the single baseline. A statement
// allowlist also excludes procedural blocks containing dynamic DDL.
func validateServiceGrantsSQL(source []byte) error {
	tokens, err := tokenizeSQL(string(source), 1)
	if err != nil {
		return fmt.Errorf("%s: %w", ServiceGrantsFile, err)
	}
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		stmt := tokens[start:end]
		start = end + 1
		switch {
		case len(stmt) == 0, sqlIs(stmt, 0, "grant"), sqlIs(stmt, 0, "revoke"),
			sqlIs(stmt, 0, "create", "view"), sqlIs(stmt, 0, "create", "or", "replace", "view"),
			sqlIs(stmt, 0, "insert"), sqlIs(stmt, 0, "update"), sqlIs(stmt, 0, "delete"), sqlIs(stmt, 0, "values"):
			continue
		default:
			return fmt.Errorf("%s:%d allows only grants, views and data. Move table DDL to %s", ServiceGrantsFile, stmt[0].line, ActiveBaselineSQL)
		}
	}
	return nil
}

// CheckServiceGrants reports each new privilege independently of withdrawals.
func CheckServiceGrants(current, generated []byte) error {
	if err := validateServiceGrantsSQL(current); err != nil {
		return err
	}
	current = bytes.ReplaceAll(current, []byte("\r\n"), []byte("\n"))
	if bytes.Equal(current, generated) {
		return nil
	}
	if err := validateServiceGrantsSQL(generated); err != nil {
		return err
	}
	edges := func(source []byte) map[string]bool {
		result := make(map[string]bool)
		for line := range strings.Lines(string(source)) {
			if !strings.HasPrefix(line, "    ('") {
				continue
			}
			fields := strings.Split(strings.TrimPrefix(line, "    ('"), "', '")
			if len(fields) < 5 {
				continue
			}
			if len(fields) == 6 {
				column, _, _ := strings.Cut(fields[5], "'")
				result[fields[0]+" UPDATE ("+column+") "+fields[1]] = true
			}
			if fields[3] == "USAGE" {
				result[fields[0]+" USAGE "+fields[1]] = true
				continue
			}
			for _, mode := range fields[3] {
				label := map[rune]string{'s': "SELECT", 'i': "INSERT", 'u': "UPDATE", 'd': "DELETE", 'l': "ROW LOCK", 'x': "EXECUTE"}[mode]
				result[fields[0]+" "+label+" "+fields[1]] = true
			}
		}
		return result
	}
	added := edges(generated)
	for key := range edges(current) {
		delete(added, key)
	}
	const refresh = "regenerate service_grants.sql with go run -mod=readonly ./cmd/archmap"
	if len(added) > 0 {
		return fmt.Errorf("new service privileges:\n- %s\n%s and explain each addition in the PR", strings.Join(sortedSQLNames(added), "\n- "), refresh)
	}
	return fmt.Errorf("service privileges reduced or inventory out of date; %s", refresh)
}
