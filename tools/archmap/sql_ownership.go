package archmap

import (
	"fmt"
	"slices"
	"strings"
)

// Ownership is explicit so a new table is never silently assigned a domain.
// A longitudinal slice may change a table's owner when it also moves its writes.
var tableOwnership = map[string]string{
	"identity": `
		tenants users user_contacts user_password_logins user_password_setups user_account_audit_events
		tenant_members tenant_admins platform_admins tenant_member_audit_events tenant_member_reporting_lines
		tenant_department_ancestors tenant_department_members tenant_departments
		tenant_organization_directories tenant_organization_directory_events
		tenant_permission_group_departments tenant_permission_group_members
		tenant_permission_group_events tenant_permission_groups
		member_access_tokens member_login_attempts member_oidc_identities
		member_oidc_session_revocations member_sessions
	`,
	"definition": `
		spaces projects space_audit_events entity_types field_defs field_options module_defs relation_defs
		project_config_revisions project_creation_idempotency project_definition_drafts project_members
		project_record_flows project_template_drafts project_template_lifecycle_audit
		project_template_revisions project_templates project_template_project_bindings project_template_upgrade_drafts
		project_workflow_upgrade_jobs project_workflow_upgrade_results
		space_access_policies space_access_policy_approvers space_access_request_recipients space_access_requests
		space_business_line_directories space_business_line_node_grant_revisions space_business_line_node_grants
		space_business_lines space_department_grant_revisions space_department_grants space_members
		work_item_type_reuses work_item_type_reuse_components
	`,
	"workitem": `
		records record_assignees record_followers record_comments record_links record_comment_mentions
		record_node_assignees record_node_attempts record_node_roster_stamps record_node_intents record_node_intent_items
		record_role_assignments record_workflow_migrations record_assignment_clocks record_field_clocks
		project_record_number_series project_role_default_binding_members project_role_default_binding_revisions
		project_attachments idempotency_keys
	`,
	"planning": `
		cross_project_node_start_jobs cross_project_plan_date_rules
		cross_project_plan_dependencies cross_project_plan_schedule_applications project_cross_project_date_rule_bindings
		record_node_personal_plan_revisions record_node_task_bindings record_plan_activity_dependencies record_plan_activity_durations
		record_plan_drafts record_plan_draft_cells record_plan_generated_deliverables record_plan_revisions
		record_plan_schedule_applications record_plan_template_date_rules record_plan_pending_date_rules record_plan_baselines
		task_dependencies task_template_applications tasks work_time_entries tenant_work_calendar_revisions
		tenant_planning_team_departments tenant_planning_team_members tenant_planning_team_events tenant_planning_team_spaces
		tenant_planning_teams platform_holiday_calendars platform_holiday_calendar_days
	`,
	"review": `
		record_node_review_stamps record_review_issues
	`,
	"crossspace": `
		cross_space_event_authorizations cross_space_flow_directions cross_space_node_sync_directions
		cross_space_record_links cross_space_relations cross_space_sync_directions cross_space_sync_jobs
		project_cross_space_field_binding_revisions project_cross_space_field_bindings
	`,
	"automation": `
		automation_collection_batches automation_deadline_occurrences automation_deadline_series
		automation_dwell_occurrences automation_record_date_values automation_record_node_dates automation_rule_progress
		automation_rule_revisions automation_rules automation_runs automation_template_activations
	`,
	"notification": `
		member_automation_notifications member_comment_mention_notifications member_metric_digest_notifications
		member_follower_notifications member_notifications member_space_access_notifications member_review_issue_notifications
		member_record_import_notifications notification_channels notification_channel_deliveries
	`,
	"openplatform": `
		application_access_tokens application_installations application_management_audit
		application_project_grants applications event_subscriptions event_webhook_deliveries event_webhook_dispatch_progress
	`,
	"importexport": `
		record_import_sessions record_import_rows
	`,
	"views": `
		metric_charts panorama_view_group_grants panorama_view_member_grants panorama_view_records
		panorama_views panorama_workload_view_pins project_view_group_grants project_view_member_grants
		project_view_records project_views record_related_view_settings metric_boards metric_board_member_grants
		metric_board_group_grants project_type_detail_chart_ids metric_chart_snapshot_streams metric_chart_snapshots
	`,
	"search": `
		search_documents search_recent_items
	`,
	"eventkit": "space_event_outbox event_outbox audit_events " + retiredEventTables,
}

// Table renames count as removing a frozen name and registering its replacement.
const retiredEventTables = `
	event_projection_counts event_projection_inbox event_projection_partition_offsets
	event_projection_quarantine event_relay_queue event_relay_streams
`

var addedEventTables = strings.Fields(`
	event_log_positions event_log_streams message_outbox message_relay_queue message_relay_streams
	message_inbox message_inbox_streams message_offsets message_quarantine
`)

func IsRetiredEventTable(name string) bool {
	return slices.Contains(strings.Fields(retiredEventTables), name)
}

func IsAddedEventTable(name string) bool {
	return slices.Contains(addedEventTables, name)
}

var activePlatformTables = []string{"runtime_grant_checksums", "background_job_leases", "job_delivery_scopes", "file_quotas", "file_uploads", "file_objects", "media_runs", "media_staging"}

var activeAgentTables = strings.Fields(
	"agent_attempts agent_audits agent_configs agent_limits agent_questions agent_receipts agent_run_activities agent_runs agent_runtimes agent_usage agents",
)

// IsActiveAgentTable checks the same ownership list used by the SQL inventory.
func IsActiveAgentTable(name string) bool {
	return slices.Contains(activeAgentTables, name)
}

var activeIdentityTables = strings.Fields(
	"managed_logins account_contacts account_passwords account_setups account_sessions sign_in_transactions sign_in_tickets account_credential_audit_events " +
		"connection_sign_ins external_identities identity_audit_events identity_connections tenant_sign_in_policies " +
		"identity_messages verification_challenges tenant_invitations platform_settings tenant_emergency_accounts tenant_domains",
)

var retiredIdentityTables = strings.Fields(
	"user_contacts user_password_logins user_password_setups member_login_attempts member_oidc_identities member_oidc_session_revocations",
)

var activeIdentityRoutines = strings.Fields(
	"enforce_immutable_account_owner enforce_member_account_scope enforce_account_setup_scope require_personal_account",
)

var retiredIdentityRoutines = strings.Fields(
	"revoke_sessions_for_disabled_oidc_binding touch_member_oidc_identity touch_user_contact",
)

var retiredIdentityTriggers = strings.Fields(
	"member_oidc_identities_touch member_oidc_identities_revoke_sessions user_contacts_touch",
)

var activeIdentityTriggerTiers = map[string]string{
	"account_owner_immutable": "A",
	"membership_scope":        "B",
	"setup_scope":             "B",
	"account_contact_scope":   "B",
	"platform_admin_scope":    "B",
	"account_session_scope":   "B",
}

func sqlTableOwners() (map[string]string, error) {
	owners := make(map[string]string)
	for owner, tables := range tableOwnership {
		for _, table := range strings.Fields(tables) {
			if previous := owners[table]; previous != "" {
				return nil, fmt.Errorf("table %s has two owners: %s and %s", table, previous, owner)
			}
			owners[table] = owner
		}
	}
	return owners, nil
}

// SQL routines may evaluate shared rules or act as database entry points.
// This owner is accountable for the rule; table write ownership remains independent.
var sqlRoutineGroups = map[string]string{
	"automation": `
		automation_active_node_dwell_opened_at automation_collection_occurrence
		automation_extract_iso_date_attributes automation_extract_node_plan_dates
		sync_automation_record_date_values sync_automation_record_node_dates
		sync_record_node_dwell_clock sync_record_status_dwell_clock
	`,
	"crossspace": `
		capture_cross_space_event_authorizations check_cross_space_link_project_endpoints
		cross_space_candidate_field_condition_result cross_space_candidate_path_mediators cross_space_candidate_scope_allows
	`,
	"eventkit": `
		customer_event_project_scopes_active enqueue_event_relay project_cross_space_customer_event
		project_customer_event project_customer_non_link_event project_customer_record_recycle_event
		project_customer_review_element_event project_customer_review_issue_event project_customer_record_import_event
		project_customer_single_project_event project_customer_work_item_event subscription_customer_event
	`,
	"planning": `
		enqueue_cross_project_node_start_jobs enqueue_cross_project_node_starts_from_attempt
		enqueue_cross_project_node_starts_from_task rotate_plan_edge_mutation_stamp
	`,
	"platform": `parse_work_item_uuid set_core_entity_updated_at`,
	"authz": `
		permission_group_space_allows project_public_record_type_allows project_public_record_allows project_public_field_allows
		project_record_audience_allows project_record_audience_path_allows project_record_audience_path_allows_with_candidate
		project_record_is_participant project_record_manager_audience_allows project_record_visibility_condition
		project_record_visibility_rule_matches project_scope_is_active rotate_node_intent_grant_stamp
	`,
	"views":        `preserve_panorama_view_scope preserve_project_view_scope`,
	"notification": `produce_space_access_result_notification produce_space_access_review_notifications`,
	"definition":   `project_configuration_audit_allows set_project_template_draft_updated_at space_audit_actor_is_local`,
	"workitem": `
		reject_record_collection_position_change reject_record_number_series_identity_change
		record_node_attempt_shared_facts advance_record_node_attempt_stamps advance_record_node_roster_stamp
		advance_record_node_lifecycle_stamp touch_record_header_clock sync_record_field_clocks sync_record_assignment_clock
	`,
	"identity": `
		revoke_credentials_for_disabled_account revoke_sessions_for_disabled_oidc_binding set_tenant_member_updated_at
		set_tenant_profile_updated_at set_user_profile_updated_at audit_user_account_lifecycle
		touch_member_oidc_identity touch_user_contact
	`,
	"search": `set_search_metadata_changed_at`,
}

var sqlTriggerTiers = map[string]string{
	"A": `
		member_oidc_identities_touch metric_charts_touch_updated_at panorama_views_preserve_scope panorama_views_touch_updated_at
		project_record_number_series_immutable_identity project_template_drafts_touch_updated_at project_templates_touch_updated_at
		project_views_preserve_scope project_views_touch_updated_at projects_touch_updated_at records_immutable_collection_position
		records_touch_updated_at space_business_lines_touch_updated_at spaces_touch_updated_at
		tenant_departments_touch_updated_at tenant_members_touch_updated_at tenant_permission_groups_touch_updated_at
		tenants_update_profile_timestamp user_contacts_touch users_update_profile_timestamp metric_boards_touch_updated_at
	`,
	"B": `
		task_dependencies_mutation_stamp record_plan_activity_dependencies_mutation_stamp
		cross_project_plan_dependencies_mutation_stamp cross_project_plan_date_rules_mutation_stamp
		cross_space_link_project_endpoints member_oidc_identities_revoke_sessions
		record_assignees_sync_assignment_clock record_role_assignments_sync_assignment_clock records_sync_field_clocks
		record_node_attempts_advance_stamps record_node_assignees_advance_stamp records_advance_node_lifecycle_stamp
		records_touch_header_clock users_revoke_credentials_on_disable users_audit_lifecycle
		users_rotate_node_intent_grant tenant_members_rotate_node_intent_grant project_members_rotate_node_intent_grant
		space_members_rotate_node_intent_grant records_rotate_node_intent_grant
	`,
	"C": `
		produce_space_access_review_notifications produce_space_access_result_notification
		cross_project_node_starts_after_node_completion cross_project_node_starts_after_task_change
		records_sync_automation_date_values record_plan_revisions_sync_automation_node_dates
		records_sync_status_dwell_clock record_node_attempts_sync_dwell_clock
		metric_boards_touch_search_metadata metric_charts_touch_search_metadata panorama_views_touch_search_metadata
		project_views_touch_search_metadata projects_touch_search_metadata
		relay_event_outbox_insert relay_space_event_outbox_insert
	`,
}

var sqlTriggerTierDescriptions = map[string]string{
	"A": "单表技术约束，保留在数据库层",
	"B": "授权、时间戳或版本安全护栏，写路径收敛前保留",
	"C": "跨域副作用或跨域语义投影，随对应切片移入用例或事件层",
}

// These wrappers had no callers after the Tier C triggers moved into Go.
// The frozen inventory still includes them for exact effect comparison.
const retiredTierCRoutines = `
	enqueue_cross_project_node_starts_from_attempt enqueue_cross_project_node_starts_from_task enqueue_event_relay
	produce_space_access_result_notification produce_space_access_review_notifications set_search_metadata_changed_at
	sync_automation_record_date_values sync_automation_record_node_dates sync_record_node_dwell_clock sync_record_status_dwell_clock
`
