-- Shared v1 is an immutable allowlist of #111 tables, views, sequences
-- and overloads plus the two B2 deployment views. Never infer permissions
-- from the live catalog. runtime_table_write_policy narrows append-only DML.
CREATE OR REPLACE VIEW runtime_service_grants_desired AS
WITH shared_v1(object_name, permissions) AS (
    SELECT unnest(ARRAY[
        'account_contacts', 'account_credential_audit_events', 'account_passwords',
        'account_sessions', 'account_setups', 'agent_attempts', 'agent_audits', 'agent_configs',
        'agent_limits', 'agent_questions', 'agent_receipts', 'agent_run_activities', 'agent_runs',
        'agent_runtimes', 'agent_usage', 'agents', 'application_access_tokens',
        'application_installations', 'application_management_audit', 'application_project_grants',
        'applications', 'audit_events', 'automation_collection_batches',
        'automation_deadline_occurrences', 'automation_deadline_series',
        'automation_dwell_occurrences', 'automation_record_date_values',
        'automation_record_node_dates', 'automation_rule_progress', 'automation_rule_revisions',
        'automation_rules', 'automation_runs', 'automation_template_activations',
        'background_job_leases', 'cross_project_node_start_jobs', 'cross_project_plan_date_rules',
        'cross_project_plan_dependencies', 'cross_project_plan_schedule_applications',
        'cross_space_event_authorizations', 'cross_space_flow_directions',
        'cross_space_node_sync_directions', 'cross_space_record_links', 'cross_space_relations',
        'cross_space_sync_directions', 'cross_space_sync_jobs', 'entity_types', 'event_outbox',
        'event_projection_counts', 'event_projection_inbox', 'event_projection_partition_offsets',
        'event_projection_quarantine', 'event_relay_queue', 'event_relay_streams',
        'event_subscriptions', 'event_webhook_deliveries', 'event_webhook_dispatch_progress',
        'field_defs', 'field_options', 'file_objects', 'file_quotas', 'file_uploads',
        'idempotency_keys', 'job_delivery_scopes', 'managed_logins', 'media_runs', 'media_staging',
        'member_access_tokens', 'member_agent_notifications', 'member_automation_notifications',
        'member_comment_mention_notifications', 'member_follower_notifications',
        'member_metric_digest_notifications', 'member_notifications',
        'member_record_import_notifications', 'member_review_issue_notifications', 'member_sessions',
        'member_space_access_notifications', 'metric_board_group_grants',
        'metric_board_member_grants', 'metric_boards', 'metric_chart_snapshot_streams',
        'metric_chart_snapshots', 'metric_charts', 'module_defs', 'notification_channel_deliveries',
        'notification_channels', 'panorama_view_group_grants', 'panorama_view_member_grants',
        'panorama_view_records', 'panorama_views', 'panorama_workload_view_pins', 'platform_admins',
        'platform_holiday_calendar_days', 'platform_holiday_calendars', 'project_config_revisions',
        'project_creation_idempotency', 'project_cross_project_date_rule_bindings',
        'project_cross_space_field_binding_revisions', 'project_cross_space_field_bindings',
        'project_definition_drafts', 'project_members', 'project_record_flows',
        'project_record_number_series', 'project_role_default_binding_members',
        'project_role_default_binding_revisions', 'project_template_drafts',
        'project_template_lifecycle_audit', 'project_template_project_bindings',
        'project_template_revisions', 'project_template_upgrade_drafts', 'project_templates',
        'project_type_detail_chart_ids', 'project_view_group_grants', 'project_view_member_grants',
        'project_view_records', 'project_views', 'project_workflow_upgrade_jobs',
        'project_workflow_upgrade_results', 'projects', 'record_assignees',
        'record_assignment_clocks', 'record_comment_mentions', 'record_comments',
        'record_field_clocks', 'record_file_bindings', 'record_followers', 'record_import_rows',
        'record_import_sessions', 'record_links', 'record_node_assignees', 'record_node_attempts',
        'record_node_intent_items', 'record_node_intents', 'record_node_personal_plan_revisions',
        'record_node_review_stamps', 'record_node_roster_stamps', 'record_node_task_bindings',
        'record_plan_activity_dependencies', 'record_plan_activity_durations',
        'record_plan_baselines', 'record_plan_draft_cells', 'record_plan_drafts',
        'record_plan_generated_deliverables', 'record_plan_pending_date_rules',
        'record_plan_revisions', 'record_plan_schedule_applications',
        'record_plan_template_date_rules', 'record_related_view_settings', 'record_review_issues',
        'record_role_assignments', 'record_workflow_migrations', 'records', 'relation_defs',
        'search_documents', 'search_recent_items', 'sign_in_tickets', 'sign_in_transactions',
        'space_access_policies', 'space_access_policy_approvers', 'space_access_request_recipients',
        'space_access_requests', 'space_audit_events', 'space_business_line_directories',
        'space_business_line_node_grant_revisions', 'space_business_line_node_grants',
        'space_business_lines', 'space_department_grant_revisions', 'space_department_grants',
        'space_event_outbox', 'space_members', 'spaces', 'task_dependencies',
        'task_template_applications', 'tasks', 'tenant_admins', 'tenant_department_ancestors',
        'tenant_department_members', 'tenant_departments', 'tenant_member_audit_events',
        'tenant_member_reporting_lines', 'tenant_members', 'tenant_organization_directories',
        'tenant_organization_directory_events', 'tenant_permission_group_departments',
        'tenant_permission_group_events', 'tenant_permission_group_members',
        'tenant_permission_groups', 'tenant_planning_team_departments',
        'tenant_planning_team_events', 'tenant_planning_team_members', 'tenant_planning_team_spaces',
        'tenant_planning_teams', 'tenant_work_calendar_revisions', 'tenants',
        'user_account_audit_events', 'users', 'work_item_type_reuse_components',
        'work_item_type_reuses', 'work_time_entries'
    ]), 'siud'
    UNION ALL
    SELECT unnest(ARRAY[
        'active_projects', 'active_spaces', 'runtime_object_privileges', 'runtime_schema_status',
        'runtime_service_grants', 'runtime_table_write_policy', 'space_effective_members',
        'tenant_permission_group_effective_members', 'tenant_planning_team_effective_members'
    ]), 's'
    UNION ALL
    SELECT unnest(ARRAY[
        'account_credential_audit_events_id_seq', 'application_management_audit_position_seq',
        'application_project_grants_authorization_id_seq', 'cross_project_node_start_jobs_id_seq',
        'event_outbox_position_seq', 'record_node_attempts_position_seq',
        'records_collection_position_seq', 'space_event_outbox_position_seq'
    ]), 'USAGE'
    UNION ALL
    SELECT unnest(ARRAY[
        'advance_record_node_attempt_stamps()',
        'advance_record_node_lifecycle_stamp()',
        'advance_record_node_roster_stamp()',
        'audit_user_account_lifecycle()',
        'automation_active_node_dwell_opened_at(jsonb)',
        'automation_collection_occurrence(jsonb, timestamp with time zone, timestamp with time zone, date, boolean)',
        'automation_extract_iso_date_attributes(jsonb)',
        'automation_extract_node_plan_dates(jsonb)',
        'capture_cross_space_event_authorizations(text, text, text, text)',
        'check_cross_space_link_project_endpoints()',
        'cross_space_candidate_field_condition_result(jsonb, text, text, text, jsonb)',
        'cross_space_candidate_path_mediators(text, text, text, uuid, text, text, text, jsonb, boolean)',
        'cross_space_candidate_scope_allows(jsonb, text, text, text)',
        'cross_space_candidate_scope_allows(jsonb, text, text, text, text, text, text, jsonb)',
        'cross_space_candidate_scope_allows(jsonb, text, text, text, text, text, text, jsonb, text, text, jsonb)',
        'customer_event_project_scopes_active(text, text, text, jsonb)',
        'enforce_account_setup_scope()',
        'enforce_immutable_account_owner()',
        'enforce_member_account_scope()',
        'enqueue_cross_project_node_start_jobs(text, text, uuid, text)',
        'parse_work_item_uuid(text)',
        'permission_group_space_allows(text, text, text, text, text)',
        'preserve_panorama_view_scope()',
        'preserve_project_view_scope()',
        'project_configuration_audit_allows(text, text)',
        'project_cross_space_customer_event(text, text, text, jsonb)',
        'project_customer_event(text, text, text, jsonb)',
        'project_customer_non_link_event(text, text, text, jsonb)',
        'project_customer_record_import_event(text, text, jsonb)',
        'project_customer_record_recycle_event(text, text, text, jsonb, boolean)',
        'project_customer_review_element_event(text, text, text, jsonb)',
        'project_customer_review_issue_event(text, text, jsonb)',
        'project_customer_single_project_event(text, text, text, jsonb)',
        'project_customer_work_item_event(text, text, text, jsonb)',
        'project_public_field_allows(text[], text[])',
        'project_public_record_allows(text, text, uuid, text, jsonb, text, text[], jsonb)',
        'project_public_record_type_allows(text, text[])',
        'project_record_audience_allows(text, text, uuid, text, jsonb, jsonb, text)',
        'project_record_audience_path_allows(text, text, uuid, text, jsonb, jsonb, text, uuid[])',
        'project_record_audience_path_allows_with_candidate(text, text, uuid, text, jsonb, jsonb, text, uuid[], boolean, text[], jsonb)',
        'project_record_is_participant(text, text, uuid, text, text)',
        'project_record_manager_audience_allows(text, text, uuid, text, text, jsonb, text[], jsonb)',
        'project_record_visibility_condition(jsonb, jsonb)',
        'project_record_visibility_rule_matches(jsonb, jsonb)',
        'project_scope_is_active(text, text)',
        'record_node_attempt_shared_facts(jsonb)',
        'reject_record_collection_position_change()',
        'reject_record_number_series_identity_change()',
        'require_personal_account()',
        'revoke_credentials_for_disabled_account()',
        'rotate_node_intent_grant_stamp()',
        'rotate_plan_edge_mutation_stamp()',
        'set_core_entity_updated_at()',
        'set_project_template_draft_updated_at()',
        'set_tenant_member_updated_at()',
        'set_tenant_profile_updated_at()',
        'set_user_profile_updated_at()',
        'space_audit_actor_is_local(jsonb)',
        'subscription_customer_event(text, text, text, jsonb, text)',
        'sync_record_assignment_clock()',
        'sync_record_field_clocks()',
        'touch_record_header_clock()'
    ]), 'x'
), shared_added(object_name, permissions, release) AS (
    -- Tables of later migrations with the release of aster_runtime in
    -- grants.go that grants them first.
    VALUES
        ('member_notification_preferences', 'siud', 2),
        ('member_personal_notifications', 'siud', 2),
        ('record_batches', 'siud', 2),
        ('record_exports', 'siud', 2),
        ('connection_sign_ins', 'siud', 3),
        ('external_identities', 'siud', 3),
        ('identity_audit_events', 'siud', 3),
        ('identity_connections', 'siud', 3),
        ('tenant_sign_in_policies', 'siud', 3),
        ('member_work_times', 'siud', 4),
        ('identity_messages', 'siud', 5),
        ('verification_challenges', 'siud', 5),
        ('invitation_role_jobs', 'siud', 6),
        ('tenant_invitations', 'siud', 6),
        ('metric_status_span_progress', 'siud', 7),
        ('metric_work_item_status_spans', 'siud', 7),
        ('platform_settings', 'siud', 8),
        ('tenant_domains', 'siud', 9),
        ('tenant_emergency_accounts', 'siud', 9),
        ('sprint_scope_entries', 'siud', 10),
        ('record_moves', 'siud', 11),
        ('record_presets', 'siud', 12),
        ('record_comment_files', 'siud', 13),
        ('record_comment_reactions', 'siud', 13),
        ('member_project_access_notifications', 'siud', 14),
        ('project_access_requests', 'siud', 14),
        ('record_development_links', 'siud', 15),
        ('event_outbox_v2', 'si', 16),
        ('event_relay_queue_v2', 'si', 16),
        ('event_relay_streams_v2', 'siu', 16),
        ('event_log_positions', 'si', 17),
        ('event_log_streams', 'siu', 17),
        ('message_outbox', 'si', 17),
        ('message_quarantine', 's', 17),
        ('message_relay_queue', 'si', 17),
        ('message_relay_streams', 'siu', 17)
), shared_roles(role_name) AS (
    SELECT 'aster_runtime'::text
    UNION ALL
    -- Match the bootstrap view's runtime_active_grants.role_name collation.
    SELECT rolname::text COLLATE "default" FROM pg_roles WHERE starts_with(rolname, 'ones_rt_')
), manifests AS (
    SELECT role_name, object_name, owner_service, permissions, task, grants_checksum, lock_column,
           role_name AS version_key, 1 AS release
    FROM runtime_service_grants
    UNION ALL
    SELECT r.role_name, s.object_name, '', s.permissions, '', NULL, NULL, 'aster_runtime', s.release
    FROM shared_roles r CROSS JOIN (SELECT *, 1 AS release FROM shared_v1 UNION ALL TABLE shared_added) s
), versions AS (
    SELECT key, value FROM jsonb_each($versions${}$versions$::jsonb)
)
SELECT m.role_name, m.object_name, m.owner_service, m.permissions, m.task,
       coalesce(m.grants_checksum, v.value->>'checksum') AS role_grants_checksum, m.lock_column,
       (v.value->>'version')::bigint AS grants_version,
       (v.value->>'minimum')::bigint AS min_compatible_grants_version
FROM manifests m LEFT JOIN versions v ON v.key = m.version_key
WHERE m.release <= coalesce((v.value->>'version')::bigint, 1);
