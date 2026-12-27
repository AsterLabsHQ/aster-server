# 服务数据库例外清单

由 `cmd/archmap` 生成。按目标归属统计，每个账号每张表只计一次例外，写入与行锁可同时出现。基础设施、视图、函数另见[完整授权](../../internal/data/schema/service_grants.sql)。

S、I、U、D 分别表示 SELECT、INSERT、UPDATE、DELETE，L 表示锁定读取。含 L 且不含 U 时，UPDATE 仅限只能为 NULL 的 `runtime_lock` 列。任务编号见[架构门禁](architecture-guard.md#服务数据库授权)。

来源按 `internal/` 下的包、接收者和函数名列出，匿名函数归入外层函数。`SQL` 表示数据库函数，`VIEW` 表示传递行锁的视图。扫描从各节的 `cmd/<服务名>` 入口展开，也计入自有表允许操作触发的函数。已绑定但未调用的回调、同名同签名接口的其他实现、可达函数内不可达的闭包均可能多计。

## identity

本服务 38 张，跨服务只读 20 张，例外 32 张（写入 29 张，锁定读取 12 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `agent_attempts` | agent | SIUL | hosted account-lock | `data/agent.Service.Finish`、`data/agent.Service.Renew`、`data/agent.Service.Stopped`、`data/agent.Service.admit`、`data/agent.Service.changeRun`、`data/agent.Service.issueRunToken`、`data/agent.Service.lockAttempt`、`data/agent.Service.retireAttempt` |
| `agent_audits` | agent | I | hosted | `data/agent.Service.write` |
| `agent_configs` | agent | SI | hosted | `data/agent.Service.Publish` |
| `agent_limits` | agent | SIUL | hosted account-lock | `data/agent.Service.Publish`、`data/agent.Service.SetLimits`、`data/agent.Service.lockExecution`、`data/agent.runTarget.pin` |
| `agent_questions` | agent | SIU | hosted | `data/agent.Service.Ask`、`data/agent.Service.changeRun` |
| `agent_receipts` | agent | SI | hosted | `data/agent.Service.Register`、`data/agent.Service.write`、`data/agent.actionReceipt`、`data/agent.attemptLock.recordIssue` |
| `agent_run_activities` | agent | SI | hosted | `data/agent.appendActivityTx`、`data/agent.appendState` |
| `agent_runs` | agent | SIUL | hosted account-lock | `data/agent.Service.ActOnRun`、`data/agent.Service.ReportActivities`、`data/agent.Service.admit`、`data/agent.Service.cancelRuntimeRuns`、`data/agent.Service.lockExecution`、`data/agent.Service.loseAttempt`、`data/agent.Service.transitionTx`、`data/agent.appendActivityTx`、`data/agent.runTarget.insertRun`、`data/agent.shortenDeadlines` |
| `agent_runtimes` | agent | SIUL | hosted account-lock | `data/agent.Service.IssueRuntime`、`data/agent.Service.Register`、`data/agent.Service.RevokeRuntime`、`data/agent.Service.RotateRuntime`、`data/agent.Service.lockRuntimeBinding`、`data/agent.lockActiveRuntime`、`data/agent.lockRuntime`、`data/agent.recordHeartbeat` |
| `agent_usage` | agent | SI | hosted | `data/agent.appendUsage` |
| `agents` | agent | SIUL | hosted account-lock | `data/agent.Service.LoadPinnedConfigTx`、`data/agent.Service.Publish`、`data/agent.runTarget.pin` |
| `application_access_tokens` | openplatform | SID | hosted | `data/openplatform.Service.IssueApplicationToken`、`data/openplatform.deleteApplicationTokens` |
| `application_installations` | openplatform | SIUL | hosted account-lock | `data/openplatform.Service.InstallApplication`、`data/openplatform.Service.IssueApplicationToken`、`data/openplatform.Service.RotateApplicationSecret`、`data/openplatform.Service.UninstallApplication`、`data/openplatform.findApplicationInstallation`、`data/openplatform.lockEventInstallation`、`data/openplatform.requireEventInstallationScope` |
| `application_management_audit` | openplatform | I | hosted | `data/openplatform.appendApplicationManagementAudit` |
| `application_project_grants` | openplatform | SIUDL | hosted account-lock | `data/openplatform.Service.PutApplicationProjectGrant`、`data/openplatform.Service.RemoveApplicationProjectGrant`、`data/openplatform.Service.UninstallApplication` |
| `applications` | openplatform | SI | hosted | `data/openplatform.Service.CreateApplication` |
| `cross_project_node_start_jobs` | planning | I | C1/C3/D5 | `SQL enqueue_cross_project_node_start_jobs` |
| `event_subscriptions` | openplatform | SIUL | hosted account-lock | `data/openplatform.Service.ActivateVerifiedWebhook`、`data/openplatform.Service.CreateEventSubscription`、`data/openplatform.Service.DeleteEventSubscription`、`data/openplatform.loadEventSubscription`、`data/openplatform.revokeEventSubscriptionsForGrant` |
| `event_webhook_deliveries` | openplatform | SU | hosted | `data/openplatform.Service.ReplayWebhookDelivery` |
| `invitation_role_jobs` | project | I | C1 | `data/definition.QueueInvitationRolesTx` |
| `member_agent_notifications` | notification | SI | C6 | `data/notification.notifyAgentRunTx` |
| `member_notifications` | notification | SI | C6 | `data/notification.NotifyNodeConsentRevokedTx`、`data/notification.notifyAgentRunTx` |
| `project_members` | project | SL | scope-lock | `data/authzread.projectRoleAccess` |
| `project_role_default_binding_members` | workitem | SD | C1 | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `project_role_default_binding_revisions` | workitem | SU | C1 | `data/workitem.ClearProjectRoleDefaultMemberTx` |
| `projects` | project | SL | scope-lock | `data/authzread.projectRoleAccess`、`data/identity.Service.deactivateTenantMember`、`data/identity.lockOrganizationReportingProjects`、`data/openplatform.lockEventProject` |
| `record_field_clocks` | workitem | SIU | C1 | `SQL sync_record_field_clocks` |
| `record_node_attempts` | workitem | SIU | C1 | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SU | C1 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | C1 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `records` | workitem | SUL | C1 scope-lock | `data/agent.runTarget.lockRecord`、`data/workitem.recordCommandWriter.IncrementRecordRevisionTx` |
| `spaces` | project | SL | scope-lock | `data/definition.spaceAccess`、`data/identity.Service.deactivateTenantMember`、`data/identity.lockOrganizationDirectorySpaces` |

## insights

本服务 21 张，跨服务只读 52 张，例外 14 张（写入 2 张，锁定读取 12 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `application_installations` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.applicationProjectRevisionWithLock` |
| `project_members` | project | SL | scope-lock | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/search.lockRecentSearchTarget` |
| `projects` | project | SL | scope-lock | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/definition.manageProjectConfiguration`、`data/query/panorama.lockPanoramaProjectsForWrite`、`data/search.lockRecentSearchTarget`、`data/workitem.applicationProjectRevisionWithLock` |
| `records` | workitem | SL | scope-lock | `data/search.recentSearchTargetScope.lockResource` |
| `space_audit_events` | project | I | C7 | `data/definition.AppendSpaceEventTx` |
| `space_event_outbox` | project | SI | C7 | `data/outbox.AppendSpaceEventOutbox` |
| `spaces` | project | SL | scope-lock | `data/definition.manageProjectConfiguration`、`data/search.lockRecentSearchTarget`、`data/views.Service.resolveMetricBoardScope`、`data/views.spaceAccess` |
| `tenant_admins` | identity | SL | account-lock | `data/identity.RequireTenantAdminTx` |
| `tenant_members` | identity | SL | account-lock | `data/search.lockRecentSearchMember` |
| `tenant_permission_groups` | identity | SL | account-lock | `data/authzread.MatchesPermissionGroup`、`data/query/panorama.lockPanoramaSourceGroupsForWrite`、`data/search.recentSearchTargetScope.lockResource`、`data/views.lockProjectViewReadableGroups`、`data/views.projectViewAccess.lockRecordVisibilityGroups`、`data/views.validatePanoramaViewGroups`、`data/views.validateViewAccessGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenant_planning_teams` | planning | SL | scope-lock | `data/query/panorama.lockPanoramaWorkloadDefaultTeams` |
| `tenants` | identity | SL | account-lock | `data/definition.lockTenantDirectory`、`data/identity.lockTenantDirectory`、`data/search.lockRecentSearchMember`、`data/views.lockTenantDirectory` |
| `users` | identity | SL | account-lock | `data/identity.RequireTenantAdminTx`、`data/search.lockRecentSearchMember` |

## planning

本服务 30 张，跨服务只读 39 张，例外 51 张（写入 35 张，锁定读取 20 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `account_sessions` | identity | SL | account-lock | `data/identity.requirePlatformAdminSessionTx` |
| `agent_attempts` | agent | SU | C6 | `data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | account-lock | `data/agent.runTarget.pin` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 account-lock | `data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | account-lock | `data/agent.lockActiveRuntime` |
| `agents` | agent | SL | account-lock | `data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_record_date_values` | automation | SID | C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `cross_space_event_authorizations` | workitem | I | D5 | `SQL capture_cross_space_event_authorizations` |
| `cross_space_relations` | workitem | SL | scope-lock | `data/crossspace.loadCrossSpaceRelation` |
| `cross_space_sync_jobs` | workitem | SIU | C6 | `data/crossspace.Service.enqueueCrossSpaceFlowOnReviewIssueClosure`、`data/crossspace.enqueueCrossSpaceFlowTargetWake`、`data/crossspace.insertCrossSpaceSyncCandidates` |
| `file_objects` | asset | SIDL | C4 asset-lock | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | C4 asset-lock | `data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SU | C4 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx` |
| `media_runs` | asset | SD | C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | C6 | `data/notification.notifyAgentRunTx` |
| `member_comment_mention_notifications` | notification | SI | C6 | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | C6 | `data/notification.writeCommentReplyNotifications`、`data/notification.writeFollowerNotifications` |
| `member_notifications` | notification | SIU | C6 | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.AppendWorkItemAssignedNotificationsTx`、`data/notification.AppendWorkItemNodeAssignedNotificationsTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.notifyAgentRunTx`、`data/notification.writeCommentReplyNotifications`、`data/notification.writeFollowerNotifications` |
| `member_personal_notifications` | notification | SI | C6 | `data/notification.AppendWorkItemAssignedNotificationsTx`、`data/notification.AppendWorkItemNodeAssignedNotificationsTx` |
| `member_record_import_notifications` | notification | SI | C6 | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | C6 | `data/notification.AppendReviewIssueNotificationsTx` |
| `platform_admins` | identity | SL | account-lock | `data/identity.requirePlatformAdminSessionTx` |
| `project_members` | project | SL | scope-lock | `data/authzread.projectRoleAccess` |
| `project_record_flows` | project | SI | C2 | `data/definition.PinRecordFlowTx` |
| `project_record_number_series` | workitem | SU | C2 | `data/workitem.recordNumberingWriter.IssueRecordNumberTx` |
| `projects` | project | SL | scope-lock | `data/authzread.projectRoleAccess`、`data/planning.applicationProjectRevision`、`data/planning.lockCrossProjectWriteProjects`、`data/workitem.applicationProjectRevisionWithLock` |
| `record_assignees` | workitem | SID | C3 | `data/workitem.recordAssignmentWriter.ReplaceRecordAssigneesTx` |
| `record_assignment_clocks` | workitem | SIU | C3 | `SQL sync_record_assignment_clock` |
| `record_field_clocks` | workitem | SIU | C3 | `SQL sync_record_field_clocks` |
| `record_file_bindings` | workitem | SID | C3 | `data/workitem.claimRecordAttachmentBinding`、`data/workitem.retireRecordAttachmentBinding` |
| `record_links` | workitem | SID | C3 | `data/workitem.Service.deleteAuthorizedLinkInTransaction`、`data/workitem.insertRecordLink` |
| `record_node_assignees` | workitem | SID | C3 | `data/workitem.recordNodeWriter.DeleteRecordNodeAssigneesTx`、`data/workitem.recordNodeWriter.InsertRecordNodeAssigneeSetsTx` |
| `record_node_attempts` | workitem | SIU | C3 | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SU | C3 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | C3 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_roster_stamps` | workitem | SIU | C3 | `SQL advance_record_node_roster_stamp` |
| `record_role_assignments` | workitem | SID | C3 | `data/workitem.recordAssignmentWriter.ReplaceRecordRoleAssignmentsTx` |
| `record_sprint_clocks` | workitem | SIU | C3 | `data/workitem.advanceSprintClocks` |
| `records` | workitem | SIUL | C3 scope-lock | `data/agent.runTarget.lockRecord`、`data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx`、`data/planning.createRecordPlanBaselineInTx`、`data/planning.lockRecordMutableForBaseline`、`data/planning.lockScheduleRecords`、`data/workitem.lockActiveSprintRowTx`、`data/workitem.recordCommandWriter.BumpRecordRevisionTx`、`data/workitem.recordCommandWriter.CreateRecordTx`、`data/workitem.recordCommandWriter.TouchRecordRevisionTx`、`data/workitem.recordCommandWriter.UpdateDeliverableNodeStatusTx`、`data/workitem.recordCommandWriter.UpdateRecordTx` |
| `search_documents` | insights | SIUD | C5 | `data/search.upsertSearchDocuments` |
| `space_business_line_directories` | project | SL | scope-lock | `data/workitem.readCreateBusinessLineDirectoryRevision`、`data/workitem.resolveBusinessLineNodeGrant`、`data/workitem.resolveRecordBusinessLine` |
| `sprint_scope_entries` | workitem | SIUD | C3 | `data/workitem.addActiveSprintScopeItemTx`、`data/workitem.closeActiveSprintScopeItemTx`、`data/workitem.completeSprintScopeTx`、`data/workitem.reopenSprintScopeTx`、`data/workitem.startSprintScopeTx`、`data/workitem.syncSprintScopeOnStatusChangeTx` |
| `tenant_admins` | identity | SL | account-lock | `data/planning.authorizeMemberWorkTimeTx`、`data/planning.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | account-lock | `data/authzread.ShareMemberIdentities`、`data/workitem.automationAssigneeIDs` |
| `tenant_permission_groups` | identity | SL | account-lock | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenants` | identity | SL | account-lock | `data/agent.runTarget.lockMembers`、`data/planning.lockTenantDirectoryTx`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | account-lock | `data/authzread.ShareMemberIdentities`、`data/identity.lockUserAccount`、`data/workitem.automationAssigneeIDs` |

## project

本服务 37 张，跨服务只读 51 张，例外 76 张（写入 66 张，锁定读取 18 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `agent_attempts` | agent | SU | C6 | `data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | account-lock | `data/agent.runTarget.pin` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 account-lock | `data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | account-lock | `data/agent.lockActiveRuntime` |
| `agents` | agent | SL | account-lock | `data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/query/metrics.lockDigestInstallationProjects`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_collection_batches` | automation | SU | hosted | `data/automation.Service.DeleteAutomationRule` |
| `automation_record_date_values` | automation | SID | C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `automation_rule_progress` | automation | I | hosted | `data/automation.persistAutomationRule` |
| `automation_rule_revisions` | automation | SI | hosted | `data/automation.persistAutomationRule` |
| `automation_rules` | automation | SIU | hosted | `data/automation.Service.DeleteAutomationRule`、`data/automation.persistAutomationRule` |
| `automation_template_activations` | automation | SIU | hosted | `data/automation.Service.ActivateProjectAutomationTemplate` |
| `cross_project_node_start_jobs` | planning | SID | C3/D5 | `SQL enqueue_cross_project_node_start_jobs`、`data/planning.Service.WorkItemPlanningHooks` |
| `cross_space_event_authorizations` | workitem | I | D5 | `SQL capture_cross_space_event_authorizations` |
| `cross_space_relations` | workitem | SL | scope-lock | `data/crossspace.loadCrossSpaceRelation` |
| `cross_space_sync_jobs` | workitem | SIU | C6 | `data/crossspace.Service.enqueueCrossSpaceFlowOnReviewIssueClosure`、`data/crossspace.enqueueCrossSpaceFlowTargetWake`、`data/crossspace.insertCrossSpaceSyncCandidates` |
| `file_objects` | asset | SIDL | C4 asset-lock | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | C4 asset-lock | `data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SU | C4 | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx` |
| `media_runs` | asset | SD | C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | hosted | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | hosted | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | hosted | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | hosted | `data/notification.writeCommentReplyNotifications`、`data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | hosted | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notification_preferences` | notification | SIUL | hosted account-lock | `data/notification.Service.UpdateMemberNotificationPreferences` |
| `member_notifications` | notification | SIUL | hosted account-lock | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.AppendWorkItemAssignedNotificationsTx`、`data/notification.AppendWorkItemNodeAssignedNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendProjectAccessNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.markVisibleMemberNotificationsRead`、`data/notification.notifyAgentRunTx`、`data/notification.writeCommentReplyNotifications`、`data/notification.writeFollowerNotifications` |
| `member_personal_notifications` | notification | SI | hosted | `data/notification.AppendWorkItemAssignedNotificationsTx`、`data/notification.AppendWorkItemNodeAssignedNotificationsTx` |
| `member_project_access_notifications` | notification | SIU | hosted | `data/notification.appendProjectAccessNotificationsTx` |
| `member_record_import_notifications` | notification | SI | hosted | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | hosted | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | hosted | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | hosted | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx`、`data/notification.cancelChannelDeliveries` |
| `notification_channels` | notification | SIUL | hosted account-lock | `data/notification.ProjectAutomationChannelTx`、`data/notification.Service.CreateSpaceNotificationChannel`、`data/notification.Service.DeleteSpaceNotificationChannel`、`data/notification.Service.UpdateSpaceNotificationChannel`、`data/notification.lockNotificationChannel` |
| `project_cross_project_date_rule_bindings` | planning | SIU | C3 | `data/planning.persistDateRuleBindingsTx` |
| `project_cross_space_field_binding_revisions` | workitem | SIU | C2 | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_cross_space_field_bindings` | workitem | SIUD | C2 | `data/crossspace.Service.persistCrossSpaceFieldBindings` |
| `project_record_number_series` | workitem | SIU | C2 | `data/workitem.PersistRecordNumberSeriesTx`、`data/workitem.recordNumberingWriter.IssueRecordNumberTx` |
| `project_role_default_binding_members` | workitem | SD | C1/C2 | `data/workitem.ClearProjectRoleDefaultMemberTx`、`data/workitem.PruneProjectRoleDefaultBindingsTx` |
| `project_role_default_binding_revisions` | workitem | SU | C1/C2 | `data/workitem.ClearProjectRoleDefaultMemberTx`、`data/workitem.PruneProjectRoleDefaultBindingsTx` |
| `project_type_detail_chart_ids` | insights | SIU | C7 | `data/views.viewsWriter.PersistProjectDetailMetricChartIDs` |
| `project_views` | insights | SIU | C7 | `data/views.viewsWriter.InsertSharedProjectView`、`data/views.viewsWriter.MarkProjectViewDeleted`、`data/views.viewsWriter.UpdateSharedProjectView` |
| `record_assignees` | workitem | SID | C1/C2 | `data/workitem.ClearInactiveMemberAssignmentsTx`、`data/workitem.recordAssignmentWriter.ReplaceRecordAssigneesTx` |
| `record_assignment_clocks` | workitem | SIU | C2 | `SQL sync_record_assignment_clock` |
| `record_comment_reactions` | workitem | SD | C1 | `data/workitem.ClearMemberCommentReactionsTx` |
| `record_field_clocks` | workitem | SIU | C2 | `SQL sync_record_field_clocks` |
| `record_file_bindings` | workitem | SID | C2 | `data/workitem.claimRecordAttachmentBinding`、`data/workitem.retireRecordAttachmentBinding` |
| `record_links` | workitem | SI | C2 | `data/workitem.insertRecordLink` |
| `record_node_assignees` | workitem | SID | C1/C2 | `data/workitem.ClearMemberNodeAssigneesTx`、`data/workitem.recordNodeWriter.InsertRecordNodeAssigneeSetsTx` |
| `record_node_attempts` | workitem | SIU | C2 | `data/workitem.recordNodeWriter.SaveRecordNodeAttemptsTx` |
| `record_node_intent_items` | workitem | SU | C1/C2 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_intents` | workitem | SU | C1/C2 | `data/workitem.revokeMemberPendingCosignIntentsTx` |
| `record_node_roster_stamps` | workitem | SIU | C2 | `SQL advance_record_node_roster_stamp` |
| `record_node_task_bindings` | planning | SIUD | C3 | `data/planning.saveRecordTaskNodeBinding` |
| `record_plan_activity_dependencies` | planning | SI | C3 | `data/planning.insertRecordNodePresets` |
| `record_plan_baselines` | planning | SD | C3 | `data/planning.deleteRecordPlanBaselinesForRecordTx` |
| `record_plan_generated_deliverables` | planning | SIU | C3 | `data/planning.createRecordPlanDeliverable`、`data/planning.recoverTrimmedRecordReviewElement`、`data/planning.trimReviewElementDeliverableBindingTx` |
| `record_plan_revisions` | planning | SI | C3 | `data/planning.insertRecordPlanRevision` |
| `record_presets` | workitem | SD | C2 | `data/workitem.DeleteRecordPresetsForTypesTx` |
| `record_review_issues` | workitem | SU | C2 | `data/review.MoveReviewIssueGatesTx` |
| `record_role_assignments` | workitem | SID | C1/C2 | `data/workitem.recordAssignmentWriter.RemoveMemberRecordRolesTx`、`data/workitem.recordAssignmentWriter.ReplaceRecordRoleAssignmentsTx` |
| `record_sprint_clocks` | workitem | SIU | C2 | `data/workitem.advanceSprintClocks` |
| `records` | workitem | SIUL | C2 scope-lock | `data/agent.runTarget.lockRecord`、`data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx`、`data/workitem.ClearInactiveMemberAssignmentsTx`、`data/workitem.ClearMemberNodeAssigneesTx`、`data/workitem.ClearMemberRecordRolesTx`、`data/workitem.lockActiveSprintRowTx`、`data/workitem.lockSharedAutomationWorkerSource`、`data/workitem.recordAccess.lockOrdinaryRecordWrite`、`data/workitem.recordCommandWriter.BumpRecordRevisionTx`、`data/workitem.recordCommandWriter.CreateRecordTx`、`data/workitem.recordCommandWriter.IncrementRecordRevisionTx`、`data/workitem.recordCommandWriter.TouchRecordRevisionTx`、`data/workitem.recordCommandWriter.UpdateDeliverableNodeStatusTx`、`data/workitem.recordCommandWriter.UpdateRecordTx` |
| `search_documents` | insights | SIUD | C5 | `data/search.upsertSearchDocuments` |
| `sprint_scope_entries` | workitem | SIUD | C2 | `data/workitem.addActiveSprintScopeItemTx`、`data/workitem.closeActiveSprintScopeItemTx`、`data/workitem.completeSprintScopeTx`、`data/workitem.reopenSprintScopeTx`、`data/workitem.startSprintScopeTx`、`data/workitem.syncSprintScopeOnStatusChangeTx` |
| `tasks` | planning | SI | C3 | `data/planning.Service.WorkItemPlanningHooks` |
| `tenant_admins` | identity | SL | account-lock | `data/planning.lockTenantAdminSubject`、`data/workitem.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | account-lock | `data/authzread.ShareMemberIdentities`、`data/workitem.automationAssigneeIDs` |
| `tenant_permission_group_departments` | identity | SID | C8 | `data/identity.updatePermissionGroupDepartments` |
| `tenant_permission_group_members` | identity | SID | C8 | `data/identity.updatePermissionGroupMembers` |
| `tenant_permission_groups` | identity | SIUL | C8 account-lock | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/definition.authorizeProjectTemplateUse`、`data/definition.loadSpacePermissionGroup`、`data/definition.lockSpaceUserGroups`、`data/definition.projectCreationPlan.previewGroups`、`data/identity.createPermissionGroup`、`data/identity.replacePermissionGroup`、`data/notification.lockMemberNotificationWrite`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenants` | identity | SL | account-lock | `data/agent.runTarget.lockMembers`、`data/definition.lockTenantDirectory`、`data/identity.lockTenantDirectory`、`data/planning.lockTenantDirectoryTx`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | account-lock | `data/authzread.ShareMemberIdentities`、`data/workitem.automationAssigneeIDs`、`data/workitem.lockTenantAdminSubject` |

## relay

本服务 0 张，跨服务只读 0 张，例外 0 张（写入 0 张，锁定读取 0 张）。


## workitem

本服务 41 张，跨服务只读 45 张，例外 52 张（写入 38 张，锁定读取 20 张）。

| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |
| --- | --- | --- | --- | --- |
| `agent_attempts` | agent | SUL | C6 account-lock | `data/agent.Service.lockAttempt`、`data/agent.Service.retireAttempt` |
| `agent_limits` | agent | SL | account-lock | `data/agent.Service.lockExecution`、`data/agent.runTarget.pin` |
| `agent_questions` | agent | SI | C6 | `data/agent.Service.Ask` |
| `agent_receipts` | agent | SI | C6 | `data/agent.actionReceipt` |
| `agent_run_activities` | agent | SI | C6 | `data/agent.appendActivityTx`、`data/agent.appendState` |
| `agent_runs` | agent | SIUL | C6 account-lock | `data/agent.Service.lockExecution`、`data/agent.Service.loseAttempt`、`data/agent.Service.transitionTx`、`data/agent.Service.withdraw`、`data/agent.appendActivityTx`、`data/agent.runTarget.insertRun` |
| `agent_runtimes` | agent | SL | account-lock | `data/agent.Service.lockRuntimeBinding`、`data/agent.lockActiveRuntime` |
| `agents` | agent | SL | account-lock | `data/agent.Service.LoadPinnedConfigTx`、`data/agent.runTarget.pin` |
| `application_installations` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/importexport.loadImportInstallationProof`、`data/planning.appInstallationAccess`、`data/workitem.appInstallationAccessWithLock` |
| `application_project_grants` | openplatform | SL | account-lock | `data/authzread.ReadApplicationProjectEditorGrant`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.fileGrantID` |
| `automation_record_date_values` | automation | SID | C5 | `data/automation.dateProjectionWriter.InsertRecordDatesTx`、`data/automation.dateProjectionWriter.RefreshRecordDatesTx` |
| `automation_record_node_dates` | automation | SID | C5 | `data/automation.dateProjectionWriter.RefreshPlanNodeDatesTx` |
| `cross_project_node_start_jobs` | planning | SID | C3/D5 | `SQL enqueue_cross_project_node_start_jobs`、`data/planning.Service.WorkItemPlanningHooks` |
| `cross_project_plan_date_rules` | planning | SIUD | C3 | `data/planning.crossProjectPlanDateRuleRow.write` |
| `file_objects` | asset | SIDL | C4 asset-lock | `data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.SourceTx` |
| `file_quotas` | asset | SIUL | C4 asset-lock | `data/files.Client.Create`、`data/files.ConsumeVerifiedTx`、`data/files.LockQuotaTx` |
| `file_uploads` | asset | SIUL | C4 asset-lock | `data/files.Client.Complete`、`data/files.Client.Create`、`data/files.Client.Sign`、`data/files.Client.load`、`data/files.ConsumeVerifiedTx`、`data/files.RetireTx`、`data/files.discardTx` |
| `media_runs` | asset | SD | C4 | `data/media.RetireTx` |
| `member_agent_notifications` | notification | SI | C6 | `data/notification.notifyAgentRunTx` |
| `member_automation_notifications` | notification | SI | C6 | `data/notification.WriteAutomationNotificationsTx` |
| `member_comment_mention_notifications` | notification | SI | C6 | `data/notification.AppendCommentMentionNotificationsTx` |
| `member_follower_notifications` | notification | SI | C6 | `data/notification.writeCommentReplyNotifications`、`data/notification.writeFollowerNotifications` |
| `member_metric_digest_notifications` | notification | SI | C6 | `data/notification.EnqueueMemberMetricDigestTx` |
| `member_notifications` | notification | SIUL | C6 account-lock | `data/notification.AppendCommentMentionNotificationsTx`、`data/notification.AppendRecordImportNotificationTx`、`data/notification.AppendReviewIssueNotificationsTx`、`data/notification.AppendWorkItemAssignedNotificationsTx`、`data/notification.AppendWorkItemNodeAssignedNotificationsTx`、`data/notification.EnqueueMemberMetricDigestTx`、`data/notification.NotificationActionSeedTx`、`data/notification.NotifyNodeConsentRevokedTx`、`data/notification.WriteAutomationNotificationsTx`、`data/notification.appendProjectAccessNotificationsTx`、`data/notification.appendSpaceAccessNotificationsTx`、`data/notification.notifyAgentRunTx`、`data/notification.writeCommentReplyNotifications`、`data/notification.writeFollowerNotifications` |
| `member_personal_notifications` | notification | SI | C6 | `data/notification.AppendWorkItemAssignedNotificationsTx`、`data/notification.AppendWorkItemNodeAssignedNotificationsTx` |
| `member_project_access_notifications` | notification | SIU | C6 | `data/notification.appendProjectAccessNotificationsTx` |
| `member_record_import_notifications` | notification | SI | C6 | `data/notification.AppendRecordImportNotificationTx` |
| `member_review_issue_notifications` | notification | SI | C6 | `data/notification.AppendReviewIssueNotificationsTx` |
| `member_space_access_notifications` | notification | SI | C6 | `data/notification.appendSpaceAccessNotificationsTx` |
| `notification_channel_deliveries` | notification | SIU | C6 | `data/notification.CancelRuleChannelDeliveriesTx`、`data/notification.EnqueueChannelDeliveryTx` |
| `project_members` | project | SL | scope-lock | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess` |
| `project_record_flows` | project | SI | C2 | `data/definition.PinRecordFlowTx` |
| `projects` | project | SL | scope-lock | `data/authzread.ProjectRoleAccessWithProject`、`data/authzread.projectRoleAccess`、`data/crossspace.lockCrossSpaceDefinitionProjects`、`data/importexport.LockBatchErrorProjectScopeTx`、`data/planning.applicationProjectRevision`、`data/workitem.applicationProjectRevisionWithLock`、`data/workitem.lockCrossSpaceLinkWriteProjects`、`data/workitem.lockRecordCreationProjects`、`data/workitem.manageProjectConfiguration` |
| `record_node_task_bindings` | planning | SIUD | C3 | `data/planning.saveRecordTaskNodeBinding` |
| `record_plan_activity_dependencies` | planning | SI | C3 | `data/planning.insertRecordNodePresets`、`data/planning.insertTaskTemplateNodeDependencies` |
| `record_plan_activity_durations` | planning | SIUD | C3 | `data/planning.saveRecordPlanPlannedDuration` |
| `record_plan_baselines` | planning | SD | C3 | `data/planning.deleteRecordPlanBaselinesForRecordTx` |
| `record_plan_generated_deliverables` | planning | SIU | C3 | `data/planning.createRecordPlanDeliverable`、`data/planning.recoverTrimmedRecordReviewElement`、`data/planning.trimReviewElementDeliverableBindingTx` |
| `record_plan_pending_date_rules` | planning | SI | C3 | `data/planning.markRecordCreateDateRulesPendingTx` |
| `record_plan_revisions` | planning | SI | C3 | `data/planning.insertRecordPlanRevision` |
| `record_plan_template_date_rules` | planning | SI | C3 | `data/planning.insertTaskTemplateScheduleRules` |
| `search_documents` | insights | SIUD | C5 | `data/search.removeRecordSearchDocuments`、`data/search.upsertSearchDocuments` |
| `space_business_line_directories` | project | SL | scope-lock | `data/workitem.readCreateBusinessLineDirectoryRevision`、`data/workitem.resolveBusinessLineNodeGrant`、`data/workitem.resolveRecordBusinessLine` |
| `spaces` | project | SL | scope-lock | `data/definition.lockCrossSpaceSpacePair`、`data/definition.shareActiveCrossSpaceSpacePair`、`data/definition.spaceAccess`、`data/workitem.manageProjectConfiguration`、`data/workitem.recordAccess.readNodeIntentMemberFence` |
| `task_dependencies` | planning | SI | C3 | `data/planning.instantiateTaskTemplate` |
| `task_template_applications` | planning | SI | C3 | `data/planning.applyTaskTemplateInTransaction` |
| `tasks` | planning | SI | C3 | `data/planning.Service.WorkItemPlanningHooks` |
| `tenant_admins` | identity | SL | account-lock | `data/planning.lockTenantAdminSubject`、`data/workitem.lockTenantAdminSubject` |
| `tenant_members` | identity | SL | account-lock | `data/agent.lockAgentMember`、`data/authzread.ShareMemberIdentities`、`data/workitem.automationAssigneeIDs`、`data/workitem.recordAccess.readNodeIntentMemberFence` |
| `tenant_permission_groups` | identity | SL | account-lock | `data/agent.runTarget.lockRecord`、`data/authzread.MatchesPermissionGroup`、`data/planning.planAccess.lockRecordVisibilityGroups`、`data/workitem.recordAccess.lockRecordVisibilityGroups` |
| `tenants` | identity | SL | account-lock | `data/agent.runTarget.lockMembers`、`data/definition.lockTenantDirectory`、`data/planning.lockTenantDirectoryTx`、`data/workitem.lockTenantDirectory` |
| `users` | identity | SL | account-lock | `data/authzread.ShareMemberIdentities`、`data/workitem.automationAssigneeIDs`、`data/workitem.lockTenantAdminSubject`、`data/workitem.recordAccess.readNodeIntentMemberFence` |
