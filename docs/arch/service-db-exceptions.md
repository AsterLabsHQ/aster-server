# 服务数据库例外清单

由 `cmd/archmap` 生成。按目标归属统计，每个账号每张表只计一次例外，写入与行锁可同时出现。基础设施、视图、函数另见[完整授权](../../internal/data/schema/service_grants.sql)。

S、I、U、D 分别表示 SELECT、INSERT、UPDATE、DELETE，L 表示锁定读取。含 L 且不含 U 时，UPDATE 限定到一列。任务编号见[架构门禁](architecture-guard.md#服务数据库授权)。

来源按 `internal/` 下的包、接收者和函数名列出，匿名函数归入外层函数。`SQL` 表示数据库函数，`VIEW` 表示传递行锁的视图。扫描从各节的 `cmd/<服务名>` 入口展开，也计入自有表允许操作触发的函数。已绑定但未调用的回调、同名同签名接口的其他实现、可达函数内不可达的闭包均可能多计。

## identity

本服务 27 张，跨服务只读 27 张，例外 75 张（写入 70 张，锁定读取 16 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `agent_attempts` | agent | SIUL | B2-H B2-L1 | `data/agent.Service.Finish`、`data/agent.Service.Renew`、`data/agent.Service.Stopped`、`data/agent.Service.admit`、`data/agent.Service.changeRun`、`data/agent.Service.issueRunToken`、`data/agent.Service.lockAttempt`、`data/agent.Service.retireAttempt` |
| `agent_audits` | agent | I | B2-H | `data/agent.Service.write` |
| `agent_configs` | agent | SI | B2-H | `data/agent.Service.Publish` |
| `agent_limits` | agent | SIUL | B2-H B2-L1 | `data/agent.Service.Publish`、`data/agent.Service.SetLimits`、`data/agent.Service.lockExecution`、`data/agent.runTarget.pin` |
| `agent_questions` | agent | SIU | B2-H | `data/agent.Service.Ask`、`data/agent.Service.changeRun` |
| `agent_receipts` | agent | SI | B2-H | `data/agent.Service.Register`、`data/agent.Service.write`、`data/agent.actionReceipt`、`data/agent.attemptLock.recordIssue` |
| `agent_run_activities` | agent | SI | B2-H | `data/agent.appendActivityTx`、`data/agent.appendState` |
| `agent_runs` | agent | SIUL | B2-H B2-L1 | `data/agent.Service.ActOnRun`、`data/agent.Service.admit`、`data/agent.Service.cancelRuntimeRuns`、`data/agent.Service.lockExecution`、`data/agent.Service.loseAttempt`、`data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.appendActivityTx`、`data/agent.runTarget.insertRun`、`data/agent.shortenDeadlines` |
| `agent_runtimes` | agent | SIUL | B2-H B2-L1 | `data/agent.Service.IssueRuntime`、`data/agent.Service.Register`、`data/agent.Service.RevokeRuntime`、`data/agent.Service.RotateRuntime`、`data/agent.Service.lockRuntimeBinding`、`data/agent.lockActiveRuntime`、`data/agent.lockRuntime`、`data/agent.recordHeartbeat` |
| `agent_usage` | agent | SI | B2-H | `data/agent.appendUsage` |
| `agents` | agent | SIUL | B2-H B2-L1 | `data/agent.Service.LoadPinnedConfigTx`、`data/agent.Service.Publish`、`data/agent.runTarget.pin` |
| `application_access_tokens` | openplatform | SID | B2-H | `data/openplatform.Service.IssueApplicationToken`、`data/openplatform.deleteApplicationTokens` |
| `application_installations` | openplatform | SIUL | B2-H B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/openplatform.Service.InstallApplication`、`data/openplatform.Service.IssueApplicationToken`、`data/openplatform.Service.RotateApplicationSecret`、`data/openplatform.Service.UninstallApplication`、`data/openplatform.findApplicationInstallation`、`data/openplatform.lockEventInstallation`、`data/openplatform.requireEventInstallationScope`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_management_audit` | openplatform | I | B2-H | `data/openplatform.appendApplicationManagementAudit` |
| `application_project_grants` | openplatform | SIUDL | B2-H B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/openplatform.Service.RemoveApplicationProjectGrant`、`data/openplatform.Service.SetApplicationProjectGrant`、`data/openplatform.Service.UninstallApplication`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `applications` | openplatform | SI | B2-H | `data/openplatform.Service.CreateApplication` |
| `automation_record_date_values` | automation | SID | B1b/C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | B1b/C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `cross_project_node_start_jobs` | planning | SID | B1b/C3/D5 | `SQL enqueue_cross_project_node_start_jobs`、`data/planning.Service.WorkItemPlanningHooks` |
| `cross_project_plan_date_rules` | planning | SIUD | B1b/C3 | `data/planning.crossProjectPlanDateRuleRow.write` |
| `cross_space_event_authorizations` | workitem | SI | D5 | `SQL capture_cross_space_event_authorizations` |
| `cross_space_record_links` | workitem | SI | B1b | `data/crossspace.Service.createCrossSpaceRecordLinkInTransaction` |
| `cross_space_relations` | workitem | SL | B2-L3 | `data/crossspace.loadCrossSpaceRelation` |
| `cross_space_sync_jobs` | workitem | SIU | B1b/C6 | `data/crossspace.Service.enqueueCrossSpaceFlowOnReviewIssueClosure`、`data/crossspace.enqueueCrossSpaceFlowTargetWake`、`data/crossspace.insertCrossSpaceSyncCandidates` |
| `event_subscriptions` | openplatform | SIUL | B2-H B2-L1 | `data/openplatform.Service.ActivateVerifiedWebhook`、`data/openplatform.Service.CreateEventSubscription`、`data/openplatform.Service.DeleteEventSubscription`、`data/openplatform.loadEventSubscription`、`data/openplatform.revokeEventSubscriptionsForGrant` |
| `event_webhook_deliveries` | openplatform | SU | B2-H | `data/openplatform.Service.ReplayWebhookDelivery` |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SU | B1b/C4 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx` |
| `media_runs` | asset | SD | B1b/C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | C6 | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | C6 | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | C6 | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | C6 | `data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | C6 | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notifications` | notification | SIU | C6 | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.notifyAgentRunTx`、`data/notification.writeFollowerNotifications` |
| `member_record_import_notifications` | notification | SI | C6 | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | C6 | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | C6 | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | C6 | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx` |
| `project_cross_space_field_binding_revisions` | workitem | SIU | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_cross_space_field_bindings` | workitem | SIUD | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_members` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess` |
| `project_record_flows` | project | SI | B1b/C2 | `data/definition.PinRecordFlowTx` |
| `project_record_number_series` | workitem | SU | B1b/C2 | `data/workitem.recordNumberingWriter.IssueRecordNumberTx` |
| `project_role_default_binding_members` | workitem | SD | C1/B1b | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `project_role_default_binding_revisions` | workitem | SU | C1/B1b | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `projects` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/identity.Service.deactivateTenantMember`、`data/identity.lockOrganizationReportingProjects`、`data/openplatform.lockEventProject`、`data/planning.applicationProjectRevision`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.lockCrossSpaceLinkWriteProjects` |
| `record_assignees` | workitem | SID | B1b | `data/workitem.recordAssignmentWriter.ReplaceRecordAssigneesTx` |
| `record_assignment_clocks` | workitem | SIU | B1b | `SQL sync_record_assignment_clock` |
| `record_field_clocks` | workitem | SIU | B1b | `SQL sync_record_field_clocks` |
| `record_file_bindings` | workitem | SID | B1b | `data/workitem.replaceRecordAttachments` |
| `record_links` | workitem | SI | B1b | `data/workitem.insertRecordLink` |
| `record_node_assignees` | workitem | SID | B1b | `data/workitem.recordNodeWriter.DeleteRecordNodeAssigneesTx`、`data/workitem.recordNodeWriter.InsertRecordNodeAssigneeSetsTx` |
| `record_node_attempts` | workitem | SIU | B1b | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SD | C1/B1b | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | C1/B1b | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_roster_stamps` | workitem | SIU | B1b | `SQL advance_record_node_roster_stamp` |
| `record_node_task_bindings` | planning | SIUD | B1b/C3 | `data/planning.saveRecordTaskNodeBinding` |
| `record_plan_activity_dependencies` | planning | SI | B1b/C3 | `data/planning.insertRecordNodePresets`、`data/planning.insertTaskTemplateNodeDependencies` |
| `record_plan_activity_durations` | planning | SIUD | B1b/C3 | `data/planning.saveRecordPlanPlannedDuration` |
| `record_plan_baselines` | planning | SD | B1b/C3 | `data/planning.deleteRecordPlanBaselinesForRecordTx` |
| `record_plan_generated_deliverables` | planning | SIU | B1b/C3 | `data/planning.createRecordPlanDeliverable`、`data/planning.recoverTrimmedRecordReviewElement`、`data/planning.trimReviewElementDeliverableBindingTx` |
| `record_plan_pending_date_rules` | planning | SI | B1b/C3 | `data/planning.markRecordCreateDateRulesPendingTx` |
| `record_plan_revisions` | planning | SI | B1b/C3 | `data/planning.insertRecordPlanRevision` |
| `record_plan_template_date_rules` | planning | SI | B1b/C3 | `data/planning.insertTaskTemplateScheduleRules` |
| `record_review_issues` | workitem | SU | B1b/C2 | `data/review.MoveReviewIssueGatesTx` |
| `record_role_assignments` | workitem | SID | B1b | `data/workitem.recordAssignmentWriter.ReplaceRecordRoleAssignmentsTx` |
| `records` | workitem | SIUL | B1b B2-L3 | `data/agent.runTarget.lockRecord`、`data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx`、`data/workitem.recordCommandWriter.BumpRecordRevisionTx`、`data/workitem.recordCommandWriter.CreateRecordTx`、`data/workitem.recordCommandWriter.IncrementRecordRevisionTx`、`data/workitem.recordCommandWriter.TouchRecordRevisionTx`、`data/workitem.recordCommandWriter.UpdateActiveRecordAttributesTx`、`data/workitem.recordCommandWriter.UpdateDeliverableNodeStatusTx`、`data/workitem.recordCommandWriter.UpdateRecordNodeOutcomeTx`、`data/workitem.recordCommandWriter.UpdateRecordTx` |
| `search_documents` | insights | SIUD | B1b/C5 | `data/search.upsertSearchDocuments` |
| `space_business_line_directories` | project | SL | B2-L3 | `data/workitem.readCreateBusinessLineDirectoryRevision`、`data/workitem.resolveBusinessLineNodeGrant`、`data/workitem.resolveRecordBusinessLine` |
| `spaces` | project | SL | B2-L3 | `data/definition.lockCrossSpaceSpacePair`、`data/definition.shareActiveCrossSpaceSpacePair`、`data/definition.spaceAccess`、`data/identity.Service.deactivateTenantMember`、`data/identity.lockOrganizationDirectorySpaces` |
| `task_dependencies` | planning | SI | B1b/C3 | `data/planning.instantiateTaskTemplate` |
| `task_template_applications` | planning | SI | B1b/C3 | `data/planning.applyTaskTemplateInTransaction` |
| `tasks` | planning | SI | B1b/C3 | `data/planning.Service.WorkItemPlanningHooks` |

## insights

本服务 19 张，跨服务只读 37 张，例外 72 张（写入 56 张，锁定读取 20 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `agent_attempts` | agent | SU | C6 | `data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 B2-L1 | `data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | B2-L1 | `data/agent.lockActiveRuntime` |
| `agents` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_record_date_values` | automation | SID | B1b/C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | B1b/C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `cross_project_node_start_jobs` | planning | SID | B1b/C3/D5 | `SQL enqueue_cross_project_node_start_jobs`、`data/planning.Service.WorkItemPlanningHooks` |
| `cross_project_plan_date_rules` | planning | SIUD | B1b/C3 | `data/planning.crossProjectPlanDateRuleRow.write` |
| `cross_space_event_authorizations` | workitem | I | D5 | `SQL capture_cross_space_event_authorizations` |
| `cross_space_record_links` | workitem | SI | B1b | `data/crossspace.Service.createCrossSpaceRecordLinkInTransaction` |
| `cross_space_relations` | workitem | SL | B2-L3 | `data/crossspace.loadCrossSpaceRelation` |
| `cross_space_sync_jobs` | workitem | SIU | B1b/C6 | `data/crossspace.Service.enqueueCrossSpaceFlowOnReviewIssueClosure`、`data/crossspace.enqueueCrossSpaceFlowTargetWake`、`data/crossspace.insertCrossSpaceSyncCandidates` |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SU | B1b/C4 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx` |
| `media_runs` | asset | SD | B1b/C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | C7 | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | C7 | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | C7 | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | C7 | `data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | C7 | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notifications` | notification | SIU | C7 | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.notifyAgentRunTx`、`data/notification.writeFollowerNotifications` |
| `member_record_import_notifications` | notification | SI | C7 | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | C7 | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | C7 | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | C7 | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx` |
| `project_cross_space_field_binding_revisions` | workitem | SIU | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_cross_space_field_bindings` | workitem | SIUD | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_members` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/search.lockRecentSearchTarget` |
| `project_record_flows` | project | SI | B1b/C2 | `data/definition.PinRecordFlowTx` |
| `project_record_number_series` | workitem | SU | B1b/C2 | `data/workitem.recordNumberingWriter.IssueRecordNumberTx` |
| `project_role_default_binding_members` | workitem | SD | B1b/C1 | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `project_role_default_binding_revisions` | workitem | SU | B1b/C1 | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `projects` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/definition.manageProjectConfiguration`、`data/planning.applicationProjectRevision`、`data/query/panorama.lockPanoramaProjectsForWrite`、`data/search.lockRecentSearchTarget`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.lockCrossSpaceLinkWriteProjects` |
| `record_assignees` | workitem | SID | B1b | `data/workitem.recordAssignmentWriter.ReplaceRecordAssigneesTx` |
| `record_assignment_clocks` | workitem | SIU | B1b | `SQL sync_record_assignment_clock` |
| `record_field_clocks` | workitem | SIU | B1b | `SQL sync_record_field_clocks` |
| `record_file_bindings` | workitem | SID | B1b | `data/workitem.replaceRecordAttachments` |
| `record_links` | workitem | SI | B1b | `data/workitem.insertRecordLink` |
| `record_node_assignees` | workitem | SID | B1b | `data/workitem.recordNodeWriter.DeleteRecordNodeAssigneesTx`、`data/workitem.recordNodeWriter.InsertRecordNodeAssigneeSetsTx` |
| `record_node_attempts` | workitem | SIU | B1b | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SD | B1b/C1 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | B1b/C1 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_roster_stamps` | workitem | SIU | B1b | `SQL advance_record_node_roster_stamp` |
| `record_node_task_bindings` | planning | SIUD | B1b/C3 | `data/planning.saveRecordTaskNodeBinding` |
| `record_plan_activity_dependencies` | planning | SI | B1b/C3 | `data/planning.insertRecordNodePresets`、`data/planning.insertTaskTemplateNodeDependencies` |
| `record_plan_activity_durations` | planning | SIUD | B1b/C3 | `data/planning.saveRecordPlanPlannedDuration` |
| `record_plan_baselines` | planning | SD | B1b/C3 | `data/planning.deleteRecordPlanBaselinesForRecordTx` |
| `record_plan_generated_deliverables` | planning | SIU | B1b/C3 | `data/planning.createRecordPlanDeliverable`、`data/planning.recoverTrimmedRecordReviewElement`、`data/planning.trimReviewElementDeliverableBindingTx` |
| `record_plan_pending_date_rules` | planning | SI | B1b/C3 | `data/planning.markRecordCreateDateRulesPendingTx` |
| `record_plan_revisions` | planning | SI | B1b/C3 | `data/planning.insertRecordPlanRevision` |
| `record_plan_template_date_rules` | planning | SI | B1b/C3 | `data/planning.insertTaskTemplateScheduleRules` |
| `record_review_issues` | workitem | SU | B1b/C2 | `data/review.MoveReviewIssueGatesTx` |
| `record_role_assignments` | workitem | SID | B1b | `data/workitem.recordAssignmentWriter.ReplaceRecordRoleAssignmentsTx` |
| `records` | workitem | SIUL | B1b B2-L3 | `data/agent.runTarget.lockRecord`、`data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx`、`data/search.recentSearchTargetScope.lockResource`、`data/workitem.recordCommandWriter.BumpRecordRevisionTx`、`data/workitem.recordCommandWriter.CreateRecordTx`、`data/workitem.recordCommandWriter.IncrementRecordRevisionTx`、`data/workitem.recordCommandWriter.TouchRecordRevisionTx`、`data/workitem.recordCommandWriter.UpdateActiveRecordAttributesTx`、`data/workitem.recordCommandWriter.UpdateDeliverableNodeStatusTx`、`data/workitem.recordCommandWriter.UpdateRecordNodeOutcomeTx`、`data/workitem.recordCommandWriter.UpdateRecordTx` |
| `space_audit_events` | project | I | C7 | `data/definition.AppendSpaceEventTx` |
| `space_business_line_directories` | project | SL | B2-L3 | `data/workitem.readCreateBusinessLineDirectoryRevision`、`data/workitem.resolveBusinessLineNodeGrant`、`data/workitem.resolveRecordBusinessLine` |
| `space_event_outbox` | project | SI | C7 | `data/outbox.AppendSpaceEventOutbox` |
| `spaces` | project | SL | B2-L3 | `data/definition.lockCrossSpaceSpacePair`、`data/definition.manageProjectConfiguration`、`data/definition.shareActiveCrossSpaceSpacePair`、`data/definition.spaceAccess`、`data/search.lockRecentSearchTarget`、`data/views.Service.resolveMetricBoardScope`、`data/views.spaceAccess` |
| `task_dependencies` | planning | SI | B1b/C3 | `data/planning.instantiateTaskTemplate` |
| `task_template_applications` | planning | SI | B1b/C3 | `data/planning.applyTaskTemplateInTransaction` |
| `tasks` | planning | SI | B1b/C3 | `data/planning.Service.WorkItemPlanningHooks` |
| `tenant_admins` | identity | SL | B2-L1 | `data/identity.RequireTenantAdminTx`、`data/planning.lockTenantAdminSubject`、`data/workitem.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities`、`data/search.lockRecentSearchMember` |
| `tenant_permission_groups` | identity | SL | B2-L1 | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/query/panorama.lockPanoramaSourceGroupsForWrite`、`data/search.recentSearchTargetScope.lockResource`、`data/views.lockProjectViewReadableGroups`、`data/views.projectViewAccess.lockRecordVisibilityGroups`、`data/views.validatePanoramaViewGroups`、`data/views.validateViewAccessGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenant_planning_teams` | planning | SL | B2-L3 | `data/query/panorama.lockPanoramaWorkloadDefaultTeams` |
| `tenants` | identity | SL | B2-L1 | `data/agent.runTarget.lockMembers`、`data/definition.lockTenantDirectory`、`data/identity.lockTenantDirectory`、`data/planning.lockTenantDirectoryTx`、`data/search.lockRecentSearchMember`、`data/views.lockTenantDirectory`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities`、`data/identity.RequireTenantAdminTx`、`data/search.lockRecentSearchMember`、`data/workitem.lockTenantAdminSubject` |

## planning

本服务 29 张，跨服务只读 33 张，例外 59 张（写入 42 张，锁定读取 22 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `account_sessions` | identity | SL | B2-L1 | `data/identity.Service.RequirePlatformAdminSessionTx` |
| `agent_attempts` | agent | SU | C6 | `data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 B2-L1 | `data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | B2-L1 | `data/agent.lockActiveRuntime` |
| `agents` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_record_date_values` | automation | SID | C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `cross_space_event_authorizations` | workitem | I | D5 | `SQL capture_cross_space_event_authorizations` |
| `cross_space_record_links` | workitem | SI | B1b | `data/crossspace.Service.createCrossSpaceRecordLinkInTransaction` |
| `cross_space_relations` | workitem | SL | B2-L3 | `data/crossspace.loadCrossSpaceRelation` |
| `cross_space_sync_jobs` | workitem | SIU | C6 | `data/crossspace.Service.enqueueCrossSpaceFlowOnReviewIssueClosure`、`data/crossspace.enqueueCrossSpaceFlowTargetWake`、`data/crossspace.insertCrossSpaceSyncCandidates` |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SU | B1b/C4 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx` |
| `media_runs` | asset | SD | B1b/C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | C6 | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | C6 | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | C6 | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | C6 | `data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | C6 | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notifications` | notification | SIUL | C6 B2-L1 | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotificationActionSeedTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.notifyAgentRunTx`、`data/notification.writeFollowerNotifications` |
| `member_record_import_notifications` | notification | SI | C6 | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | C6 | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | C6 | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | C6 | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx` |
| `platform_admins` | identity | SL | B2-L1 | `data/identity.Service.RequirePlatformAdminSessionTx` |
| `project_cross_space_field_binding_revisions` | workitem | SIU | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_cross_space_field_bindings` | workitem | SIUD | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_members` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess` |
| `project_record_flows` | project | SI | B1b/C2 | `data/definition.PinRecordFlowTx` |
| `project_record_number_series` | workitem | SU | B1b/C2 | `data/workitem.recordNumberingWriter.IssueRecordNumberTx` |
| `project_role_default_binding_members` | workitem | SD | B1b/C1 | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `project_role_default_binding_revisions` | workitem | SU | B1b/C1 | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `projects` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/planning.applicationProjectRevision`、`data/planning.lockCrossProjectWriteProjects`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.lockCrossSpaceLinkWriteProjects` |
| `record_assignees` | workitem | SID | C3 | `data/workitem.recordAssignmentWriter.ReplaceRecordAssigneesTx` |
| `record_assignment_clocks` | workitem | SIU | C3 | `SQL sync_record_assignment_clock` |
| `record_field_clocks` | workitem | SIU | C3 | `SQL sync_record_field_clocks` |
| `record_file_bindings` | workitem | SID | C3 | `data/workitem.replaceRecordAttachments` |
| `record_links` | workitem | SID | C3 | `data/workitem.Service.deleteAuthorizedLinkInTransaction`、`data/workitem.insertRecordLink` |
| `record_node_assignees` | workitem | SID | C3 | `data/workitem.recordNodeWriter.DeleteRecordNodeAssigneesTx`、`data/workitem.recordNodeWriter.InsertRecordNodeAssigneeSetsTx` |
| `record_node_attempts` | workitem | SIU | C3 | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SD | B1b/C1 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | B1b/C1 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_roster_stamps` | workitem | SIU | C3 | `SQL advance_record_node_roster_stamp` |
| `record_review_issues` | workitem | SU | B1b/C2 | `data/review.MoveReviewIssueGatesTx` |
| `record_role_assignments` | workitem | SID | C3 | `data/workitem.recordAssignmentWriter.ReplaceRecordRoleAssignmentsTx` |
| `records` | workitem | SIUL | C3 B2-L3 | `data/agent.runTarget.lockRecord`、`data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx`、`data/planning.createRecordPlanBaselineInTx`、`data/planning.lockScheduleRecordClosure`、`data/workitem.recordCommandWriter.BumpRecordRevisionTx`、`data/workitem.recordCommandWriter.CreateRecordTx`、`data/workitem.recordCommandWriter.IncrementRecordRevisionTx`、`data/workitem.recordCommandWriter.TouchRecordRevisionTx`、`data/workitem.recordCommandWriter.UpdateActiveRecordAttributesTx`、`data/workitem.recordCommandWriter.UpdateDeliverableNodeStatusTx`、`data/workitem.recordCommandWriter.UpdateRecordNodeOutcomeTx`、`data/workitem.recordCommandWriter.UpdateRecordTx` |
| `search_documents` | insights | SIUD | C5 | `data/search.upsertSearchDocuments` |
| `space_business_line_directories` | project | SL | B2-L3 | `data/workitem.readCreateBusinessLineDirectoryRevision`、`data/workitem.resolveBusinessLineNodeGrant`、`data/workitem.resolveRecordBusinessLine` |
| `spaces` | project | SL | B2-L3 | `data/definition.lockCrossSpaceSpacePair`、`data/definition.shareActiveCrossSpaceSpacePair`、`data/definition.spaceAccess` |
| `tenant_admins` | identity | SL | B2-L1 | `data/planning.lockTenantAdminSubject`、`data/workitem.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities` |
| `tenant_permission_groups` | identity | SL | B2-L1 | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenants` | identity | SL | B2-L1 | `data/agent.runTarget.lockMembers`、`data/definition.lockTenantDirectory`、`data/planning.lockTenantDirectoryTx`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities`、`data/identity.lockUserAccount`、`data/workitem.lockTenantAdminSubject` |

## project

本服务 35 张，跨服务只读 42 张，例外 76 张（写入 66 张，锁定读取 17 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `agent_attempts` | agent | SU | C6 | `data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 B2-L1 | `data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | B2-L1 | `data/agent.lockActiveRuntime` |
| `agents` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/query/metrics.lockDigestInstallationProjects`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_collection_batches` | automation | SU | B2-H | `data/automation.Service.DeleteAutomationRule` |
| `automation_record_date_values` | automation | SID | B1b/C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | B1b/C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `automation_rule_progress` | automation | I | B2-H | `data/automation.persistAutomationRule` |
| `automation_rule_revisions` | automation | SI | B2-H | `data/automation.persistAutomationRule` |
| `automation_rules` | automation | SIU | B2-H | `data/automation.Service.DeleteAutomationRule`、`data/automation.persistAutomationRule` |
| `automation_template_activations` | automation | SIU | B2-H | `data/automation.Service.ActivateProjectAutomationTemplate` |
| `cross_project_node_start_jobs` | planning | SID | B1b/C3/D5 | `SQL enqueue_cross_project_node_start_jobs`、`data/planning.Service.WorkItemPlanningHooks` |
| `cross_project_plan_date_rules` | planning | SIUD | B1b/C3 | `data/planning.crossProjectPlanDateRuleRow.write` |
| `cross_space_event_authorizations` | workitem | I | D5 | `SQL capture_cross_space_event_authorizations` |
| `cross_space_record_links` | workitem | SI | B1b | `data/crossspace.Service.createCrossSpaceRecordLinkInTransaction` |
| `cross_space_relations` | workitem | SL | B2-L3 | `data/crossspace.loadCrossSpaceRelation` |
| `cross_space_sync_jobs` | workitem | SIU | C6 | `data/crossspace.Service.enqueueCrossSpaceFlowOnReviewIssueClosure`、`data/crossspace.enqueueCrossSpaceFlowTargetWake`、`data/crossspace.insertCrossSpaceSyncCandidates` |
| `file_objects` | asset | SIDL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | B1b/C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SU | B1b/C4 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx` |
| `media_runs` | asset | SD | B1b/C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | B2-H | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | B2-H | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | B2-H | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | B2-H | `data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | B2-H | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notifications` | notification | SIUL | B2-H B2-L1 | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotificationActionSeedTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.markVisibleMemberNotificationsRead`、`data/notification.notifyAgentRunTx`、`data/notification.writeFollowerNotifications` |
| `member_record_import_notifications` | notification | SI | B2-H | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | B2-H | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | B2-H | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | B2-H | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx`、`data/notification.cancelChannelDeliveries` |
| `notification_channels` | notification | SIUL | B2-H B2-L1 | `data/notification.ProjectAutomationChannelTx`、`data/notification.Service.CreateSpaceNotificationChannel`、`data/notification.Service.DeleteSpaceNotificationChannel`、`data/notification.Service.UpdateSpaceNotificationChannel`、`data/notification.lockNotificationChannel` |
| `project_cross_project_date_rule_bindings` | planning | SIU | B1b/C3 | `data/planning.persistDateRuleBindingsTx` |
| `project_cross_space_field_binding_revisions` | workitem | SIU | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_cross_space_field_bindings` | workitem | SIUD | B1b | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_record_number_series` | workitem | SIU | C2 | `data/workitem.PersistRecordNumberSeriesTx`、`data/workitem.recordNumberingWriter.IssueRecordNumberTx` |
| `project_role_default_binding_members` | workitem | SD | C1/C2 | `data/workitem.ClearProjectRoleDefaultMemberTx`、`data/workitem.PruneProjectRoleDefaultBindingsTx` |
| `project_role_default_binding_revisions` | workitem | SU | C1/C2 | `data/workitem.ClearProjectRoleDefaultMemberTx`、`data/workitem.PruneProjectRoleDefaultBindingsTx` |
| `project_type_detail_chart_ids` | insights | SIU | C7 | `data/views.viewsWriter.PersistProjectDetailMetricChartIDs` |
| `project_views` | insights | SIU | C7 | `data/views.viewsWriter.InsertSharedProjectView`、`data/views.viewsWriter.MarkProjectViewDeleted`、`data/views.viewsWriter.UpdateSharedProjectView` |
| `record_assignees` | workitem | SID | C1/C2 | `data/workitem.ClearInactiveMemberAssignmentsTx`、`data/workitem.recordAssignmentWriter.ReplaceRecordAssigneesTx` |
| `record_assignment_clocks` | workitem | SIU | C2 | `SQL sync_record_assignment_clock` |
| `record_field_clocks` | workitem | SIU | C2 | `SQL sync_record_field_clocks` |
| `record_file_bindings` | workitem | SID | C2 | `data/workitem.replaceRecordAttachments` |
| `record_links` | workitem | SI | C2 | `data/workitem.insertRecordLink` |
| `record_node_assignees` | workitem | SID | C1/C2 | `data/workitem.ClearMemberNodeAssigneesTx`、`data/workitem.recordNodeWriter.DeleteRecordNodeAssigneesTx`、`data/workitem.recordNodeWriter.InsertRecordNodeAssigneeSetsTx` |
| `record_node_attempts` | workitem | SIU | C2 | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SD | C1/C2 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | C1/C2 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_roster_stamps` | workitem | SIU | C2 | `SQL advance_record_node_roster_stamp` |
| `record_node_task_bindings` | planning | SIUD | B1b/C3 | `data/planning.saveRecordTaskNodeBinding` |
| `record_plan_activity_dependencies` | planning | SI | B1b/C3 | `data/planning.insertRecordNodePresets`、`data/planning.insertTaskTemplateNodeDependencies` |
| `record_plan_activity_durations` | planning | SIUD | B1b/C3 | `data/planning.saveRecordPlanPlannedDuration` |
| `record_plan_baselines` | planning | SD | B1b/C3 | `data/planning.deleteRecordPlanBaselinesForRecordTx` |
| `record_plan_generated_deliverables` | planning | SIU | B1b/C3 | `data/planning.createRecordPlanDeliverable`、`data/planning.recoverTrimmedRecordReviewElement`、`data/planning.trimReviewElementDeliverableBindingTx` |
| `record_plan_pending_date_rules` | planning | SI | B1b/C3 | `data/planning.markRecordCreateDateRulesPendingTx` |
| `record_plan_revisions` | planning | SI | B1b/C3 | `data/planning.insertRecordPlanRevision` |
| `record_plan_template_date_rules` | planning | SI | B1b/C3 | `data/planning.insertTaskTemplateScheduleRules` |
| `record_review_issues` | workitem | SU | C2 | `data/review.MoveReviewIssueGatesTx` |
| `record_role_assignments` | workitem | SID | C1/C2 | `data/workitem.recordAssignmentWriter.RemoveMemberRecordRolesTx`、`data/workitem.recordAssignmentWriter.ReplaceRecordRoleAssignmentsTx` |
| `records` | workitem | SIUL | C2 B2-L3 | `data/agent.runTarget.lockRecord`、`data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx`、`data/workitem.ClearInactiveMemberAssignmentsTx`、`data/workitem.ClearMemberNodeAssigneesTx`、`data/workitem.ClearMemberRecordRolesTx`、`data/workitem.lockSharedAutomationWorkerSource`、`data/workitem.recordAccess.lockOrdinaryRecordWrite`、`data/workitem.recordCommandWriter.BumpRecordRevisionTx`、`data/workitem.recordCommandWriter.CreateRecordTx`、`data/workitem.recordCommandWriter.IncrementRecordRevisionTx`、`data/workitem.recordCommandWriter.TouchRecordRevisionTx`、`data/workitem.recordCommandWriter.UpdateActiveRecordAttributesTx`、`data/workitem.recordCommandWriter.UpdateDeliverableNodeStatusTx`、`data/workitem.recordCommandWriter.UpdateRecordNodeOutcomeTx`、`data/workitem.recordCommandWriter.UpdateRecordTx` |
| `search_documents` | insights | SIUD | B1b/C5 | `data/search.upsertSearchDocuments` |
| `task_dependencies` | planning | SI | B1b/C3 | `data/planning.instantiateTaskTemplate` |
| `task_template_applications` | planning | SI | B1b/C3 | `data/planning.applyTaskTemplateInTransaction` |
| `tasks` | planning | SI | B1b/C3 | `data/planning.Service.WorkItemPlanningHooks` |
| `tenant_admins` | identity | SL | B2-L1 | `data/planning.lockTenantAdminSubject`、`data/workitem.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities` |
| `tenant_permission_group_departments` | identity | SID | B2-G | `data/identity.updatePermissionGroupDepartments` |
| `tenant_permission_group_members` | identity | SID | B2-G | `data/identity.updatePermissionGroupMembers` |
| `tenant_permission_groups` | identity | SIUL | B2-G B2-L1 | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/definition.authorizeProjectTemplateUse`、`data/definition.loadSpacePermissionGroup`、`data/definition.lockSpaceUserGroups`、`data/definition.projectCreationPlan.previewGroups`、`data/identity.createPermissionGroup`、`data/identity.replacePermissionGroup`、`data/notification.lockMemberNotificationWrite`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenants` | identity | SL | B2-L1 | `data/agent.runTarget.lockMembers`、`data/definition.lockTenantDirectory`、`data/identity.lockTenantDirectory`、`data/planning.lockTenantDirectoryTx`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities`、`data/workitem.lockTenantAdminSubject` |

## workitem

本服务 32 张，跨服务只读 37 张，例外 50 张（写入 34 张，锁定读取 21 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `account_sessions` | identity | SL | B2-L1 | `data/identity.Service.RequirePlatformAdminSessionTx` |
| `agent_attempts` | agent | SU | C6 | `data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 B2-L1 | `data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | B2-L1 | `data/agent.lockActiveRuntime` |
| `agents` | agent | SL | B2-L1 | `data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/importexport.loadImportInstallationProof`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | B2-L1 | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_record_date_values` | automation | SID | C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `cross_project_node_start_jobs` | planning | SID | C3/D5 | `SQL enqueue_cross_project_node_start_jobs`、`data/planning.Service.WorkItemPlanningHooks` |
| `cross_project_plan_date_rules` | planning | SIUD | C3 | `data/planning.crossProjectPlanDateRuleRow.write` |
| `file_objects` | asset | SIDL | C4 B2-L2 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | C4 B2-L2 | `data/files.Client.Create`、`data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SIUL | C4 B2-L2 | `data/files.Client.Complete`、`data/files.Client.Create`、`data/files.Client.Sign`、`data/files.Client.load`、`data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.discardTx` |
| `media_runs` | asset | SD | C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | C6 | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | C6 | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | C6 | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | C6 | `data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | C6 | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notifications` | notification | SIUL | C6 B2-L1 | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotificationActionSeedTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.notifyAgentRunTx`、`data/notification.writeFollowerNotifications` |
| `member_record_import_notifications` | notification | SI | C6 | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | C6 | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | C6 | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | C6 | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx` |
| `platform_admins` | identity | SL | B2-L1 | `data/identity.Service.RequirePlatformAdminSessionTx` |
| `project_members` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess` |
| `project_record_flows` | project | SI | C2 | `data/definition.PinRecordFlowTx` |
| `projects` | project | SL | B2-L3 | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/crossspace.lockCrossSpaceDefinitionProjects`、`data/importexport.LockBatchErrorProjectScopeTx`、`data/planning.applicationProjectRevision`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.lockCrossSpaceLinkWriteProjects`、`data/workitem.lockRecordCreationProjects`、`data/workitem.manageProjectConfiguration` |
| `record_node_task_bindings` | planning | SIUD | C3 | `data/planning.saveRecordTaskNodeBinding` |
| `record_plan_activity_dependencies` | planning | SI | C3 | `data/planning.insertRecordNodePresets`、`data/planning.insertTaskTemplateNodeDependencies` |
| `record_plan_activity_durations` | planning | SIUD | C3 | `data/planning.saveRecordPlanPlannedDuration` |
| `record_plan_baselines` | planning | SD | C3 | `data/planning.deleteRecordPlanBaselinesForRecordTx` |
| `record_plan_generated_deliverables` | planning | SIU | C3 | `data/planning.createRecordPlanDeliverable`、`data/planning.recoverTrimmedRecordReviewElement`、`data/planning.trimReviewElementDeliverableBindingTx` |
| `record_plan_pending_date_rules` | planning | SI | C3 | `data/planning.markRecordCreateDateRulesPendingTx` |
| `record_plan_revisions` | planning | SI | C3 | `data/planning.insertRecordPlanRevision` |
| `record_plan_template_date_rules` | planning | SI | C3 | `data/planning.insertTaskTemplateScheduleRules` |
| `search_documents` | insights | SIUD | C5 | `data/search.removeRecordSearchDocuments`、`data/search.upsertSearchDocuments` |
| `space_business_line_directories` | project | SL | B2-L3 | `data/workitem.readCreateBusinessLineDirectoryRevision`、`data/workitem.resolveBusinessLineNodeGrant`、`data/workitem.resolveRecordBusinessLine` |
| `spaces` | project | SL | B2-L3 | `data/definition.lockCrossSpaceSpacePair`、`data/definition.shareActiveCrossSpaceSpacePair`、`data/definition.spaceAccess`、`data/workitem.manageProjectConfiguration`、`data/workitem.recordAccess.readNodeIntentMemberFence` |
| `task_dependencies` | planning | SI | C3 | `data/planning.instantiateTaskTemplate` |
| `task_template_applications` | planning | SI | C3 | `data/planning.applyTaskTemplateInTransaction` |
| `tasks` | planning | SI | C3 | `data/planning.Service.WorkItemPlanningHooks` |
| `tenant_admins` | identity | SL | B2-L1 | `data/planning.lockTenantAdminSubject`、`data/workitem.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities`、`data/workitem.recordAccess.readNodeIntentMemberFence` |
| `tenant_permission_groups` | identity | SL | B2-L1 | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenants` | identity | SL | B2-L1 | `data/agent.runTarget.lockMembers`、`data/definition.lockTenantDirectory`、`data/planning.lockTenantDirectoryTx`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | B2-L1 | `data/authzread.ShareMemberIdentities`、`data/identity.lockUserAccount`、`data/workitem.lockTenantAdminSubject`、`data/workitem.recordAccess.readNodeIntentMemberFence` |
