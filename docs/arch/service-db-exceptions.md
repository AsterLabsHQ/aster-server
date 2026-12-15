# 服务数据库例外清单

由 `cmd/archmap` 生成。按目标归属统计，每个账号每张表只计一次例外，写入与行锁可同时出现。基础设施、视图、函数另见[完整授权](../../internal/data/schema/service_grants.sql)。

S、I、U、D 分别表示 SELECT、INSERT、UPDATE、DELETE，L 表示锁定读取。含 L 且不含 U 时，UPDATE 限定到一列。任务编号见[架构门禁](architecture-guard.md#服务数据库授权)。

## identity

本服务 27 张，跨服务只读 27 张，例外 75 张（写入 70 张，锁定读取 16 张）。

| 表 | 归属 | 操作 | 任务 |
| --- | --- | --- | --- |
| `agent_attempts` | agent | SIUL | B2-H B2-L1 |
| `agent_audits` | agent | I | B2-H |
| `agent_configs` | agent | SI | B2-H |
| `agent_limits` | agent | SIUL | B2-H B2-L1 |
| `agent_questions` | agent | SIU | B2-H |
| `agent_receipts` | agent | SI | B2-H |
| `agent_run_activities` | agent | SI | B2-H |
| `agent_runs` | agent | SIUL | B2-H B2-L1 |
| `agent_runtimes` | agent | SIUL | B2-H B2-L1 |
| `agent_usage` | agent | SI | B2-H |
| `agents` | agent | SIUL | B2-H B2-L1 |
| `application_access_tokens` | openplatform | SID | B2-H |
| `application_installations` | openplatform | SIUL | B2-H B2-L1 |
| `application_management_audit` | openplatform | I | B2-H |
| `application_project_grants` | openplatform | SIUDL | B2-H B2-L1 |
| `applications` | openplatform | SI | B2-H |
| `automation_record_date_values` | automation | SID | B1b/C5 |
| `automation_record_node_dates` | automation | SID | B1b/C5 |
| `cross_project_node_start_jobs` | planning | SID | B1b/C3 |
| `cross_project_plan_date_rules` | planning | SIUD | B1b/C3 |
| `cross_space_event_authorizations` | workitem | SI | C1/B1b |
| `cross_space_record_links` | workitem | SI | C1/B1b |
| `cross_space_relations` | workitem | SL | B2-L3 |
| `cross_space_sync_jobs` | workitem | SIU | C1/B1b |
| `event_subscriptions` | openplatform | SIUL | B2-H B2-L1 |
| `event_webhook_deliveries` | openplatform | SU | B2-H |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 |
| `file_uploads` | asset | SU | B1b/C4 |
| `media_runs` | asset | SD | B1b/C4 |
| `member_agent_notifications` | notification | SI | C6 |
| `member_automation_notifications` | notification | SI | C6 |
| `member_comment_mention_notifications` | notification | SI | C6 |
| `member_follower_notifications` | notification | SI | C6 |
| `member_metric_digest_notifications` | notification | SI | C6 |
| `member_notifications` | notification | SIU | C6 |
| `member_record_import_notifications` | notification | SI | C6 |
| `member_review_issue_notifications` | notification | SI | C6 |
| `member_space_access_notifications` | notification | SI | C6 |
| `notification_channel_deliveries` | notification | SIU | C6 |
| `project_cross_space_field_binding_revisions` | workitem | SIU | C1/B1b |
| `project_cross_space_field_bindings` | workitem | SIUD | C1/B1b |
| `project_members` | project | SL | B2-L3 |
| `project_record_flows` | project | SI | C1 |
| `project_record_number_series` | workitem | SU | C1/B1b |
| `project_role_default_binding_members` | workitem | SD | C1/B1b |
| `project_role_default_binding_revisions` | workitem | SU | C1/B1b |
| `projects` | project | SL | B2-L3 |
| `record_assignees` | workitem | SID | C1/B1b |
| `record_assignment_clocks` | workitem | SIU | C1/B1b |
| `record_field_clocks` | workitem | SIU | C1/B1b |
| `record_file_bindings` | workitem | SID | C1/B1b |
| `record_links` | workitem | SI | C1/B1b |
| `record_node_assignees` | workitem | SID | C1/B1b |
| `record_node_attempts` | workitem | SIU | C1/B1b |
| `record_node_intent_items` | workitem | SD | C1/B1b |
| `record_node_intents` | workitem | SU | C1/B1b |
| `record_node_roster_stamps` | workitem | SIU | C1/B1b |
| `record_node_task_bindings` | planning | SIUD | B1b/C3 |
| `record_plan_activity_dependencies` | planning | SI | B1b/C3 |
| `record_plan_activity_durations` | planning | SIUD | B1b/C3 |
| `record_plan_baselines` | planning | SD | B1b/C3 |
| `record_plan_generated_deliverables` | planning | SIU | B1b/C3 |
| `record_plan_pending_date_rules` | planning | SI | B1b/C3 |
| `record_plan_revisions` | planning | SI | B1b/C3 |
| `record_plan_template_date_rules` | planning | SI | B1b/C3 |
| `record_review_issues` | workitem | SU | C1/B1b |
| `record_role_assignments` | workitem | SID | C1/B1b |
| `records` | workitem | SIUL | C1/B1b B2-L3 |
| `search_documents` | insights | SIUD | B1b/C5 |
| `space_business_line_directories` | project | SL | B2-L3 |
| `spaces` | project | SL | B2-L3 |
| `task_dependencies` | planning | SI | B1b/C3 |
| `task_template_applications` | planning | SI | B1b/C3 |
| `tasks` | planning | SI | B1b/C3 |

## insights

本服务 19 张，跨服务只读 37 张，例外 72 张（写入 56 张，锁定读取 20 张）。

| 表 | 归属 | 操作 | 任务 |
| --- | --- | --- | --- |
| `agent_attempts` | agent | SU | C6 |
| `agent_limits` | agent | SL | B2-L1 |
| `agent_run_activities` | agent | SI | C6 |
| `agent_runs` | agent | SIUL | C6 B2-L1 |
| `agent_runtimes` | agent | SL | B2-L1 |
| `agents` | agent | SL | B2-L1 |
| `application_installations` | openplatform | SL | B2-L1 |
| `application_project_grants` | openplatform | SL | B2-L1 |
| `automation_record_date_values` | automation | SID | B1b/C5 |
| `automation_record_node_dates` | automation | SID | B1b/C5 |
| `cross_project_node_start_jobs` | planning | SID | B1b/C3 |
| `cross_project_plan_date_rules` | planning | SIUD | B1b/C3 |
| `cross_space_event_authorizations` | workitem | I | B1b/C6 |
| `cross_space_record_links` | workitem | SI | B1b/C6 |
| `cross_space_relations` | workitem | SL | B2-L3 |
| `cross_space_sync_jobs` | workitem | SIU | B1b/C6 |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 |
| `file_uploads` | asset | SU | B1b/C4 |
| `media_runs` | asset | SD | B1b/C4 |
| `member_agent_notifications` | notification | SI | C7 |
| `member_automation_notifications` | notification | SI | C7 |
| `member_comment_mention_notifications` | notification | SI | C7 |
| `member_follower_notifications` | notification | SI | C7 |
| `member_metric_digest_notifications` | notification | SI | C7 |
| `member_notifications` | notification | SIU | C7 |
| `member_record_import_notifications` | notification | SI | C7 |
| `member_review_issue_notifications` | notification | SI | C7 |
| `member_space_access_notifications` | notification | SI | C7 |
| `notification_channel_deliveries` | notification | SIU | C7 |
| `project_cross_space_field_binding_revisions` | workitem | SIU | B1b/C6 |
| `project_cross_space_field_bindings` | workitem | SIUD | B1b/C6 |
| `project_members` | project | SL | B2-L3 |
| `project_record_flows` | project | SI | C7 |
| `project_record_number_series` | workitem | SU | B1b/C6 |
| `project_role_default_binding_members` | workitem | SD | B1b/C6 |
| `project_role_default_binding_revisions` | workitem | SU | B1b/C6 |
| `projects` | project | SL | B2-L3 |
| `record_assignees` | workitem | SID | B1b/C6 |
| `record_assignment_clocks` | workitem | SIU | B1b/C6 |
| `record_field_clocks` | workitem | SIU | B1b/C6 |
| `record_file_bindings` | workitem | SID | B1b/C6 |
| `record_links` | workitem | SI | B1b/C6 |
| `record_node_assignees` | workitem | SID | B1b/C6 |
| `record_node_attempts` | workitem | SIU | B1b/C6 |
| `record_node_intent_items` | workitem | SD | B1b/C6 |
| `record_node_intents` | workitem | SU | B1b/C6 |
| `record_node_roster_stamps` | workitem | SIU | B1b/C6 |
| `record_node_task_bindings` | planning | SIUD | B1b/C3 |
| `record_plan_activity_dependencies` | planning | SI | B1b/C3 |
| `record_plan_activity_durations` | planning | SIUD | B1b/C3 |
| `record_plan_baselines` | planning | SD | B1b/C3 |
| `record_plan_generated_deliverables` | planning | SIU | B1b/C3 |
| `record_plan_pending_date_rules` | planning | SI | B1b/C3 |
| `record_plan_revisions` | planning | SI | B1b/C3 |
| `record_plan_template_date_rules` | planning | SI | B1b/C3 |
| `record_review_issues` | workitem | SU | B1b/C6 |
| `record_role_assignments` | workitem | SID | B1b/C6 |
| `records` | workitem | SIUL | B1b/C6 B2-L3 |
| `space_audit_events` | project | I | C7 |
| `space_business_line_directories` | project | SL | B2-L3 |
| `space_event_outbox` | project | SI | C7 |
| `spaces` | project | SL | B2-L3 |
| `task_dependencies` | planning | SI | B1b/C3 |
| `task_template_applications` | planning | SI | B1b/C3 |
| `tasks` | planning | SI | B1b/C3 |
| `tenant_admins` | identity | SL | B2-L1 |
| `tenant_members` | identity | SL | B2-L1 |
| `tenant_permission_groups` | identity | SL | B2-L1 |
| `tenant_planning_teams` | planning | SL | B2-L3 |
| `tenants` | identity | SL | B2-L1 |
| `users` | identity | SL | B2-L1 |

## planning

本服务 29 张，跨服务只读 33 张，例外 59 张（写入 42 张，锁定读取 22 张）。

| 表 | 归属 | 操作 | 任务 |
| --- | --- | --- | --- |
| `account_sessions` | identity | SL | B2-L1 |
| `agent_attempts` | agent | SU | C6 |
| `agent_limits` | agent | SL | B2-L1 |
| `agent_run_activities` | agent | SI | C6 |
| `agent_runs` | agent | SIUL | C6 B2-L1 |
| `agent_runtimes` | agent | SL | B2-L1 |
| `agents` | agent | SL | B2-L1 |
| `application_installations` | openplatform | SL | B2-L1 |
| `application_project_grants` | openplatform | SL | B2-L1 |
| `automation_record_date_values` | automation | SID | C5 |
| `automation_record_node_dates` | automation | SID | C5 |
| `cross_space_event_authorizations` | workitem | I | C3 |
| `cross_space_record_links` | workitem | SI | C3 |
| `cross_space_relations` | workitem | SL | B2-L3 |
| `cross_space_sync_jobs` | workitem | SIU | C3 |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 |
| `file_uploads` | asset | SU | B1b/C4 |
| `media_runs` | asset | SD | B1b/C4 |
| `member_agent_notifications` | notification | SI | C6 |
| `member_automation_notifications` | notification | SI | C6 |
| `member_comment_mention_notifications` | notification | SI | C6 |
| `member_follower_notifications` | notification | SI | C6 |
| `member_metric_digest_notifications` | notification | SI | C6 |
| `member_notifications` | notification | SIUL | C6 B2-L1 |
| `member_record_import_notifications` | notification | SI | C6 |
| `member_review_issue_notifications` | notification | SI | C6 |
| `member_space_access_notifications` | notification | SI | C6 |
| `notification_channel_deliveries` | notification | SIU | C6 |
| `platform_admins` | identity | SL | B2-L1 |
| `project_cross_space_field_binding_revisions` | workitem | SIU | C3 |
| `project_cross_space_field_bindings` | workitem | SIUD | C3 |
| `project_members` | project | SL | B2-L3 |
| `project_record_flows` | project | SI | B1b/C2 |
| `project_record_number_series` | workitem | SU | C3 |
| `project_role_default_binding_members` | workitem | SD | C3 |
| `project_role_default_binding_revisions` | workitem | SU | C3 |
| `projects` | project | SL | B2-L3 |
| `record_assignees` | workitem | SID | C3 |
| `record_assignment_clocks` | workitem | SIU | C3 |
| `record_field_clocks` | workitem | SIU | C3 |
| `record_file_bindings` | workitem | SID | C3 |
| `record_links` | workitem | SID | C3 |
| `record_node_assignees` | workitem | SID | C3 |
| `record_node_attempts` | workitem | SIU | C3 |
| `record_node_intent_items` | workitem | SD | C3 |
| `record_node_intents` | workitem | SU | C3 |
| `record_node_roster_stamps` | workitem | SIU | C3 |
| `record_review_issues` | workitem | SU | C3 |
| `record_role_assignments` | workitem | SID | C3 |
| `records` | workitem | SIUL | C3 B2-L3 |
| `search_documents` | insights | SIUD | C5 |
| `space_business_line_directories` | project | SL | B2-L3 |
| `spaces` | project | SL | B2-L3 |
| `tenant_admins` | identity | SL | B2-L1 |
| `tenant_members` | identity | SL | B2-L1 |
| `tenant_permission_groups` | identity | SL | B2-L1 |
| `tenants` | identity | SL | B2-L1 |
| `users` | identity | SL | B2-L1 |

## project

本服务 35 张，跨服务只读 42 张，例外 76 张（写入 66 张，锁定读取 17 张）。

| 表 | 归属 | 操作 | 任务 |
| --- | --- | --- | --- |
| `agent_attempts` | agent | SU | C6 |
| `agent_limits` | agent | SL | B2-L1 |
| `agent_run_activities` | agent | SI | C6 |
| `agent_runs` | agent | SIUL | C6 B2-L1 |
| `agent_runtimes` | agent | SL | B2-L1 |
| `agents` | agent | SL | B2-L1 |
| `application_installations` | openplatform | SL | B2-L1 |
| `application_project_grants` | openplatform | SL | B2-L1 |
| `automation_collection_batches` | automation | SU | B2-H |
| `automation_record_date_values` | automation | SID | B2-H |
| `automation_record_node_dates` | automation | SID | B2-H |
| `automation_rule_progress` | automation | I | B2-H |
| `automation_rule_revisions` | automation | SI | B2-H |
| `automation_rules` | automation | SIU | B2-H |
| `automation_template_activations` | automation | SIU | B2-H |
| `cross_project_node_start_jobs` | planning | SID | B1b/C3 |
| `cross_project_plan_date_rules` | planning | SIUD | B1b/C3 |
| `cross_space_event_authorizations` | workitem | I | C2 |
| `cross_space_record_links` | workitem | SI | C2 |
| `cross_space_relations` | workitem | SL | B2-L3 |
| `cross_space_sync_jobs` | workitem | SIU | C2 |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 |
| `file_uploads` | asset | SU | B1b/C4 |
| `media_runs` | asset | SD | B1b/C4 |
| `member_agent_notifications` | notification | SI | B2-H |
| `member_automation_notifications` | notification | SI | B2-H |
| `member_comment_mention_notifications` | notification | SI | B2-H |
| `member_follower_notifications` | notification | SI | B2-H |
| `member_metric_digest_notifications` | notification | SI | B2-H |
| `member_notifications` | notification | SIUL | B2-H B2-L1 |
| `member_record_import_notifications` | notification | SI | B2-H |
| `member_review_issue_notifications` | notification | SI | B2-H |
| `member_space_access_notifications` | notification | SI | B2-H |
| `notification_channel_deliveries` | notification | SIU | B2-H |
| `notification_channels` | notification | SIUL | B2-H B2-L1 |
| `project_cross_project_date_rule_bindings` | planning | SIU | B1b/C3 |
| `project_cross_space_field_binding_revisions` | workitem | SIU | C2 |
| `project_cross_space_field_bindings` | workitem | SIUD | C2 |
| `project_record_number_series` | workitem | SIU | C2 |
| `project_role_default_binding_members` | workitem | SD | C2 |
| `project_role_default_binding_revisions` | workitem | SU | C2 |
| `project_type_detail_chart_ids` | insights | SIU | C7 |
| `project_views` | insights | SIU | C7 |
| `record_assignees` | workitem | SID | C2 |
| `record_assignment_clocks` | workitem | SIU | C2 |
| `record_field_clocks` | workitem | SIU | C2 |
| `record_file_bindings` | workitem | SID | C2 |
| `record_links` | workitem | SI | C2 |
| `record_node_assignees` | workitem | SID | C2 |
| `record_node_attempts` | workitem | SIU | C2 |
| `record_node_intent_items` | workitem | SD | C2 |
| `record_node_intents` | workitem | SU | C2 |
| `record_node_roster_stamps` | workitem | SIU | C2 |
| `record_node_task_bindings` | planning | SIUD | B1b/C3 |
| `record_plan_activity_dependencies` | planning | SI | B1b/C3 |
| `record_plan_activity_durations` | planning | SIUD | B1b/C3 |
| `record_plan_baselines` | planning | SD | B1b/C3 |
| `record_plan_generated_deliverables` | planning | SIU | B1b/C3 |
| `record_plan_pending_date_rules` | planning | SI | B1b/C3 |
| `record_plan_revisions` | planning | SI | B1b/C3 |
| `record_plan_template_date_rules` | planning | SI | B1b/C3 |
| `record_review_issues` | workitem | SU | C2 |
| `record_role_assignments` | workitem | SID | C2 |
| `records` | workitem | SIUL | C2 B2-L3 |
| `search_documents` | insights | SIUD | C7 |
| `task_dependencies` | planning | SI | B1b/C3 |
| `task_template_applications` | planning | SI | B1b/C3 |
| `tasks` | planning | SI | B1b/C3 |
| `tenant_admins` | identity | SL | B2-L1 |
| `tenant_members` | identity | SL | B2-L1 |
| `tenant_permission_group_departments` | identity | SID | B2-G |
| `tenant_permission_group_members` | identity | SID | B2-G |
| `tenant_permission_groups` | identity | SIUL | B2-G B2-L1 |
| `tenants` | identity | SL | B2-L1 |
| `users` | identity | SL | B2-L1 |

## workitem

本服务 32 张，跨服务只读 37 张，例外 50 张（写入 34 张，锁定读取 21 张）。

| 表 | 归属 | 操作 | 任务 |
| --- | --- | --- | --- |
| `account_sessions` | identity | SL | B2-L1 |
| `agent_attempts` | agent | SU | C6 |
| `agent_limits` | agent | SL | B2-L1 |
| `agent_run_activities` | agent | SI | C6 |
| `agent_runs` | agent | SIUL | C6 B2-L1 |
| `agent_runtimes` | agent | SL | B2-L1 |
| `agents` | agent | SL | B2-L1 |
| `application_installations` | openplatform | SL | B2-L1 |
| `application_project_grants` | openplatform | SL | B2-L1 |
| `automation_record_date_values` | automation | SID | C5 |
| `automation_record_node_dates` | automation | SID | C5 |
| `cross_project_node_start_jobs` | planning | SID | C3 |
| `cross_project_plan_date_rules` | planning | SIUD | C3 |
| `file_objects` | asset | SIDL | C4 B2-L2 |
| `file_quotas` | asset | SIUL | C4 B2-L2 |
| `file_uploads` | asset | SIUL | C4 B2-L2 |
| `media_runs` | asset | SD | C4 |
| `member_agent_notifications` | notification | SI | C6 |
| `member_automation_notifications` | notification | SI | C6 |
| `member_comment_mention_notifications` | notification | SI | C6 |
| `member_follower_notifications` | notification | SI | C6 |
| `member_metric_digest_notifications` | notification | SI | C6 |
| `member_notifications` | notification | SIUL | C6 B2-L1 |
| `member_record_import_notifications` | notification | SI | C6 |
| `member_review_issue_notifications` | notification | SI | C6 |
| `member_space_access_notifications` | notification | SI | C6 |
| `notification_channel_deliveries` | notification | SIU | C6 |
| `platform_admins` | identity | SL | B2-L1 |
| `project_members` | project | SL | B2-L3 |
| `project_record_flows` | project | SI | C2 |
| `projects` | project | SL | B2-L3 |
| `record_node_task_bindings` | planning | SIUD | C3 |
| `record_plan_activity_dependencies` | planning | SI | C3 |
| `record_plan_activity_durations` | planning | SIUD | C3 |
| `record_plan_baselines` | planning | SD | C3 |
| `record_plan_generated_deliverables` | planning | SIU | C3 |
| `record_plan_pending_date_rules` | planning | SI | C3 |
| `record_plan_revisions` | planning | SI | C3 |
| `record_plan_template_date_rules` | planning | SI | C3 |
| `search_documents` | insights | SIUD | C5 |
| `space_business_line_directories` | project | SL | B2-L3 |
| `spaces` | project | SL | B2-L3 |
| `task_dependencies` | planning | SI | C3 |
| `task_template_applications` | planning | SI | C3 |
| `tasks` | planning | SI | C3 |
| `tenant_admins` | identity | SL | B2-L1 |
| `tenant_members` | identity | SL | B2-L1 |
| `tenant_permission_groups` | identity | SL | B2-L1 |
| `tenants` | identity | SL | B2-L1 |
| `users` | identity | SL | B2-L1 |
