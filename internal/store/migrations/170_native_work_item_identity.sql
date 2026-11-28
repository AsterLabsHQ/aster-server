-- Rebuild the work-item schema in a fresh development database.
LOCK TABLE projects IN SHARE MODE;

DO $empty_projects$
BEGIN
    IF EXISTS (SELECT 1 FROM projects) THEN
        RAISE EXCEPTION 'work-item schema rebuild requires an empty projects table';
    END IF;
END
$empty_projects$;

ALTER TABLE "automation_deadline_occurrences" DROP CONSTRAINT "automation_deadline_occurren_tenant_id_project_id_record__fkey1";
ALTER TABLE "automation_deadline_occurrences" DROP CONSTRAINT "automation_deadline_occurrenc_tenant_id_project_id_record__fkey";
ALTER TABLE "automation_deadline_series" DROP CONSTRAINT "automation_deadline_series_tenant_id_project_id_record_id__fkey";
ALTER TABLE "automation_deadline_series" DROP CONSTRAINT "automation_deadline_series_tenant_id_project_id_record_id_fkey";
ALTER TABLE "automation_dwell_occurrences" DROP CONSTRAINT "automation_dwell_occurrences_tenant_id_project_id_record__fkey1";
ALTER TABLE "automation_dwell_occurrences" DROP CONSTRAINT "automation_dwell_occurrences_tenant_id_project_id_record_i_fkey";
ALTER TABLE "automation_record_date_values" DROP CONSTRAINT "automation_record_date_values_tenant_id_project_id_record__fkey";
ALTER TABLE "automation_record_date_values" DROP CONSTRAINT "automation_record_date_values_tenant_id_project_id_type_id_fkey";
ALTER TABLE "automation_record_node_dates" DROP CONSTRAINT "automation_record_node_dates_tenant_id_project_id_record__fkey1";
ALTER TABLE "automation_record_node_dates" DROP CONSTRAINT "automation_record_node_dates_tenant_id_project_id_record_i_fkey";
ALTER TABLE "automation_runs" DROP CONSTRAINT "automation_runs_tenant_id_project_id_result_record_id_fkey";
ALTER TABLE "automation_runs" DROP CONSTRAINT "automation_runs_tenant_id_project_id_source_record_id_fkey";
ALTER TABLE "cross_project_node_start_jobs" DROP CONSTRAINT "cross_project_node_start_jobs_tenant_id_project_id_record__fkey";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_date_rules_source_root_system_id_fk";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_date_rules_source_system_id_fk";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_date_rules_target_root_system_id_fk";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_date_rules_target_system_id_fk";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rule_tenant_id_source_project_id__fkey1";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rule_tenant_id_source_project_id__fkey2";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rule_tenant_id_target_project_id__fkey1";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rule_tenant_id_target_project_id__fkey2";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rules_tenant_id_source_project_id__fkey";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rules_tenant_id_target_project_id__fkey";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_dependencies_predecessor_root_system_id_fk";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_dependencies_predecessor_system_id_fk";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_dependencies_target_root_system_id_fk";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_dependencies_target_system_id_fk";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenc_tenant_id_predecessor_projec_fkey1";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenc_tenant_id_predecessor_projec_fkey2";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenc_tenant_id_target_project_id__fkey1";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenc_tenant_id_target_project_id__fkey2";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenci_tenant_id_predecessor_projec_fkey";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenci_tenant_id_target_project_id__fkey";
ALTER TABLE "cross_space_record_links" DROP CONSTRAINT "cross_space_links_source_system_id_fk";
ALTER TABLE "cross_space_record_links" DROP CONSTRAINT "cross_space_links_target_system_id_fk";
ALTER TABLE "cross_space_record_links" DROP CONSTRAINT "cross_space_record_links_tenant_id_source_project_id_sourc_fkey";
ALTER TABLE "cross_space_record_links" DROP CONSTRAINT "cross_space_record_links_tenant_id_target_project_id_targe_fkey";
ALTER TABLE "panorama_view_records" DROP CONSTRAINT "panorama_view_records_tenant_id_project_id_record_id_fkey";
ALTER TABLE "project_attachments" DROP CONSTRAINT "project_attachments_tenant_id_project_id_record_id_fkey";
ALTER TABLE "project_view_records" DROP CONSTRAINT "project_view_records_tenant_id_project_id_record_id_fkey";
ALTER TABLE "record_assignees" DROP CONSTRAINT "record_assignees_tenant_id_project_id_record_id_fkey";
ALTER TABLE "record_comments" DROP CONSTRAINT "record_comments_tenant_id_project_id_record_id_fkey";
ALTER TABLE "record_comments" DROP CONSTRAINT "record_comments_tenant_id_project_id_record_id_record_syst_fkey";
ALTER TABLE "record_links" DROP CONSTRAINT "record_links_source_system_id_fk";
ALTER TABLE "record_links" DROP CONSTRAINT "record_links_target_system_id_fk";
ALTER TABLE "record_links" DROP CONSTRAINT "record_links_tenant_id_project_id_source_type_id_source_id_fkey";
ALTER TABLE "record_links" DROP CONSTRAINT "record_links_tenant_id_project_id_target_type_id_target_id_fkey";
ALTER TABLE "record_node_assignees" DROP CONSTRAINT "record_node_assignees_tenant_id_project_id_record_id_recor_fkey";
ALTER TABLE "record_node_attempts" DROP CONSTRAINT "record_node_attempts_tenant_id_project_id_record_id_fkey";
ALTER TABLE "record_node_personal_plan_revisions" DROP CONSTRAINT "record_node_personal_plan_rev_tenant_id_project_id_record__fkey";
ALTER TABLE "record_node_task_bindings" DROP CONSTRAINT "record_node_task_bindings_tenant_id_project_id_owner_id_ow_fkey";
ALTER TABLE "record_node_task_bindings" DROP CONSTRAINT "record_node_task_bindings_tenant_id_project_id_task_id_own_fkey";
ALTER TABLE "record_node_task_bindings" DROP CONSTRAINT "record_node_task_bindings_tenant_id_project_id_task_id_tas_fkey";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_depende_tenant_id_project_id_predece_fkey1";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_depende_tenant_id_project_id_target__fkey1";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependen_tenant_id_project_id_predece_fkey";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependen_tenant_id_project_id_root_re_fkey";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependen_tenant_id_project_id_target__fkey";
ALTER TABLE "record_plan_activity_durations" DROP CONSTRAINT "record_plan_activity_duration_tenant_id_project_id_record__fkey";
ALTER TABLE "record_plan_drafts" DROP CONSTRAINT "record_plan_drafts_tenant_id_project_id_record_id_record_s_fkey";
ALTER TABLE "record_plan_generated_deliverables" DROP CONSTRAINT "record_plan_generated_deliver_tenant_id_project_id_deliver_fkey";
ALTER TABLE "record_plan_generated_deliverables" DROP CONSTRAINT "record_plan_generated_deliver_tenant_id_project_id_source__fkey";
ALTER TABLE "record_plan_revisions" DROP CONSTRAINT "record_plan_revisions_tenant_id_project_id_record_id_fkey";
ALTER TABLE "record_plan_schedule_applications" DROP CONSTRAINT "record_plan_schedule_applicat_tenant_id_project_id_record__fkey";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_ru_tenant_id_project_id_parent__fkey1";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rul_tenant_id_project_id_parent__fkey";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rul_tenant_id_project_id_source__fkey";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rul_tenant_id_project_id_target__fkey";
ALTER TABLE "record_role_assignments" DROP CONSTRAINT "record_role_assignments_tenant_id_project_id_record_id_fkey";
ALTER TABLE "record_workflow_migrations" DROP CONSTRAINT "record_workflow_migrations_tenant_id_project_id_record_id_fkey";
ALTER TABLE "task_dependencies" DROP CONSTRAINT "task_dependencies_tenant_id_project_id_predecessor_id_fkey";
ALTER TABLE "task_dependencies" DROP CONSTRAINT "task_dependencies_tenant_id_project_id_task_id_fkey";
ALTER TABLE "task_template_applications" DROP CONSTRAINT "task_template_applications_tenant_id_project_id_parent_id_fkey";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_owner_system_id_fk";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_record_system_id_fk";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_tenant_id_project_id_id_fkey";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_tenant_id_project_id_owner_id_fkey";
ALTER TABLE "work_time_entries" DROP CONSTRAINT "work_time_entries_tenant_id_project_id_record_system_id_fkey";
DROP TRIGGER "cross_space_link_project_endpoints" ON "cross_space_record_links";
DROP TRIGGER "records_sync_automation_date_values" ON "records";
DROP INDEX "automation_record_date_values_due";
DROP INDEX "automation_record_node_dates_by_due";
DROP INDEX "automation_record_node_dates_by_start";
DROP INDEX "automation_runs_collection_batch_source";
DROP INDEX "cross_project_node_start_jobs_target";
DROP INDEX "cross_project_date_rules_by_source_root_system_id";
DROP INDEX "cross_project_date_rules_by_target_root_system_id";
DROP INDEX "cross_project_plan_date_rules_by_source";
DROP INDEX "cross_project_plan_date_rules_by_source_root";
DROP INDEX "cross_project_plan_date_rules_by_target_root";
DROP INDEX "cross_project_dependencies_by_predecessor_root_system_id";
DROP INDEX "cross_project_dependencies_by_target_root_system_id";
DROP INDEX "cross_project_plan_dependencies_by_predecessor";
DROP INDEX "cross_project_plan_dependencies_by_predecessor_root";
DROP INDEX "cross_project_plan_dependencies_by_target_root";
DROP INDEX "cross_project_plan_schedule_links_by_predecessor";
DROP INDEX "cross_project_plan_schedule_links_by_target";
DROP INDEX "cross_space_record_links_by_source";
DROP INDEX "cross_space_record_links_by_target";
DROP INDEX "cross_space_record_links_target_cardinality";
DROP INDEX "panorama_view_records_by_record";
DROP INDEX "project_attachments_pending_expiry";
DROP INDEX "project_view_records_by_record";
DROP INDEX "record_assignees_by_member";
DROP INDEX "record_assignees_my_work";
DROP INDEX "record_comments_scope";
DROP INDEX "record_links_by_source_anchor";
DROP INDEX "record_links_by_target_anchor";
DROP INDEX "record_links_reverse";
DROP INDEX "record_node_assignees_by_member";
DROP INDEX "record_node_assignees_by_record";
DROP INDEX "record_node_attempts_active";
DROP INDEX "record_node_attempts_automation_dwell";
DROP INDEX "record_node_attempts_by_position";
DROP INDEX "record_node_personal_plan_member_history";
DROP INDEX "record_node_task_bindings_by_owner";
DROP INDEX "record_plan_activity_dependencies_by_predecessor";
DROP INDEX "record_plan_activity_dependencies_by_root";
DROP INDEX "record_plan_template_date_rules_by_source";
DROP INDEX "record_plan_template_date_rules_by_target";
DROP INDEX "record_role_assignments_by_member";
DROP INDEX "record_role_assignments_member_work";
DROP INDEX "records_automation_planned_due";
DROP INDEX "records_automation_status_dwell";
DROP INDEX "records_by_archive";
DROP INDEX "records_by_business_line";
DROP INDEX "records_by_deletion";
DROP INDEX "records_by_type";
DROP INDEX "records_query_created";
DROP INDEX "records_query_title";
DROP INDEX "task_dependencies_by_predecessor";
DROP INDEX "tasks_by_owner";
DROP INDEX "tasks_by_owner_system_id";
DROP INDEX "tasks_by_record_system_id";
DROP INDEX "work_time_entries_active_author_record";
DROP INDEX "work_time_entries_active_team_summary";
DROP INDEX "work_time_entries_current_node_attempt";
ALTER TABLE "automation_deadline_occurrences" DROP CONSTRAINT "automation_deadline_occurrences_pkey";
ALTER TABLE "automation_deadline_series" DROP CONSTRAINT "automation_deadline_series_pkey";
ALTER TABLE "automation_dwell_occurrences" DROP CONSTRAINT "automation_dwell_occurrences_pkey";
ALTER TABLE "automation_record_date_values" DROP CONSTRAINT "automation_record_date_values_pkey";
ALTER TABLE "automation_record_node_dates" DROP CONSTRAINT "automation_record_node_dates_pkey";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rules_check1";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rules_check2";
ALTER TABLE "cross_project_plan_date_rules" DROP CONSTRAINT "cross_project_plan_date_rules_tenant_id_target_project_id_t_key";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependenci_tenant_id_target_project_id_t_key";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependencies_check1";
ALTER TABLE "cross_project_plan_dependencies" DROP CONSTRAINT "cross_project_plan_dependencies_check2";
ALTER TABLE "cross_space_record_links" DROP CONSTRAINT "cross_space_record_links_tenant_id_relation_id_source_proje_key";
ALTER TABLE "panorama_view_records" DROP CONSTRAINT "panorama_view_records_pkey";
ALTER TABLE "project_attachments" DROP CONSTRAINT "project_attachments_check3";
ALTER TABLE "project_view_records" DROP CONSTRAINT "project_view_records_pkey";
ALTER TABLE "record_assignees" DROP CONSTRAINT "task_assignees_pkey";
ALTER TABLE "record_links" DROP CONSTRAINT "record_links_check";
ALTER TABLE "record_links" DROP CONSTRAINT "record_links_pkey";
ALTER TABLE "record_node_assignees" DROP CONSTRAINT "record_node_assignees_pkey";
ALTER TABLE "record_node_attempts" DROP CONSTRAINT "record_node_attempts_current_unique";
ALTER TABLE "record_node_attempts" DROP CONSTRAINT "record_node_attempts_pkey";
ALTER TABLE "record_node_personal_plan_revisions" DROP CONSTRAINT "record_node_personal_plan_revisions_pkey";
ALTER TABLE "record_node_task_bindings" DROP CONSTRAINT "record_node_task_bindings_pkey";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependencies_check1";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependencies_check2";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependencies_check3";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependencies_kind_check";
ALTER TABLE "record_plan_activity_dependencies" DROP CONSTRAINT "record_plan_activity_dependencies_pkey";
ALTER TABLE "record_plan_activity_durations" DROP CONSTRAINT "record_plan_activity_durations_pkey";
ALTER TABLE "record_plan_drafts" DROP CONSTRAINT "record_plan_drafts_pkey";
ALTER TABLE "record_plan_generated_deliverables" DROP CONSTRAINT "record_plan_generated_deliver_tenant_id_project_id_delivera_key";
ALTER TABLE "record_plan_generated_deliverables" DROP CONSTRAINT "record_plan_generated_deliverables_check2";
ALTER TABLE "record_plan_generated_deliverables" DROP CONSTRAINT "record_plan_generated_deliverables_pkey";
ALTER TABLE "record_plan_revisions" DROP CONSTRAINT "record_plan_revisions_pkey";
ALTER TABLE "record_plan_schedule_applications" DROP CONSTRAINT "record_plan_schedule_applications_pkey";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rules_check";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rules_check1";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rules_check2";
ALTER TABLE "record_plan_template_date_rules" DROP CONSTRAINT "record_plan_template_date_rules_pkey";
ALTER TABLE "record_role_assignments" DROP CONSTRAINT "record_role_assignments_pkey";
ALTER TABLE "record_workflow_migrations" DROP CONSTRAINT "record_workflow_migrations_pkey";
ALTER TABLE "record_workflow_migrations" DROP CONSTRAINT "record_workflow_migrations_tenant_id_project_id_record_id_r_key";
ALTER TABLE "records" DROP CONSTRAINT "records_pkey";
ALTER TABLE "records" DROP CONSTRAINT "records_project_record_system_id_unique";
ALTER TABLE "records" DROP CONSTRAINT "records_project_system_id_unique";
ALTER TABLE "records" DROP CONSTRAINT "records_tenant_id_project_id_type_id_id_key";
ALTER TABLE "task_dependencies" DROP CONSTRAINT "task_dependencies_check";
ALTER TABLE "task_dependencies" DROP CONSTRAINT "task_dependencies_pkey";
ALTER TABLE "task_template_applications" DROP CONSTRAINT "task_template_applications_pkey";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_check";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_direct_owner_key";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_owner_system_id_requires_owner";
ALTER TABLE "tasks" DROP CONSTRAINT "tasks_pkey";
ALTER TABLE "cross_project_plan_date_rules" DROP COLUMN "source_task_id";
ALTER TABLE "cross_project_plan_date_rules" DROP COLUMN "target_task_id";
ALTER TABLE "cross_project_plan_dependencies" DROP COLUMN "predecessor_task_id";
ALTER TABLE "cross_project_plan_dependencies" DROP COLUMN "target_task_id";
ALTER TABLE "record_plan_activity_dependencies" DROP COLUMN "predecessor_task_id";
ALTER TABLE "record_plan_activity_dependencies" DROP COLUMN "target_task_id";
ALTER TABLE "automation_deadline_occurrences" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "automation_deadline_occurrences" DROP COLUMN "record_system_id";
ALTER TABLE "automation_deadline_series" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "automation_deadline_series" DROP COLUMN "record_system_id";
ALTER TABLE "automation_dwell_occurrences" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "automation_dwell_occurrences" DROP COLUMN "record_system_id";
ALTER TABLE "automation_record_date_values" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "automation_record_date_values" DROP COLUMN "record_system_id";
ALTER TABLE "automation_record_node_dates" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "automation_runs" ALTER COLUMN "result_record_id" TYPE uuid USING "result_record_id"::uuid, ALTER COLUMN "source_record_id" TYPE uuid USING "source_record_id"::uuid;
ALTER TABLE "cross_project_node_start_jobs" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "cross_project_plan_date_rules" ALTER COLUMN "source_record_id" TYPE uuid USING "source_record_id"::uuid, ALTER COLUMN "source_root_record_id" TYPE uuid USING "source_root_record_id"::uuid, ALTER COLUMN "target_record_id" TYPE uuid USING "target_record_id"::uuid, ALTER COLUMN "target_root_record_id" TYPE uuid USING "target_root_record_id"::uuid;
ALTER TABLE "cross_project_plan_date_rules" DROP COLUMN "source_record_system_id";
ALTER TABLE "cross_project_plan_date_rules" DROP COLUMN "source_root_record_system_id";
ALTER TABLE "cross_project_plan_date_rules" DROP COLUMN "target_record_system_id";
ALTER TABLE "cross_project_plan_date_rules" DROP COLUMN "target_root_record_system_id";
ALTER TABLE "cross_project_plan_dependencies" ALTER COLUMN "predecessor_record_id" TYPE uuid USING "predecessor_record_id"::uuid, ALTER COLUMN "predecessor_root_record_id" TYPE uuid USING "predecessor_root_record_id"::uuid, ALTER COLUMN "target_record_id" TYPE uuid USING "target_record_id"::uuid, ALTER COLUMN "target_root_record_id" TYPE uuid USING "target_root_record_id"::uuid;
ALTER TABLE "cross_project_plan_dependencies" DROP COLUMN "predecessor_record_system_id";
ALTER TABLE "cross_project_plan_dependencies" DROP COLUMN "predecessor_root_record_system_id";
ALTER TABLE "cross_project_plan_dependencies" DROP COLUMN "target_record_system_id";
ALTER TABLE "cross_project_plan_dependencies" DROP COLUMN "target_root_record_system_id";
ALTER TABLE "cross_space_record_links" ALTER COLUMN "source_record_id" TYPE uuid USING "source_record_id"::uuid, ALTER COLUMN "target_record_id" TYPE uuid USING "target_record_id"::uuid;
ALTER TABLE "cross_space_record_links" DROP COLUMN "source_record_system_id";
ALTER TABLE "cross_space_record_links" DROP COLUMN "target_record_system_id";
ALTER TABLE "panorama_view_records" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "project_attachments" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "project_view_records" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_assignees" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_comments" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_comments" DROP COLUMN "record_system_id";
ALTER TABLE "record_links" ALTER COLUMN "source_id" TYPE uuid USING "source_id"::uuid, ALTER COLUMN "target_id" TYPE uuid USING "target_id"::uuid;
ALTER TABLE "record_links" DROP COLUMN "source_system_id";
ALTER TABLE "record_links" DROP COLUMN "target_system_id";
ALTER TABLE "record_node_assignees" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_node_assignees" DROP COLUMN "record_system_id";
ALTER TABLE "record_node_attempts" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_node_personal_plan_revisions" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_node_personal_plan_revisions" DROP COLUMN "record_system_id";
ALTER TABLE "record_node_task_bindings" ALTER COLUMN "owner_id" TYPE uuid USING "owner_id"::uuid, ALTER COLUMN "task_id" TYPE uuid USING "task_id"::uuid;
ALTER TABLE "record_node_task_bindings" DROP COLUMN "owner_system_id";
ALTER TABLE "record_node_task_bindings" DROP COLUMN "task_system_id";
ALTER TABLE "record_plan_activity_dependencies" ALTER COLUMN "predecessor_record_id" TYPE uuid USING "predecessor_record_id"::uuid, ALTER COLUMN "root_record_id" TYPE uuid USING "root_record_id"::uuid, ALTER COLUMN "target_record_id" TYPE uuid USING "target_record_id"::uuid;
ALTER TABLE "record_plan_activity_durations" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_plan_activity_durations" DROP COLUMN "record_system_id";
ALTER TABLE "record_plan_drafts" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_plan_drafts" DROP COLUMN "record_system_id";
ALTER TABLE "record_plan_generated_deliverables" RENAME COLUMN "deliverable_system_id" TO "deliverable_id";
ALTER TABLE "record_plan_generated_deliverables" RENAME COLUMN "source_system_id" TO "source_id";
ALTER TABLE "record_plan_revisions" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_plan_schedule_applications" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_plan_template_date_rules" ALTER COLUMN "parent_id" TYPE uuid USING "parent_id"::uuid;
ALTER TABLE "record_plan_template_date_rules" DROP COLUMN "parent_system_id";
ALTER TABLE "record_plan_template_date_rules" RENAME COLUMN "source_system_id" TO "source_id";
ALTER TABLE "record_plan_template_date_rules" RENAME COLUMN "target_system_id" TO "target_id";
ALTER TABLE "record_role_assignments" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "record_workflow_migrations" ALTER COLUMN "record_id" TYPE uuid USING "record_id"::uuid;
ALTER TABLE "records" ALTER COLUMN "id" TYPE uuid USING "id"::uuid;
ALTER TABLE "records" DROP COLUMN "system_id";
ALTER TABLE "task_dependencies" ALTER COLUMN "predecessor_id" TYPE uuid USING "predecessor_id"::uuid, ALTER COLUMN "task_id" TYPE uuid USING "task_id"::uuid;
ALTER TABLE "task_template_applications" ALTER COLUMN "parent_id" TYPE uuid USING "parent_id"::uuid;
ALTER TABLE "tasks" ALTER COLUMN "id" TYPE uuid USING "id"::uuid, ALTER COLUMN "owner_id" TYPE uuid USING "owner_id"::uuid;
ALTER TABLE "tasks" DROP COLUMN "owner_system_id";
ALTER TABLE "tasks" DROP COLUMN "record_system_id";
ALTER TABLE "work_time_entries" RENAME COLUMN "record_system_id" TO "record_id";
ALTER TABLE "cross_project_plan_date_rules" ADD COLUMN "source_task_id" uuid GENERATED ALWAYS AS (
CASE
    WHEN (source_node_id = ''::text) THEN source_record_id
    ELSE NULL::uuid
END) STORED;
ALTER TABLE "cross_project_plan_date_rules" ADD COLUMN "target_task_id" uuid GENERATED ALWAYS AS (
CASE
    WHEN (target_node_id = ''::text) THEN target_record_id
    ELSE NULL::uuid
END) STORED;
ALTER TABLE "cross_project_plan_dependencies" ADD COLUMN "predecessor_task_id" uuid GENERATED ALWAYS AS (
CASE
    WHEN (predecessor_node_id = ''::text) THEN predecessor_record_id
    ELSE NULL::uuid
END) STORED;
ALTER TABLE "cross_project_plan_dependencies" ADD COLUMN "target_task_id" uuid GENERATED ALWAYS AS (
CASE
    WHEN (target_node_id = ''::text) THEN target_record_id
    ELSE NULL::uuid
END) STORED;
ALTER TABLE "record_plan_activity_dependencies" ADD COLUMN "predecessor_task_id" uuid GENERATED ALWAYS AS (
CASE
    WHEN (predecessor_node_id = ''::text) THEN predecessor_record_id
    ELSE NULL::uuid
END) STORED;
ALTER TABLE "record_plan_activity_dependencies" ADD COLUMN "target_task_id" uuid GENERATED ALWAYS AS (
CASE
    WHEN (target_node_id = ''::text) THEN target_record_id
    ELSE NULL::uuid
END) STORED;
ALTER TABLE "automation_deadline_occurrences" ADD CONSTRAINT "automation_deadline_occurrences_pkey" PRIMARY KEY ("tenant_id", "project_id", "rule_id", "rule_revision", "record_id", "source_date", "node_id", "node_attempt");
ALTER TABLE "automation_deadline_series" ADD CONSTRAINT "automation_deadline_series_pkey" PRIMARY KEY ("tenant_id", "project_id", "rule_id", "generation", "record_id", "node_id", "node_attempt", "source_date");
ALTER TABLE "automation_dwell_occurrences" ADD CONSTRAINT "automation_dwell_occurrences_pkey" PRIMARY KEY ("tenant_id", "project_id", "rule_id", "rule_revision", "record_id", "node_id", "entry_revision");
ALTER TABLE "automation_record_date_values" ADD CONSTRAINT "automation_record_date_values_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "field_id");
ALTER TABLE "automation_record_node_dates" ADD CONSTRAINT "automation_record_node_dates_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "node_id");
ALTER TABLE "panorama_view_records" ADD CONSTRAINT "panorama_view_records_pkey" PRIMARY KEY ("tenant_id", "view_id", "project_id", "record_id");
ALTER TABLE "project_view_records" ADD CONSTRAINT "project_view_records_pkey" PRIMARY KEY ("tenant_id", "project_id", "view_id", "record_id");
ALTER TABLE "record_assignees" ADD CONSTRAINT "task_assignees_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "member_id");
ALTER TABLE "record_links" ADD CONSTRAINT "record_links_pkey" PRIMARY KEY ("tenant_id", "project_id", "relation_id", "source_id", "target_id");
ALTER TABLE "record_node_assignees" ADD CONSTRAINT "record_node_assignees_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "flow_config_revision", "flow_key", "node_id", "member_id");
ALTER TABLE "record_node_attempts" ADD CONSTRAINT "record_node_attempts_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "node_id", "attempt");
ALTER TABLE "record_node_personal_plan_revisions" ADD CONSTRAINT "record_node_personal_plan_revisions_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "flow_config_revision", "flow_key", "workflow_epoch", "node_id", "revision");
ALTER TABLE "record_node_task_bindings" ADD CONSTRAINT "record_node_task_bindings_pkey" PRIMARY KEY ("tenant_id", "project_id", "task_id");
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependencies_pkey" PRIMARY KEY ("tenant_id", "project_id", "target_record_id", "target_node_id", "predecessor_record_id", "predecessor_node_id");
ALTER TABLE "record_plan_activity_durations" ADD CONSTRAINT "record_plan_activity_durations_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "node_id", "flow_config_revision", "flow_key", "workflow_epoch");
ALTER TABLE "record_plan_drafts" ADD CONSTRAINT "record_plan_drafts_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id");
ALTER TABLE "record_plan_generated_deliverables" ADD CONSTRAINT "record_plan_generated_deliverables_pkey" PRIMARY KEY ("tenant_id", "project_id", "source_id", "source_workflow_epoch", "source_node_id", "binding_id");
ALTER TABLE "record_plan_revisions" ADD CONSTRAINT "record_plan_revisions_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "revision");
ALTER TABLE "record_plan_schedule_applications" ADD CONSTRAINT "record_plan_schedule_applications_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "id");
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rules_pkey" PRIMARY KEY ("tenant_id", "project_id", "parent_id", "template_id", "source_id", "source_node_id", "source_date", "target_id", "target_node_id", "target_date");
ALTER TABLE "record_role_assignments" ADD CONSTRAINT "record_role_assignments_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "role_id", "member_id");
ALTER TABLE "record_workflow_migrations" ADD CONSTRAINT "record_workflow_migrations_pkey" PRIMARY KEY ("tenant_id", "project_id", "record_id", "id");
ALTER TABLE "records" ADD CONSTRAINT "records_pkey" PRIMARY KEY ("tenant_id", "project_id", "id");
ALTER TABLE "task_dependencies" ADD CONSTRAINT "task_dependencies_pkey" PRIMARY KEY ("tenant_id", "project_id", "task_id", "predecessor_id");
ALTER TABLE "task_template_applications" ADD CONSTRAINT "task_template_applications_pkey" PRIMARY KEY ("tenant_id", "project_id", "parent_id", "template_id");
ALTER TABLE "tasks" ADD CONSTRAINT "tasks_pkey" PRIMARY KEY ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rules_tenant_id_target_project_id_t_key" UNIQUE ("tenant_id", "target_project_id", "target_record_id", "target_node_id", "source_project_id", "source_record_id", "source_node_id", "source_date", "target_date");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenci_tenant_id_target_project_id_t_key" UNIQUE ("tenant_id", "target_project_id", "target_record_id", "target_node_id", "predecessor_project_id", "predecessor_record_id", "predecessor_node_id");
ALTER TABLE "cross_space_record_links" ADD CONSTRAINT "cross_space_record_links_tenant_id_relation_id_source_proje_key" UNIQUE ("tenant_id", "relation_id", "source_project_id", "source_record_id", "target_project_id", "target_record_id");
ALTER TABLE "record_node_attempts" ADD CONSTRAINT "record_node_attempts_current_unique" UNIQUE ("tenant_id", "project_id", "record_id", "current_node_id") DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE "record_plan_generated_deliverables" ADD CONSTRAINT "record_plan_generated_deliver_tenant_id_project_id_delivera_key" UNIQUE ("tenant_id", "project_id", "deliverable_id");
ALTER TABLE "record_workflow_migrations" ADD CONSTRAINT "record_workflow_migrations_tenant_id_project_id_record_id_r_key" UNIQUE ("tenant_id", "project_id", "record_id", "record_revision");
ALTER TABLE "records" ADD CONSTRAINT "records_tenant_id_project_id_type_id_id_key" UNIQUE ("tenant_id", "project_id", "type_id", "id");
ALTER TABLE "tasks" ADD CONSTRAINT "tasks_direct_owner_key" UNIQUE ("tenant_id", "project_id", "id", "owner_id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rules_check1" CHECK (target_node_id = ''::text OR target_record_id = target_root_record_id);
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rules_check2" CHECK (source_node_id = ''::text OR source_record_id = source_root_record_id);
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependencies_check1" CHECK (target_node_id = ''::text OR target_record_id = target_root_record_id);
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependencies_check2" CHECK (predecessor_node_id = ''::text OR predecessor_record_id = predecessor_root_record_id);
ALTER TABLE "project_attachments" ADD CONSTRAINT "project_attachments_check3" CHECK ((record_id IS NULL) = (field_id IS NULL));
ALTER TABLE "record_links" ADD CONSTRAINT "record_links_check" CHECK (source_id <> target_id);
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependencies_check1" CHECK (target_node_id = ''::text OR target_record_id = root_record_id);
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependencies_check2" CHECK (predecessor_node_id = ''::text OR predecessor_record_id = root_record_id);
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependencies_check3" CHECK (target_record_id <> predecessor_record_id OR target_node_id <> predecessor_node_id);
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependencies_kind_check" CHECK (kind = 'finish_to_finish'::text OR kind = 'finish_to_start'::text AND (target_node_id <> ''::text OR target_record_id <> predecessor_record_id));
ALTER TABLE "record_plan_generated_deliverables" ADD CONSTRAINT "record_plan_generated_deliverables_check2" CHECK (source_id <> deliverable_id);
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rules_check" CHECK (source_id <> target_id);
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rules_check1" CHECK ((source_node_id <> ''::text) = (source_id = parent_id));
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rules_check2" CHECK ((target_node_id <> ''::text) = (target_id = parent_id));
ALTER TABLE "task_dependencies" ADD CONSTRAINT "task_dependencies_check" CHECK (task_id <> predecessor_id);
ALTER TABLE "tasks" ADD CONSTRAINT "tasks_check" CHECK (owner_id <> id);
ALTER TABLE "automation_deadline_occurrences" ADD CONSTRAINT "automation_deadline_occurrenc_tenant_id_project_id_record__fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "automation_deadline_series" ADD CONSTRAINT "automation_deadline_series_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "automation_dwell_occurrences" ADD CONSTRAINT "automation_dwell_occurrences_tenant_id_project_id_record_i_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "automation_record_date_values" ADD CONSTRAINT "automation_record_date_values_tenant_id_project_id_type_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "type_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "type_id", "id") ON UPDATE CASCADE ON DELETE CASCADE;
ALTER TABLE "automation_record_node_dates" ADD CONSTRAINT "automation_record_node_dates_tenant_id_project_id_record__fkey1" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "automation_record_node_dates" ADD CONSTRAINT "automation_record_node_dates_tenant_id_project_id_record_i_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id", "plan_revision") REFERENCES "record_plan_revisions" ("tenant_id", "project_id", "record_id", "revision") ON DELETE CASCADE;
ALTER TABLE "automation_runs" ADD CONSTRAINT "automation_runs_tenant_id_project_id_result_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "result_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "automation_runs" ADD CONSTRAINT "automation_runs_tenant_id_project_id_source_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "source_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_node_start_jobs" ADD CONSTRAINT "cross_project_node_start_jobs_tenant_id_project_id_record__fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rule_tenant_id_source_project_id__fkey1" FOREIGN KEY ("tenant_id", "source_project_id", "source_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rule_tenant_id_source_project_id__fkey2" FOREIGN KEY ("tenant_id", "source_project_id", "source_task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rule_tenant_id_target_project_id__fkey1" FOREIGN KEY ("tenant_id", "target_project_id", "target_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rule_tenant_id_target_project_id__fkey2" FOREIGN KEY ("tenant_id", "target_project_id", "target_task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rules_tenant_id_source_project_id__fkey" FOREIGN KEY ("tenant_id", "source_project_id", "source_root_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_date_rules" ADD CONSTRAINT "cross_project_plan_date_rules_tenant_id_target_project_id__fkey" FOREIGN KEY ("tenant_id", "target_project_id", "target_root_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenc_tenant_id_predecessor_projec_fkey1" FOREIGN KEY ("tenant_id", "predecessor_project_id", "predecessor_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenc_tenant_id_predecessor_projec_fkey2" FOREIGN KEY ("tenant_id", "predecessor_project_id", "predecessor_task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenc_tenant_id_target_project_id__fkey1" FOREIGN KEY ("tenant_id", "target_project_id", "target_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenc_tenant_id_target_project_id__fkey2" FOREIGN KEY ("tenant_id", "target_project_id", "target_task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenci_tenant_id_predecessor_projec_fkey" FOREIGN KEY ("tenant_id", "predecessor_project_id", "predecessor_root_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_project_plan_dependencies" ADD CONSTRAINT "cross_project_plan_dependenci_tenant_id_target_project_id__fkey" FOREIGN KEY ("tenant_id", "target_project_id", "target_root_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "cross_space_record_links" ADD CONSTRAINT "cross_space_record_links_tenant_id_source_project_id_sourc_fkey" FOREIGN KEY ("tenant_id", "source_project_id", "source_type_id", "source_record_id") REFERENCES "records" ("tenant_id", "project_id", "type_id", "id");
ALTER TABLE "cross_space_record_links" ADD CONSTRAINT "cross_space_record_links_tenant_id_target_project_id_targe_fkey" FOREIGN KEY ("tenant_id", "target_project_id", "target_type_id", "target_record_id") REFERENCES "records" ("tenant_id", "project_id", "type_id", "id");
ALTER TABLE "panorama_view_records" ADD CONSTRAINT "panorama_view_records_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "project_attachments" ADD CONSTRAINT "project_attachments_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "project_view_records" ADD CONSTRAINT "project_view_records_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_assignees" ADD CONSTRAINT "record_assignees_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_comments" ADD CONSTRAINT "record_comments_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_links" ADD CONSTRAINT "record_links_tenant_id_project_id_source_type_id_source_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "source_type_id", "source_id") REFERENCES "records" ("tenant_id", "project_id", "type_id", "id");
ALTER TABLE "record_links" ADD CONSTRAINT "record_links_tenant_id_project_id_target_type_id_target_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "target_type_id", "target_id") REFERENCES "records" ("tenant_id", "project_id", "type_id", "id");
ALTER TABLE "record_node_attempts" ADD CONSTRAINT "record_node_attempts_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_node_task_bindings" ADD CONSTRAINT "record_node_task_bindings_tenant_id_project_id_task_id_own_fkey" FOREIGN KEY ("tenant_id", "project_id", "task_id", "owner_id") REFERENCES "tasks" ("tenant_id", "project_id", "id", "owner_id");
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_depende_tenant_id_project_id_predece_fkey1" FOREIGN KEY ("tenant_id", "project_id", "predecessor_task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_depende_tenant_id_project_id_target__fkey1" FOREIGN KEY ("tenant_id", "project_id", "target_task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependen_tenant_id_project_id_predece_fkey" FOREIGN KEY ("tenant_id", "project_id", "predecessor_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependen_tenant_id_project_id_root_re_fkey" FOREIGN KEY ("tenant_id", "project_id", "root_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_activity_dependencies" ADD CONSTRAINT "record_plan_activity_dependen_tenant_id_project_id_target__fkey" FOREIGN KEY ("tenant_id", "project_id", "target_record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_revisions" ADD CONSTRAINT "record_plan_revisions_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_plan_schedule_applications" ADD CONSTRAINT "record_plan_schedule_applicat_tenant_id_project_id_record__fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rul_tenant_id_project_id_parent__fkey" FOREIGN KEY ("tenant_id", "project_id", "parent_id", "template_id") REFERENCES "task_template_applications" ("tenant_id", "project_id", "parent_id", "template_id") ON DELETE CASCADE;
ALTER TABLE "record_role_assignments" ADD CONSTRAINT "record_role_assignments_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_workflow_migrations" ADD CONSTRAINT "record_workflow_migrations_tenant_id_project_id_record_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "task_dependencies" ADD CONSTRAINT "task_dependencies_tenant_id_project_id_predecessor_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "predecessor_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "task_dependencies" ADD CONSTRAINT "task_dependencies_tenant_id_project_id_task_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "task_id") REFERENCES "tasks" ("tenant_id", "project_id", "id");
ALTER TABLE "task_template_applications" ADD CONSTRAINT "task_template_applications_tenant_id_project_id_parent_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "parent_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "tasks" ADD CONSTRAINT "tasks_tenant_id_project_id_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "tasks" ADD CONSTRAINT "tasks_tenant_id_project_id_owner_id_fkey" FOREIGN KEY ("tenant_id", "project_id", "owner_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_node_assignees" ADD CONSTRAINT "record_node_assignees_tenant_id_project_id_record_id_recor_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_node_personal_plan_revisions" ADD CONSTRAINT "record_node_personal_plan_rev_tenant_id_project_id_record__fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_node_task_bindings" ADD CONSTRAINT "record_node_task_bindings_tenant_id_project_id_owner_id_ow_fkey" FOREIGN KEY ("tenant_id", "project_id", "owner_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_node_task_bindings" ADD CONSTRAINT "record_node_task_bindings_tenant_id_project_id_task_id_tas_fkey" FOREIGN KEY ("tenant_id", "project_id", "task_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_activity_durations" ADD CONSTRAINT "record_plan_activity_duration_tenant_id_project_id_record__fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_plan_drafts" ADD CONSTRAINT "record_plan_drafts_tenant_id_project_id_record_id_record_s_fkey" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_plan_generated_deliverables" ADD CONSTRAINT "record_plan_generated_deliver_tenant_id_project_id_deliver_fkey" FOREIGN KEY ("tenant_id", "project_id", "deliverable_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_plan_generated_deliverables" ADD CONSTRAINT "record_plan_generated_deliver_tenant_id_project_id_source__fkey" FOREIGN KEY ("tenant_id", "project_id", "source_id") REFERENCES "records" ("tenant_id", "project_id", "id") ON DELETE CASCADE;
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_ru_tenant_id_project_id_parent__fkey1" FOREIGN KEY ("tenant_id", "project_id", "parent_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rul_tenant_id_project_id_source__fkey" FOREIGN KEY ("tenant_id", "project_id", "source_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "record_plan_template_date_rules" ADD CONSTRAINT "record_plan_template_date_rul_tenant_id_project_id_target__fkey" FOREIGN KEY ("tenant_id", "project_id", "target_id") REFERENCES "records" ("tenant_id", "project_id", "id");
ALTER TABLE "work_time_entries" ADD CONSTRAINT "work_time_entries_record_fk" FOREIGN KEY ("tenant_id", "project_id", "record_id") REFERENCES "records" ("tenant_id", "project_id", "id");
CREATE INDEX automation_record_date_values_due ON automation_record_date_values USING btree (tenant_id, project_id, type_id, field_id, value_date, record_id);
CREATE INDEX automation_record_node_dates_by_due ON automation_record_node_dates USING btree (tenant_id, project_id, flow_key, due_date, record_id, node_id) WHERE (due_date IS NOT NULL);
CREATE INDEX automation_record_node_dates_by_start ON automation_record_node_dates USING btree (tenant_id, project_id, flow_key, start_date, record_id, node_id) WHERE (start_date IS NOT NULL);
CREATE UNIQUE INDEX automation_runs_collection_batch_source ON automation_runs USING btree (tenant_id, project_id, collection_batch_id, source_record_id) WHERE (collection_batch_id IS NOT NULL);
CREATE INDEX cross_project_node_start_jobs_target ON cross_project_node_start_jobs USING btree (tenant_id, project_id, record_id);
CREATE INDEX cross_project_plan_date_rules_by_source ON cross_project_plan_date_rules USING btree (tenant_id, source_project_id, source_record_id, source_node_id);
CREATE INDEX cross_project_plan_date_rules_by_source_root ON cross_project_plan_date_rules USING btree (tenant_id, source_project_id, source_root_record_id, id);
CREATE INDEX cross_project_plan_date_rules_by_target_root ON cross_project_plan_date_rules USING btree (tenant_id, target_project_id, target_root_record_id, id);
CREATE INDEX cross_project_plan_dependencies_by_predecessor ON cross_project_plan_dependencies USING btree (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_node_id);
CREATE INDEX cross_project_plan_dependencies_by_predecessor_root ON cross_project_plan_dependencies USING btree (tenant_id, predecessor_project_id, predecessor_root_record_id, id);
CREATE INDEX cross_project_plan_dependencies_by_target_root ON cross_project_plan_dependencies USING btree (tenant_id, target_project_id, target_root_record_id, id);
CREATE INDEX cross_project_plan_schedule_links_by_predecessor ON cross_project_plan_dependencies USING btree (tenant_id, predecessor_project_id, predecessor_record_id, predecessor_node_id) WHERE schedule_linked;
CREATE INDEX cross_project_plan_schedule_links_by_target ON cross_project_plan_dependencies USING btree (tenant_id, target_project_id, target_record_id, target_node_id) WHERE schedule_linked;
CREATE INDEX cross_space_record_links_by_source ON cross_space_record_links USING btree (tenant_id, source_project_id, source_record_id, id);
CREATE INDEX cross_space_record_links_by_target ON cross_space_record_links USING btree (tenant_id, target_project_id, target_record_id, id);
CREATE INDEX cross_space_record_links_target_cardinality ON cross_space_record_links USING btree (tenant_id, relation_id, target_project_id, target_record_id);
CREATE INDEX panorama_view_records_by_record ON panorama_view_records USING btree (tenant_id, project_id, record_id, view_id);
CREATE INDEX project_attachments_pending_expiry ON project_attachments USING btree (tenant_id, project_id, expires_at) WHERE (record_id IS NULL);
CREATE INDEX project_view_records_by_record ON project_view_records USING btree (tenant_id, project_id, record_id, view_id);
CREATE INDEX record_assignees_by_member ON record_assignees USING btree (tenant_id, project_id, member_id, record_id);
CREATE INDEX record_assignees_my_work ON record_assignees USING btree (tenant_id, member_id, project_id, record_id);
CREATE INDEX record_comments_scope ON record_comments USING btree (tenant_id, project_id, record_id, created_at DESC, id DESC);
CREATE INDEX record_links_by_source_anchor ON record_links USING btree (tenant_id, project_id, source_id, relation_id COLLATE "C", target_id);
CREATE INDEX record_links_by_target_anchor ON record_links USING btree (tenant_id, project_id, target_id, relation_id COLLATE "C", source_id);
CREATE INDEX record_links_reverse ON record_links USING btree (tenant_id, project_id, relation_id, target_id, source_id);
CREATE INDEX record_node_assignees_by_member ON record_node_assignees USING btree (tenant_id, member_id, project_id, record_id);
CREATE INDEX record_node_assignees_by_record ON record_node_assignees USING btree (tenant_id, project_id, record_id);
CREATE INDEX record_node_attempts_active ON record_node_attempts USING btree (tenant_id, project_id, record_id, "position") WHERE ((current_node_id IS NOT NULL) AND ((snapshot ->> 'state'::text) = 'active'::text));
CREATE INDEX record_node_attempts_automation_dwell ON record_node_attempts USING btree (tenant_id, project_id, dwell_opened_at, record_id, node_id, attempt) WHERE (dwell_opened_at IS NOT NULL);
CREATE INDEX record_node_attempts_by_position ON record_node_attempts USING btree (tenant_id, project_id, record_id, "position");
CREATE INDEX record_plan_activity_dependencies_by_predecessor ON record_plan_activity_dependencies USING btree (tenant_id, project_id, predecessor_record_id, predecessor_node_id);
CREATE INDEX record_plan_activity_dependencies_by_root ON record_plan_activity_dependencies USING btree (tenant_id, project_id, root_record_id);
CREATE INDEX record_role_assignments_by_member ON record_role_assignments USING btree (tenant_id, project_id, member_id, record_id);
CREATE INDEX record_role_assignments_member_work ON record_role_assignments USING btree (tenant_id, member_id, project_id, record_id);
CREATE INDEX records_automation_planned_due ON records USING btree (tenant_id, project_id, type_id, planned_due_date, id) WHERE ((archived_at IS NULL) AND (planned_due_date IS NOT NULL));
CREATE INDEX records_automation_status_dwell ON records USING btree (tenant_id, project_id, type_id, status, status_entered_at, id) WHERE ((archived_at IS NULL) AND (status_entered_at IS NOT NULL));
CREATE INDEX records_by_archive ON records USING btree (tenant_id, project_id, archived_at DESC, id DESC) WHERE (archived_at IS NOT NULL);
CREATE INDEX records_by_business_line ON records USING btree (tenant_id, project_id, business_line_id, created_at, id) WHERE (business_line_id IS NOT NULL);
CREATE INDEX records_by_deletion ON records USING btree (tenant_id, project_id, deleted_at DESC, id DESC) WHERE (deleted_at IS NOT NULL);
CREATE INDEX records_by_type ON records USING btree (tenant_id, project_id, type_id, created_at, id) WHERE (archived_at IS NULL);
CREATE INDEX records_query_created ON records USING btree (tenant_id, project_id, created_at, id) WHERE (archived_at IS NULL);
CREATE INDEX records_query_title ON records USING btree (tenant_id, project_id, lower(title) COLLATE "C", id) WHERE (archived_at IS NULL);
CREATE INDEX task_dependencies_by_predecessor ON task_dependencies USING btree (tenant_id, project_id, predecessor_id, task_id);
CREATE INDEX tasks_by_owner ON tasks USING btree (tenant_id, project_id, owner_id, id);
CREATE INDEX record_node_personal_plan_member_history ON record_node_personal_plan_revisions USING btree (tenant_id, project_id, record_id, flow_config_revision, flow_key, workflow_epoch, node_id, actor_member_id, revision DESC) WHERE (change_kind = 'schedule'::text);
CREATE INDEX record_node_task_bindings_by_owner ON record_node_task_bindings USING btree (tenant_id, project_id, owner_id, owner_flow_revision, owner_flow_key, owner_workflow_epoch, owner_node_id, task_id);
CREATE INDEX record_plan_template_date_rules_by_source ON record_plan_template_date_rules USING btree (tenant_id, project_id, source_id);
CREATE INDEX record_plan_template_date_rules_by_target ON record_plan_template_date_rules USING btree (tenant_id, project_id, target_id);
CREATE INDEX work_time_entries_active_author_record ON work_time_entries USING btree (tenant_id, project_id, record_id, member_id, work_date DESC, id DESC) WHERE (voided_at IS NULL);
CREATE INDEX work_time_entries_active_team_summary ON work_time_entries USING btree (tenant_id, project_id, record_id, node_id, workflow_config_revision, workflow_type_id, workflow_id, workflow_epoch, work_date) INCLUDE (member_id, minutes) WHERE (voided_at IS NULL);
CREATE INDEX work_time_entries_current_node_attempt ON work_time_entries USING btree (tenant_id, project_id, record_id, node_id, workflow_config_revision, workflow_type_id, workflow_id, workflow_epoch, node_attempt) WHERE ((voided_at IS NULL) AND (node_attempt IS NOT NULL));
CREATE OR REPLACE FUNCTION sync_automation_record_date_values()
 RETURNS trigger
 LANGUAGE plpgsql
 SET search_path TO 'pg_catalog'
AS $function$
DECLARE
    projection text := format('%I.automation_record_date_values', TG_TABLE_SCHEMA);
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF (OLD.attributes, OLD.type_id, (OLD.archived_at IS NULL AND OLD.deleted_at IS NULL))
            IS NOT DISTINCT FROM (NEW.attributes, NEW.type_id, (NEW.archived_at IS NULL AND NEW.deleted_at IS NULL)) THEN
            RETURN NEW;
        END IF;
        EXECUTE 'DELETE FROM ' || projection || ' WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)'
            USING NEW.tenant_id, NEW.project_id, NEW.id;
    END IF;
    IF NEW.archived_at IS NULL AND NEW.deleted_at IS NULL AND NEW.attributes <> '{}'::jsonb THEN
        EXECUTE format('INSERT INTO %s (tenant_id, project_id, type_id, record_id, field_id, value_date)
            SELECT $1, $2, $3, $4, dates.field_id, dates.value_date
            FROM %I.automation_extract_iso_date_attributes($5) dates', projection, TG_TABLE_SCHEMA)
            USING NEW.tenant_id, NEW.project_id, NEW.type_id, NEW.id, NEW.attributes;
    END IF;
    RETURN NEW;
END;
$function$
;

DROP FUNCTION cross_space_local_record_has_definition(text,text,text,text);
CREATE FUNCTION cross_space_local_record_has_definition(scope_tenant text, scope_space text, scope_project text, scope_record uuid)
RETURNS boolean LANGUAGE sql STABLE AS $native$
    SELECT cross_space_project_definition_revision(scope_tenant, scope_space, scope_project) IS NOT NULL
        AND EXISTS (
            SELECT FROM records item JOIN project_config_revisions pin
                ON (pin.tenant_id, pin.project_id, pin.revision) =
                   (item.tenant_id, item.project_id, COALESCE(item.flow_config_revision, item.config_revision))
            WHERE (item.tenant_id, item.project_id, item.id) = (scope_tenant, scope_project, scope_record)
              AND pin.definition_project_revision IS NOT NULL
        )
$native$;

CREATE TRIGGER cross_space_link_project_endpoints BEFORE INSERT OR UPDATE OF tenant_id, relation_id, source_project_id, target_project_id, source_record_id, target_record_id ON cross_space_record_links FOR EACH ROW EXECUTE FUNCTION check_cross_space_link_project_endpoints();
CREATE TRIGGER records_sync_automation_date_values AFTER INSERT OR UPDATE OF attributes, type_id, archived_at, deleted_at ON records FOR EACH ROW EXECUTE FUNCTION sync_automation_record_date_values();
ALTER TABLE records ADD CONSTRAINT records_id_uuid_version CHECK (pg_catalog.uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint);

-- Sync jobs keep historical endpoint IDs without locking a receiver record
-- when a source project transaction enqueues a job.
ALTER TABLE audit_events DROP CONSTRAINT audit_events_cross_space_sync_job_fk;

ALTER TABLE cross_space_sync_jobs
    ALTER COLUMN source_record_id TYPE uuid USING source_record_id::uuid,
    ALTER COLUMN target_record_id TYPE uuid USING target_record_id::uuid,
    ADD CONSTRAINT cross_space_sync_job_record_id_versions CHECK (
        pg_catalog.uuid_extract_version(source_record_id) IS NOT DISTINCT FROM 7::smallint
        AND pg_catalog.uuid_extract_version(target_record_id) IS NOT DISTINCT FROM 7::smallint
    );

-- The audit resource is polymorphic. Derive a UUID only for cross-space
-- job events, and require the audit envelope to use its canonical form.
ALTER TABLE audit_events
    ADD COLUMN cross_space_sync_record_id uuid GENERATED ALWAYS AS (
        CASE WHEN actor_cross_space_sync_job_id IS NOT NULL THEN resource_id::uuid END
    ) STORED,
    ADD CONSTRAINT audit_events_cross_space_sync_record_canonical CHECK (
        actor_cross_space_sync_job_id IS NULL OR resource_id = cross_space_sync_record_id::text
    ),
    ADD CONSTRAINT audit_events_cross_space_sync_job_fk
        FOREIGN KEY (tenant_id, project_id, cross_space_sync_record_id, actor_cross_space_sync_job_id)
        REFERENCES cross_space_sync_jobs (tenant_id, target_project_id, target_record_id, id);

-- Run after the work-item identity columns and references use UUID.
-- These signatures replace the text-ID routines from migrations 049, 050,
-- 070, 123, 136 and 157. Keep creation in dependency order.

DROP FUNCTION project_record_audience_allows(text, text, text, text, jsonb, jsonb, text);
DROP FUNCTION project_record_audience_path_allows(text, text, text, text, jsonb, jsonb, text, text[]);
DROP FUNCTION project_record_audience_path_allows_with_candidate(text, text, text, text, jsonb, jsonb, text, text[], boolean, text[], jsonb);
DROP FUNCTION project_record_manager_audience_allows(text, text, text, text, text, jsonb, text[], jsonb);
DROP FUNCTION project_record_is_participant(text, text, text, text, text);
DROP FUNCTION cross_space_candidate_path_mediators(text, text, text, text, text, text, text, text, jsonb, boolean);
DROP FUNCTION cross_space_candidate_path_mediators(text, text, text, text, text, text, text, text, text, jsonb, boolean);
DROP FUNCTION enqueue_cross_project_node_start_jobs(text, text, text, text);

-- Wire events and draft links contain canonical UUIDv7 strings. Invalid
-- input has no matching work item and cannot raise a cast error.
CREATE FUNCTION parse_work_item_uuid(value text)
RETURNS uuid LANGUAGE sql IMMUTABLE PARALLEL SAFE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN value COLLATE pg_catalog."C"
        ~ '^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
        THEN value::uuid END
$$;

CREATE FUNCTION project_record_is_participant(scope_tenant text, scope_project text, scope_record_id uuid,
    creator text, viewer text)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT NULLIF(viewer, '') IS NOT NULL AND (
        COALESCE(creator = viewer, false)
        OR EXISTS (SELECT 1 FROM record_assignees a
            WHERE (a.tenant_id, a.project_id, a.record_id, a.member_id) = (scope_tenant, scope_project, scope_record_id, viewer))
        OR EXISTS (SELECT 1 FROM record_role_assignments a
            WHERE (a.tenant_id, a.project_id, a.record_id, a.member_id) = (scope_tenant, scope_project, scope_record_id, viewer))
    )
$$;

-- Manager chains still use text member IDs and check active membership at every hop.
CREATE FUNCTION project_record_manager_audience_allows(scope_tenant text, scope_project text, scope_record_id uuid,
    creator text, viewer text, selectors jsonb, candidate_assignee_ids text[], candidate_role_assignments jsonb)
RETURNS boolean LANGUAGE sql STABLE AS $$
    WITH RECURSIVE source_limits AS (
        SELECT source.member_id, max(CASE WHEN selector->>'scope' = 'direct' THEN 1 ELSE 32 END) AS max_depth
        FROM jsonb_array_elements(selectors) AS alternatives(selector)
        CROSS JOIN LATERAL (
            SELECT creator AS member_id WHERE selector->>'source' = 'creator'
            UNION ALL
            SELECT assignment.member_id FROM record_assignees assignment
            WHERE selector->>'source' = 'assignee' AND candidate_assignee_ids IS NULL
                AND (assignment.tenant_id, assignment.project_id, assignment.record_id) =
                    (scope_tenant, scope_project, scope_record_id)
            UNION ALL
            SELECT unnest(candidate_assignee_ids) WHERE selector->>'source' = 'assignee'
            UNION ALL
            SELECT assignment.member_id FROM record_role_assignments assignment
            WHERE selector->>'source' = 'role' AND candidate_role_assignments IS NULL
                AND (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.role_id) =
                    (scope_tenant, scope_project, scope_record_id, selector->>'roleId')
            UNION ALL
            SELECT jsonb_array_elements_text(COALESCE(NULLIF(candidate_role_assignments->(selector->>'roleId'), 'null'::jsonb), '[]'::jsonb))
            WHERE selector->>'source' = 'role'
        ) AS source
        WHERE selector->>'scope' IN ('direct', 'chain')
        GROUP BY source.member_id
    ), manager_chain(member_id, depth, max_depth, visited) AS (
        SELECT member.id, 0, source.max_depth, ARRAY[member.id]
        FROM source_limits source
        JOIN tenant_members member ON (member.tenant_id, member.id) = (scope_tenant, source.member_id)
        WHERE member.disabled_at IS NULL AND NULLIF(viewer, '') IS NOT NULL
        UNION ALL
        SELECT manager.id, chain.depth + 1, chain.max_depth, array_append(chain.visited, manager.id)
        FROM manager_chain chain
        JOIN tenant_member_reporting_lines line ON (line.tenant_id, line.member_id) = (scope_tenant, chain.member_id)
        JOIN tenant_members manager ON (manager.tenant_id, manager.id) = (line.tenant_id, line.manager_id)
        WHERE chain.depth < chain.max_depth AND manager.disabled_at IS NULL
            AND NOT manager.id = ANY(chain.visited)
    )
    SELECT EXISTS (SELECT 1 FROM manager_chain WHERE member_id = viewer AND depth > 0)
$$;

-- The native ancestry tracks at most four relation hops and never revisits a peer.
CREATE FUNCTION project_record_audience_path_allows_with_candidate(scope_tenant text, scope_project text, scope_record_id uuid,
    creator text, scope_attributes jsonb, audience_rules jsonb, viewer text, ancestry uuid[],
    candidate_is_participant boolean, candidate_assignee_ids text[], candidate_role_assignments jsonb)
RETURNS boolean LANGUAGE plpgsql STABLE AS $$
DECLARE
    audience_rule jsonb;
BEGIN
    FOR audience_rule IN
        SELECT rule FROM jsonb_array_elements(audience_rules) AS rules(rule)
        WHERE project_record_visibility_rule_matches(scope_attributes, rule)
    LOOP
        -- Every matching rule has at least one restriction and applications
        -- have no member identity. This also short-circuits customer events.
        IF NULLIF(viewer, '') IS NULL THEN
            RETURN false;
        END IF;

        IF audience_rule->'participants' = 'true'::jsonb AND NOT COALESCE(candidate_is_participant,
            project_record_is_participant(scope_tenant, scope_project, scope_record_id, creator, viewer)) THEN
            RETURN false;
        END IF;

        IF jsonb_array_length(COALESCE(audience_rule->'groupIds', '[]'::jsonb)) > 0 AND NOT EXISTS (
            SELECT 1 FROM tenant_permission_groups g
            JOIN tenant_permission_group_effective_members roster
                ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
            JOIN tenant_members member
                ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
            WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                AND permission_group_space_allows(g.tenant_id, g.space_id, scope_project, NULL, viewer)
                AND roster.member_id = viewer AND (audience_rule->'groupIds') ? g.id
        ) THEN
            RETURN false;
        END IF;

        IF audience_rule ? 'managersOf' THEN
            IF jsonb_typeof(audience_rule->'managersOf') IS DISTINCT FROM 'array' THEN
                RETURN false;
            END IF;
            IF jsonb_array_length(audience_rule->'managersOf') > 0 AND NOT project_record_manager_audience_allows(
                scope_tenant, scope_project, scope_record_id, creator, viewer, audience_rule->'managersOf',
                candidate_assignee_ids, candidate_role_assignments) THEN
                RETURN false;
            END IF;
        END IF;

        IF jsonb_array_length(COALESCE(audience_rule->'relatedParticipants', '[]'::jsonb)) > 0 THEN
            IF cardinality(ancestry) > 4 THEN
                RETURN false;
            END IF;

            IF NOT EXISTS (
                SELECT 1
                FROM jsonb_array_elements(audience_rule->'relatedParticipants') AS alternatives(selector)
                JOIN relation_defs definition
                    ON (definition.tenant_id, definition.project_id, definition.id) =
                       (scope_tenant, scope_project, selector->>'relationId')
                CROSS JOIN LATERAL (
                    SELECT link.target_id AS peer_id, definition.target_type_id AS peer_type_id, true AS forward
                    FROM record_links link
                    WHERE selector->>'direction' = 'forward'
                        AND (link.tenant_id, link.project_id, link.relation_id, link.source_id) =
                            (scope_tenant, scope_project, definition.id, scope_record_id)
                        AND (link.source_type_id, link.target_type_id) = (definition.source_type_id, definition.target_type_id)
                    UNION ALL
                    SELECT link.source_id, definition.source_type_id, false
                    FROM record_links link
                    WHERE selector->>'direction' = 'reverse'
                        AND (link.tenant_id, link.project_id, link.relation_id, link.target_id) =
                            (scope_tenant, scope_project, definition.id, scope_record_id)
                        AND (link.source_type_id, link.target_type_id) = (definition.source_type_id, definition.target_type_id)
                ) AS edge
                JOIN records peer
                    ON (peer.tenant_id, peer.project_id, peer.type_id, peer.id) =
                       (scope_tenant, scope_project, edge.peer_type_id, edge.peer_id)
                JOIN entity_types peer_type
                    ON (peer_type.tenant_id, peer_type.project_id, peer_type.id) =
                       (scope_tenant, scope_project, peer.type_id)
                WHERE peer.archived_at IS NULL AND peer.deleted_at IS NULL AND NOT (peer.id = ANY(ancestry))
                    AND (definition.target_field_id IS NULL OR (
                        (CASE WHEN edge.forward THEN peer.attributes ELSE scope_attributes END)->>definition.target_field_id
                        = definition.target_option_id
                    ))
                    AND (peer_type.visibility = 'project' OR project_record_is_participant(
                        scope_tenant, scope_project, peer.id, peer.created_by_member_id, viewer))
                    AND (cardinality(peer_type.read_group_ids) = 0 OR EXISTS (
                        SELECT 1 FROM tenant_permission_groups g
                        JOIN tenant_permission_group_effective_members roster
                            ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
                        JOIN tenant_members member
                            ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
                        WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                            AND permission_group_space_allows(g.tenant_id, g.space_id, scope_project, NULL, viewer)
                            AND roster.member_id = viewer AND g.id = ANY(peer_type.read_group_ids)
                    ))
                    AND CASE WHEN jsonb_array_length(COALESCE(selector->'roleIds', '[]'::jsonb)) = 0 THEN
                        project_record_is_participant(scope_tenant, scope_project, peer.id, peer.created_by_member_id, viewer)
                    ELSE EXISTS (
                        SELECT 1 FROM record_role_assignments assignment
                        WHERE (assignment.tenant_id, assignment.project_id, assignment.record_id, assignment.member_id) =
                              (scope_tenant, scope_project, peer.id, viewer)
                            AND (selector->'roleIds') ? assignment.role_id
                    ) END
                    AND CASE WHEN peer_type.visibility_rules = '[]'::jsonb THEN true ELSE
                        project_record_audience_path_allows(scope_tenant, scope_project, peer.id, peer.created_by_member_id,
                            peer.attributes, peer_type.visibility_rules, viewer, array_append(ancestry, peer.id))
                    END
            ) THEN
                RETURN false;
            END IF;
        END IF;
    END LOOP;

    RETURN true;
END;
$$;

CREATE FUNCTION project_record_audience_path_allows(scope_tenant text, scope_project text, scope_record_id uuid,
    creator text, scope_attributes jsonb, audience_rules jsonb, viewer text, ancestry uuid[])
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT project_record_audience_path_allows_with_candidate(scope_tenant, scope_project, scope_record_id,
        creator, scope_attributes, audience_rules, viewer, ancestry, NULL, NULL, NULL)
$$;

CREATE FUNCTION project_record_audience_allows(scope_tenant text, scope_project text, record_id uuid,
    creator text, attributes jsonb, audience_rules jsonb, viewer text)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN audience_rules = '[]'::jsonb THEN true ELSE project_record_audience_path_allows(
        scope_tenant, scope_project, record_id, creator, attributes, audience_rules, viewer, ARRAY[record_id]) END
$$;

-- A NULL endpoint ID identifies a draft with submitted links.
CREATE FUNCTION cross_space_candidate_path_mediators(
    path_tenant text, hop_id text, endpoint_project text, endpoint_record uuid,
    endpoint_space text, endpoint_type text, endpoint_template text, endpoint_definition_project text,
    endpoint_workflow text, draft_links jsonb, fresh_endpoint boolean
) RETURNS TABLE (mediator_project_id text, mediator_record_id uuid) LANGUAGE sql STABLE PARALLEL SAFE AS $$
    WITH direction AS (
        SELECT true AS outbound, rel.target_space_id AS space_id, rel.target_type_id AS type_id,
            rel.target_project_id AS project_id, rel.target_template_id AS template_id, rel.target_workflow_ids AS workflow_ids
        FROM cross_space_relations rel
        WHERE (rel.tenant_id, rel.id, rel.source_space_id, rel.source_type_id) =
            (path_tenant, hop_id, endpoint_space, endpoint_type)
          AND rel.state = 'active'
          AND rel.source_project_id IS NOT DISTINCT FROM NULLIF(endpoint_definition_project, '')
          AND rel.source_template_id IS NOT DISTINCT FROM NULLIF(endpoint_template, '')
          AND (cardinality(rel.source_workflow_ids) = 0 OR endpoint_workflow = ANY(rel.source_workflow_ids))
        UNION ALL
        SELECT false, rel.source_space_id, rel.source_type_id,
            rel.source_project_id, rel.source_template_id, rel.source_workflow_ids
        FROM cross_space_relations rel
        WHERE (rel.tenant_id, rel.id, rel.target_space_id, rel.target_type_id) =
            (path_tenant, hop_id, endpoint_space, endpoint_type)
          AND rel.state = 'active'
          AND rel.target_project_id IS NOT DISTINCT FROM NULLIF(endpoint_definition_project, '')
          AND rel.target_template_id IS NOT DISTINCT FROM NULLIF(endpoint_template, '')
          AND (cardinality(rel.target_workflow_ids) = 0 OR endpoint_workflow = ANY(rel.target_workflow_ids))
    )
    SELECT mediator.project_id, mediator.id
    FROM direction
    CROSS JOIN LATERAL (
        SELECT edge.target_project_id, edge.target_record_id
        FROM cross_space_record_links edge
        WHERE direction.outbound AND endpoint_record IS NOT NULL
          AND (edge.tenant_id, edge.relation_id, edge.source_project_id, edge.source_record_id) =
              (path_tenant, hop_id, endpoint_project, endpoint_record)
        UNION ALL
        SELECT edge.source_project_id, edge.source_record_id
        FROM cross_space_record_links edge
        WHERE NOT direction.outbound AND endpoint_record IS NOT NULL
          AND (edge.tenant_id, edge.relation_id, edge.target_project_id, edge.target_record_id) =
              (path_tenant, hop_id, endpoint_project, endpoint_record)
        UNION ALL
        SELECT item->>'projectId', parse_work_item_uuid(item->>'recordId')
        FROM jsonb_array_elements(COALESCE(draft_links->hop_id, '[]'::jsonb)) AS submitted(item)
        WHERE endpoint_record IS NULL
    ) AS endpoint(project_id, record_id)
    JOIN records mediator ON (mediator.tenant_id, mediator.project_id, mediator.id, mediator.type_id) =
        (path_tenant, endpoint.project_id, endpoint.record_id, direction.type_id)
    JOIN projects project ON (project.tenant_id, project.id, project.space_id) =
        (mediator.tenant_id, mediator.project_id, direction.space_id)
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) =
        (mediator.tenant_id, mediator.project_id, mediator.type_id)
    JOIN project_config_revisions pinned ON (pinned.tenant_id, pinned.project_id, pinned.revision) =
        (mediator.tenant_id, mediator.project_id, COALESCE(mediator.flow_config_revision, mediator.config_revision))
    WHERE mediator.archived_at IS NULL AND mediator.deleted_at IS NULL AND NOT kind.disabled
      AND (NULLIF(endpoint_definition_project, '') IS NULL OR (
          endpoint_project = endpoint_definition_project AND
          cross_space_project_definition_revision(path_tenant, endpoint_space, endpoint_project) IS NOT NULL
      ))
      AND cross_space_definition_matches_pin(direction.project_id, direction.template_id,
          pinned.project_id, pinned.definition_project_revision, pinned.definition_template_id, pinned.space_release_revision)
      AND (direction.project_id IS NULL OR
          cross_space_project_definition_revision(path_tenant, direction.space_id, direction.project_id) IS NOT NULL)
      AND (cardinality(direction.workflow_ids) = 0 OR mediator.flow_key = ANY(direction.workflow_ids))
      -- An unchecked path-dependent edge cannot establish another fresh edge.
      AND (NOT fresh_endpoint OR NOT EXISTS (
          SELECT 1 FROM project_cross_space_field_bindings binding
          WHERE binding.tenant_id = path_tenant AND binding.relation_id = hop_id AND binding.candidate_scope ? 'sharedPath'
            AND ((binding.project_id, binding.type_id) = (endpoint_project, endpoint_type)
              OR (binding.project_id, binding.type_id) = (mediator.project_id, mediator.type_id))
      ))
$$;

CREATE FUNCTION cross_space_candidate_path_mediators(
    path_tenant text, hop_id text, endpoint_project text, endpoint_record uuid,
    endpoint_space text, endpoint_type text, endpoint_template text, endpoint_workflow text,
    draft_links jsonb, fresh_endpoint boolean
) RETURNS TABLE (mediator_project_id text, mediator_record_id uuid) LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT * FROM cross_space_candidate_path_mediators(path_tenant, hop_id, endpoint_project, endpoint_record,
        endpoint_space, endpoint_type, endpoint_template, NULL::text, endpoint_workflow, draft_links, fresh_endpoint)
$$;

-- Resolve work-item locators against live rows before projecting customer payloads.
CREATE OR REPLACE FUNCTION project_customer_work_item_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE source_type
        WHEN 'work_item.created' THEN CASE WHEN NOT EXISTS (
            SELECT 1 FROM records owner
            JOIN entity_types owner_type ON (owner_type.tenant_id, owner_type.project_id, owner_type.id)
                = (owner.tenant_id, owner.project_id, owner.type_id)
            WHERE (owner.tenant_id, owner.project_id, owner.id)
                = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{data,ownerId}'))
                AND owner.deleted_at IS NULL
                AND owner_type.visibility = 'project' AND cardinality(owner_type.read_group_ids) = 0
                AND project_record_audience_allows(owner.tenant_id, owner.project_id, owner.id,
                    owner.created_by_member_id, owner.attributes, owner_type.visibility_rules, NULL)
        ) THEN event_payload #- '{data,ownerId}' ELSE event_payload END
        WHEN 'work_item.updated' THEN CASE
            WHEN event_payload #> '{data,titleChanged}' = 'true'::jsonb OR visible_fields.ids <> '[]'::jsonb
                THEN jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids)
        END
        ELSE event_payload
    END
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    LEFT JOIN LATERAL (
        SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,fieldIds}') = 'array'
            THEN event_payload #> '{data,fieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
        JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
            = (r.tenant_id, r.project_id, r.type_id, item.field_id #>> '{}')
        WHERE source_type = 'work_item.updated' AND jsonb_typeof(item.field_id) = 'string' AND cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0
    ) visible_fields ON source_type = 'work_item.updated'
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
        AND r.deleted_at IS NULL
        AND kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0 AND event_payload #>> '{resource,type}' = 'work_item'
        AND project_record_audience_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id, r.attributes, kind.visibility_rules, NULL)
$$;

CREATE OR REPLACE FUNCTION project_customer_single_project_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN source_type IN ('work_item.linked', 'work_item.unlinked') THEN (
        SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
            'relationId', definition.id, 'sourceId', source.id, 'targetId', target.id))
        FROM relation_defs definition
        JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
            (definition.tenant_id, definition.project_id, definition.source_type_id, parse_work_item_uuid(event_payload #>> '{data,sourceId}'))
        JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
            (definition.tenant_id, definition.project_id, definition.target_type_id, parse_work_item_uuid(event_payload #>> '{data,targetId}'))
        JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id) =
            (source.tenant_id, source.project_id, source.type_id)
        JOIN entity_types target_kind ON (target_kind.tenant_id, target_kind.project_id, target_kind.id) =
            (target.tenant_id, target.project_id, target.type_id)
        WHERE (definition.tenant_id, definition.project_id, definition.id) =
            (scope_tenant, scope_project, event_payload #>> '{data,relationId}')
            AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
            AND event_payload->'project_id' = to_jsonb(scope_project)
            AND event_payload->'type' = to_jsonb(source_type)
            AND event_payload->'schema_version' = '1'::jsonb AND event_payload->>'schema_version' = '1'
            AND event_payload #> '{resource,type}' = '"record_link"'::jsonb
            AND event_payload #> '{data,relationId}' = to_jsonb(definition.id)
            AND event_payload #> '{data,sourceId}' = to_jsonb(source.id)
            AND event_payload #> '{data,targetId}' = to_jsonb(target.id)
            AND source.id <> target.id AND source.archived_at IS NULL AND target.archived_at IS NULL
            AND source.deleted_at IS NULL AND target.deleted_at IS NULL
            AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
            AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
            AND project_record_audience_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
                source.attributes, source_kind.visibility_rules, NULL)
            AND project_record_audience_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
                target.attributes, target_kind.visibility_rules, NULL)
            AND (definition.target_field_id IS NULL OR EXISTS (SELECT 1 FROM field_defs field
                    WHERE (field.tenant_id, field.project_id, field.type_id, field.id) =
                        (target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
                        AND cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0))
    ) ELSE project_customer_non_link_event(scope_tenant, scope_project, source_type, event_payload) END
$$;

CREATE OR REPLACE FUNCTION project_cross_space_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
        'relationId', definition.id,
        'sourceProjectId', source.project_id, 'sourceRecordId', source.id,
        'targetProjectId', target.project_id, 'targetRecordId', target.id))
    FROM cross_space_relations definition
    JOIN projects source_project ON (source_project.tenant_id, source_project.space_id, source_project.id) =
        (definition.tenant_id, definition.source_space_id, event_payload #>> '{data,sourceProjectId}')
    JOIN projects target_project ON (target_project.tenant_id, target_project.space_id, target_project.id) =
        (definition.tenant_id, definition.target_space_id, event_payload #>> '{data,targetProjectId}')
    JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
        (source_project.tenant_id, source_project.id, definition.source_type_id, parse_work_item_uuid(event_payload #>> '{data,sourceRecordId}'))
    JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
        (target_project.tenant_id, target_project.id, definition.target_type_id, parse_work_item_uuid(event_payload #>> '{data,targetRecordId}'))
    JOIN project_config_revisions source_config ON (source_config.tenant_id, source_config.project_id, source_config.revision) =
        (source.tenant_id, source.project_id, COALESCE(source.flow_config_revision, source.config_revision))
    JOIN project_config_revisions target_config ON (target_config.tenant_id, target_config.project_id, target_config.revision) =
        (target.tenant_id, target.project_id, COALESCE(target.flow_config_revision, target.config_revision))
    JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id) =
        (source.tenant_id, source.project_id, source.type_id)
    JOIN entity_types target_kind ON (target_kind.tenant_id, target_kind.project_id, target_kind.id) =
        (target.tenant_id, target.project_id, target.type_id)
    WHERE (definition.tenant_id, definition.id) = (scope_tenant, event_payload #>> '{data,relationId}')
      AND definition.state = 'active'
      AND scope_project IN (source_project.id, target_project.id)
      AND source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb AND event_payload->>'schema_version' = '1'
      AND jsonb_typeof(event_payload->'event_id') = 'string'
      AND event_payload->>'event_id' ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND jsonb_typeof(event_payload->'occurred_at') = 'string'
      AND event_payload #> '{resource,type}' = '"cross_space_link"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,id}') = 'string'
      AND event_payload #>> '{resource,id}' ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND NOT (event_payload->'resource' ? 'revision')
      AND event_payload #> '{data,relationId}' = to_jsonb(definition.id)
      AND event_payload #> '{data,sourceProjectId}' = to_jsonb(source.project_id)
      AND event_payload #> '{data,sourceRecordId}' = to_jsonb(source.id)
      AND event_payload #> '{data,targetProjectId}' = to_jsonb(target.project_id)
      AND event_payload #> '{data,targetRecordId}' = to_jsonb(target.id)
      AND source.archived_at IS NULL AND target.archived_at IS NULL
      AND source.deleted_at IS NULL AND target.deleted_at IS NULL
      AND cross_space_definition_matches_pin(definition.source_project_id, definition.source_template_id,
          source_config.project_id, source_config.definition_project_revision, source_config.definition_template_id, source_config.space_release_revision)
      AND cross_space_definition_matches_pin(definition.target_project_id, definition.target_template_id,
          target_config.project_id, target_config.definition_project_revision, target_config.definition_template_id, target_config.space_release_revision)
      AND (definition.source_project_id IS NULL OR cross_space_project_definition_revision(
          definition.tenant_id, definition.source_space_id, definition.source_project_id) IS NOT NULL)
      AND (definition.target_project_id IS NULL OR cross_space_project_definition_revision(
          definition.tenant_id, definition.target_space_id, definition.target_project_id) IS NOT NULL)
      AND (cardinality(definition.source_workflow_ids) = 0 OR source.flow_key = ANY(definition.source_workflow_ids))
      AND (cardinality(definition.target_workflow_ids) = 0 OR target.flow_key = ANY(definition.target_workflow_ids))
      AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
      AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
      AND project_record_audience_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
          source.attributes, source_kind.visibility_rules, NULL)
      AND project_record_audience_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
          target.attributes, target_kind.visibility_rules, NULL)
$$;

CREATE OR REPLACE FUNCTION project_customer_record_recycle_event(scope_tenant text, scope_project text,
    source_type text, event_payload jsonb, capturing boolean)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT event_payload
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
      AND (source_type = 'work_item.deleted' OR (source_type = 'work_item.recovered' AND r.deleted_at IS NULL))
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"work_item"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,revision}') = 'number'
      AND event_payload #> '{resource,revision}' BETWEEN '1'::jsonb AND to_jsonb(r.revision)
      AND (NOT capturing OR (event_payload #> '{resource,revision}' = to_jsonb(r.revision)
        AND CASE source_type
            WHEN 'work_item.deleted' THEN r.deleted_at = (event_payload #>> '{data,deletedAt}')::timestamptz
            WHEN 'work_item.recovered' THEN r.recovered_revision = r.revision
            ELSE false
        END))
      AND kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0
      AND project_record_audience_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id,
          r.attributes, kind.visibility_rules, NULL)
$$;

-- Keep archived-receiver behavior and suppress both wake modes for deleted endpoints.
CREATE FUNCTION enqueue_cross_project_node_start_jobs(
    source_tenant text, source_project text, source_record uuid, source_node text
) RETURNS void LANGUAGE sql AS $$
    INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
    SELECT DISTINCT source_tenant, dependency.target_project_id, dependency.target_record_id
    FROM cross_project_plan_dependencies dependency
    JOIN records origin ON (origin.tenant_id, origin.project_id, origin.id)
        = (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id)
    JOIN records target ON (target.tenant_id, target.project_id, target.id)
        = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
    WHERE origin.deleted_at IS NULL AND target.deleted_at IS NULL
      AND (dependency.tenant_id, dependency.predecessor_project_id, dependency.predecessor_record_id, dependency.predecessor_node_id)
        = (source_tenant, source_project, source_record, source_node)
        AND ((dependency.kind = 'finish_to_start' AND dependency.target_node_id <> '') OR EXISTS (
            SELECT 1 FROM records receiver
            JOIN project_record_flows pin ON (pin.tenant_id, pin.project_id, pin.config_revision, pin.type_id, pin.flow_key)
                = (receiver.tenant_id, receiver.project_id, receiver.flow_config_revision, receiver.type_id, receiver.flow_key)
            CROSS JOIN LATERAL jsonb_array_elements(pin.snapshot#>'{nodeFlow,nodes}') node(item)
            WHERE (receiver.tenant_id, receiver.project_id, receiver.id)
                = (dependency.tenant_id, dependency.target_project_id, dependency.target_record_id)
                AND receiver.archived_at IS NULL
                AND (dependency.target_node_id = '' OR node.item->>'id' = dependency.target_node_id)
                AND node.item->>'autoCompleteOnDeliverables' = 'true'
        ));
$$;
