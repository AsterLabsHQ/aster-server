# SQL 显式锁位点索引

当前源码和建库基线共找到 257 处显式行锁、表锁和 advisory lock。索引由 `cmd/archmap` 生成。事务边界和锁序解释见 [锁序与游标地图](lock-and-cursor-map.md)。

| 源码 | 函数或常量 | 锁语句片段 |
|---|---|---|
| [internal/app/query/metrics/notification_digest.go:268](../../internal/app/query/metrics/notification_digest.go#L268) | `lockDigestInstallationProjects` | `FOR SHARE OF g` |
| [internal/app/query/metrics/notification_digest.go:287](../../internal/app/query/metrics/notification_digest.go#L287) | `lockDigestPublisherProjects` | `FOR SHARE OF m` |
| [internal/app/query/panorama/view_commands.go:270](../../internal/app/query/panorama/view_commands.go#L270) | `lockPanoramaProjectsForWrite` | `FOR UPDATE` |
| [internal/app/query/panorama/view_commands.go:300](../../internal/app/query/panorama/view_commands.go#L300) | `lockPanoramaSourceGroupsForWrite` | `FOR SHARE OF g` |
| [internal/app/query/panorama/view_commands.go:866](../../internal/app/query/panorama/view_commands.go#L866) | `lockPanoramaWorkloadDefaultTeams` | `FOR SHARE OF team` |
| [internal/contracts/planningcontract/schedule_graph_lock.go:12](../../internal/contracts/planningcontract/schedule_graph_lock.go#L12) | `ScheduleGraphReadLockSQL` | `pg_advisory_xact_lock_shared(key) FROM keys ORDER BY key` |
| [internal/contracts/planningcontract/schedule_graph_lock.go:17](../../internal/contracts/planningcontract/schedule_graph_lock.go#L17) | `ScheduleGraphWriteLockSQL` | `pg_advisory_xact_lock(key) FROM keys ORDER BY key` |
| [internal/domain/agent/attempt_control.go:84](../../internal/domain/agent/attempt_control.go#L84) | `lockAttempt` | `FOR UPDATE OF a` |
| [internal/domain/agent/claim.go:45](../../internal/domain/agent/claim.go#L45) | `Claim` | `pg_advisory_xact_lock(hashtextextended($1,0))` |
| [internal/domain/agent/config_store.go:32](../../internal/domain/agent/config_store.go#L32) | `lockAgentMember` | `FOR UPDATE` |
| [internal/domain/agent/config_store.go:34](../../internal/domain/agent/config_store.go#L34) | `lockAgentMember` | `FOR SHARE` |
| [internal/domain/agent/config_store.go:47](../../internal/domain/agent/config_store.go#L47) | `lockActiveRuntime` | `FOR SHARE) locked` |
| [internal/domain/agent/config_store.go:98](../../internal/domain/agent/config_store.go#L98) | `Publish` | `FOR UPDATE` |
| [internal/domain/agent/config_store.go:230](../../internal/domain/agent/config_store.go#L230) | `LoadPinnedConfigTx` | `FOR SHARE OF a` |
| [internal/domain/agent/execution_access.go:87](../../internal/domain/agent/execution_access.go#L87) | `lockExecution` | `FOR UPDATE` |
| [internal/domain/agent/execution_access.go:89](../../internal/domain/agent/execution_access.go#L89) | `lockExecution` | `FOR SHARE` |
| [internal/domain/agent/execution_access.go:114](../../internal/domain/agent/execution_access.go#L114) | `lockExecution` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/agent/execution_access.go:119](../../internal/domain/agent/execution_access.go#L119) | `lockExecution` | `FOR UPDATE` |
| [internal/domain/agent/execution_access.go:153](../../internal/domain/agent/execution_access.go#L153) | `shortenDeadlines` | `FOR UPDATE OF r)` |
| [internal/domain/agent/human.go:91](../../internal/domain/agent/human.go#L91) | `ActOnRun` | `FOR UPDATE` |
| [internal/domain/agent/recovery.go:71](../../internal/domain/agent/recovery.go#L71) | `cancelRuntimeRuns` | `FOR UPDATE` |
| [internal/domain/agent/recovery.go:116](../../internal/domain/agent/recovery.go#L116) | `CleanupExpiredAgentRuns` | `FOR UPDATE OF r SKIP LOCKED` |
| [internal/domain/agent/registration.go:65](../../internal/domain/agent/registration.go#L65) | `lockRuntimeBinding` | `FOR UPDATE` |
| [internal/domain/agent/registration.go:67](../../internal/domain/agent/registration.go#L67) | `lockRuntimeBinding` | `FOR SHARE` |
| [internal/domain/agent/run_access.go:34](../../internal/domain/agent/run_access.go#L34) | `lockMembers` | `FOR SHARE` |
| [internal/domain/agent/run_access.go:46](../../internal/domain/agent/run_access.go#L46) | `lockRecord` | `FOR SHARE OF r` |
| [internal/domain/agent/run_access.go:59](../../internal/domain/agent/run_access.go#L59) | `lockRecord` | `FOR SHARE OF g` |
| [internal/domain/agent/run_access.go:77](../../internal/domain/agent/run_access.go#L77) | `pin` | `FOR SHARE OF l,a` |
| [internal/domain/agent/run_events.go:140](../../internal/domain/agent/run_events.go#L140) | `withdraw` | `FOR UPDATE OF a` |
| [internal/domain/agent/run_events.go:149](../../internal/domain/agent/run_events.go#L149) | `withdraw` | `FOR UPDATE OF a` |
| [internal/domain/agent/runtime.go:152](../../internal/domain/agent/runtime.go#L152) | `lockRuntime` | `FOR UPDATE` |
| [internal/domain/agent/service.go:97](../../internal/domain/agent/service.go#L97) | `requireAdmin` | `FOR SHARE` |
| [internal/domain/agent/service.go:105](../../internal/domain/agent/service.go#L105) | `requireAdmin` | `FOR SHARE` |
| [internal/domain/agent/service.go:162](../../internal/domain/agent/service.go#L162) | `write` | `pg_advisory_xact_lock($1)` |
| [internal/domain/automation/record_projections.go:42](../../internal/domain/automation/record_projections.go#L42) | `RefreshPlanNodeDatesTx` | `FOR NO KEY UPDATE` |
| [internal/domain/automation/worker.go:67](../../internal/domain/automation/worker.go#L67) | `automationProjectCandidateSQL` | `FOR SHARE OF p SKIP LOCKED` |
| [internal/domain/automation/worker.go:164](../../internal/domain/automation/worker.go#L164) | `runAutomationEventProject` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/domain/automation/worker.go:166](../../internal/domain/automation/worker.go#L166) | `runAutomationEventProject` | `FOR SHARE OF p SKIP LOCKED` |
| [internal/domain/automation/worker.go:176](../../internal/domain/automation/worker.go#L176) | `runAutomationEventProject` | `pg_try_advisory_xact_lock(hashtextextended(` |
| [internal/domain/automation/worker_jobs.go:40](../../internal/domain/automation/worker_jobs.go#L40) | `selectScheduledAutomationJobEnd` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/domain/automation/worker_jobs.go:113](../../internal/domain/automation/worker_jobs.go#L113) | `runScheduledAutomation` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/domain/automation/worker_jobs.go:213](../../internal/domain/automation/worker_jobs.go#L213) | `settleAutomationFailure` | `FOR UPDATE NOWAIT` |
| [internal/domain/crossspace/field_bindings.go:308](../../internal/domain/crossspace/field_bindings.go#L308) | `lockCrossSpaceFieldBindingRelations` | `FOR UPDATE` |
| [internal/domain/crossspace/relations.go:40](../../internal/domain/crossspace/relations.go#L40) | `loadCrossSpaceRelation` | `FOR UPDATE` |
| [internal/domain/crossspace/relations.go:243](../../internal/domain/crossspace/relations.go#L243) | `lockCrossSpaceDefinitionProjects` | `FOR UPDATE OF project` |
| [internal/domain/crossspace/worker.go:116](../../internal/domain/crossspace/worker.go#L116) | `settleCrossSpaceSyncFailure` | `FOR UPDATE` |
| [internal/domain/crossspace/worker.go:160](../../internal/domain/crossspace/worker.go#L160) | `consumeCrossSpaceSync` | `FOR SHARE SKIP LOCKED` |
| [internal/domain/crossspace/worker.go:162](../../internal/domain/crossspace/worker.go#L162) | `consumeCrossSpaceSync` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/crossspace/worker.go:225](../../internal/domain/crossspace/worker.go#L225) | `consumeCrossSpaceSync` | `FOR SHARE` |
| [internal/domain/crossspace/worker.go:241](../../internal/domain/crossspace/worker.go#L241) | `lockCrossSpaceFieldRecords` | `FOR NO KEY UPDATE OF r NOWAIT` |
| [internal/domain/crossspace/worker.go:259](../../internal/domain/crossspace/worker.go#L259) | `loadReadyCrossSpaceSyncJob` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/definition/configuration.go:36](../../internal/domain/definition/configuration.go#L36) | `manageProjectConfiguration` | `FOR UPDATE OF p` |
| [internal/domain/definition/configuration.go:61](../../internal/domain/definition/configuration.go#L61) | `manageProjectConfiguration` | `FOR UPDATE` |
| [internal/domain/definition/cross_space_access.go:83](../../internal/domain/definition/cross_space_access.go#L83) | `lockCrossSpaceSpacePair` | `FOR UPDATE` |
| [internal/domain/definition/cross_space_access.go:89](../../internal/domain/definition/cross_space_access.go#L89) | `shareActiveCrossSpaceSpacePair` | `FOR SHARE NOWAIT` |
| [internal/domain/definition/project_creation_idempotency.go:47](../../internal/domain/definition/project_creation_idempotency.go#L47) | `lockCreationKey` | `pg_advisory_xact_lock($1)` |
| [internal/domain/definition/project_creation_preview.go:142](../../internal/domain/definition/project_creation_preview.go#L142) | `authorizeProjectTemplateUse` | `FOR SHARE` |
| [internal/domain/definition/project_creation_preview.go:435](../../internal/domain/definition/project_creation_preview.go#L435) | `previewGroups` | `FOR SHARE` |
| [internal/domain/definition/project_recycle_bin.go:36](../../internal/domain/definition/project_recycle_bin.go#L36) | `projectLifecycleChangeLockQuery` | `FOR UPDATE OF p` |
| [internal/domain/definition/project_recycle_bin.go:128](../../internal/domain/definition/project_recycle_bin.go#L128) | `changeProjectLifecycle` | `FOR UPDATE` |
| [internal/domain/definition/project_template_persistence.go:89](../../internal/domain/definition/project_template_persistence.go#L89) | `projectTemplateRootLockQuery` | `FOR UPDATE OF t` |
| [internal/domain/definition/project_template_recycle_bin.go:83](../../internal/domain/definition/project_template_recycle_bin.go#L83) | `changeTemplateLifecycle` | `FOR UPDATE OF t` |
| [internal/domain/definition/project_workflow_upgrade_jobs.go:86](../../internal/domain/definition/project_workflow_upgrade_jobs.go#L86) | `runClaimedWorkflowUpgrade` | `FOR UPDATE OF job SKIP LOCKED` |
| [internal/domain/definition/project_workflow_upgrade_jobs.go:116](../../internal/domain/definition/project_workflow_upgrade_jobs.go#L116) | `runClaimedWorkflowUpgrade` | `FOR UPDATE` |
| [internal/domain/definition/service.go:146](../../internal/domain/definition/service.go#L146) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/domain/definition/service.go:148](../../internal/domain/definition/service.go#L148) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/domain/definition/space_access_requests.go:284](../../internal/domain/definition/space_access_requests.go#L284) | `lockSpaceAccessRequestScope` | `FOR UPDATE` |
| [internal/domain/definition/space_business_lines.go:120](../../internal/domain/definition/space_business_lines.go#L120) | `lockBusinessLineDirectoryRevisionSQL` | `FOR UPDATE` |
| [internal/domain/definition/space_recycle_bin.go:180](../../internal/domain/definition/space_recycle_bin.go#L180) | `changeSpaceLifecycle` | `FOR UPDATE` |
| [internal/domain/definition/space_recycle_bin.go:184](../../internal/domain/definition/space_recycle_bin.go#L184) | `changeSpaceLifecycle` | `FOR UPDATE OF s` |
| [internal/domain/definition/space_user_groups.go:216](../../internal/domain/definition/space_user_groups.go#L216) | `lockSpaceUserGroups` | `FOR UPDATE OF g NOWAIT` |
| [internal/domain/definition/space_user_groups.go:251](../../internal/domain/definition/space_user_groups.go#L251) | `loadSpacePermissionGroup` | `FOR UPDATE` |
| [internal/domain/definition/spaces.go:43](../../internal/domain/definition/spaces.go#L43) | `spaceAccess` | `FOR UPDATE OF s` |
| [internal/domain/definition/work_item_type_reuse.go:32](../../internal/domain/definition/work_item_type_reuse.go#L32) | `selectWorkItemTypeReuseLockSQL` | `FOR UPDATE` |
| [internal/domain/definition/work_item_type_reuse.go:306](../../internal/domain/definition/work_item_type_reuse.go#L306) | `lockWorkItemTypeReuseEndpoints` | `FOR SHARE` |
| [internal/domain/definition/work_item_type_reuse.go:311](../../internal/domain/definition/work_item_type_reuse.go#L311) | `lockWorkItemTypeReuseEndpoints` | `FOR UPDATE` |
| [internal/domain/definition/work_item_type_reuse.go:323](../../internal/domain/definition/work_item_type_reuse.go#L323) | `lockWorkItemTypeReuseEndpoints` | `FOR UPDATE` |
| [internal/domain/definition/work_item_type_reuse_hooks.go:45](../../internal/domain/definition/work_item_type_reuse_hooks.go#L45) | `wakeWorkItemTypeReusesAfterPublication` | `FOR UPDATE` |
| [internal/domain/identity/account_operator.go:53](../../internal/domain/identity/account_operator.go#L53) | `SetAccountContact` | `FOR NO KEY UPDATE` |
| [internal/domain/identity/account_operator.go:65](../../internal/domain/identity/account_operator.go#L65) | `lockOperatorContact` | `pg_advisory_xact_lock(20261213,hashtext($1))` |
| [internal/domain/identity/account_operator.go:75](../../internal/domain/identity/account_operator.go#L75) | `lockPersonalAccountByContact` | `FOR NO KEY UPDATE OF u` |
| [internal/domain/identity/account_sessions.go:161](../../internal/domain/identity/account_sessions.go#L161) | `RequirePlatformAdminSessionTx` | `FOR SHARE OF s` |
| [internal/domain/identity/account_sessions.go:165](../../internal/domain/identity/account_sessions.go#L165) | `RequirePlatformAdminSessionTx` | `FOR SHARE` |
| [internal/domain/identity/authorization.go:72](../../internal/domain/identity/authorization.go#L72) | `RequireTenantAdminTx` | `FOR SHARE OF account` |
| [internal/domain/identity/authorization.go:77](../../internal/domain/identity/authorization.go#L77) | `RequireTenantAdminTx` | `FOR SHARE` |
| [internal/domain/identity/authorization.go:111](../../internal/domain/identity/authorization.go#L111) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/domain/identity/authorization.go:113](../../internal/domain/identity/authorization.go#L113) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/domain/identity/member_access_tokens.go:133](../../internal/domain/identity/member_access_tokens.go#L133) | `lockMemberAccessTokenActorAccount` | `FOR NO KEY UPDATE OF account` |
| [internal/domain/identity/member_login.go:102](../../internal/domain/identity/member_login.go#L102) | `IssueSignInTicket` | `FOR SHARE OF s` |
| [internal/domain/identity/member_login.go:108](../../internal/domain/identity/member_login.go#L108) | `IssueSignInTicket` | `FOR UPDATE` |
| [internal/domain/identity/member_login.go:171](../../internal/domain/identity/member_login.go#L171) | `RedeemSignInTicket` | `FOR SHARE OF s` |
| [internal/domain/identity/member_login.go:207](../../internal/domain/identity/member_login.go#L207) | `CleanupExpiredMemberSessions` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/identity/member_login.go:216](../../internal/domain/identity/member_login.go#L216) | `CleanupExpiredMemberSessions` | `FOR UPDATE OF sign SKIP LOCKED` |
| [internal/domain/identity/member_login.go:225](../../internal/domain/identity/member_login.go#L225) | `CleanupExpiredMemberSessions` | `FOR UPDATE OF a SKIP LOCKED` |
| [internal/domain/identity/member_sessions.go:149](../../internal/domain/identity/member_sessions.go#L149) | `RequireRecentMemberSession` | `FOR SHARE OF session` |
| [internal/domain/identity/organization_directory.go:356](../../internal/domain/identity/organization_directory.go#L356) | `lockOrganizationDirectorySpaces` | `FOR UPDATE OF space NOWAIT` |
| [internal/domain/identity/organization_directory.go:372](../../internal/domain/identity/organization_directory.go#L372) | `lockOrganizationDepartmentGroups` | `FOR UPDATE OF permission_group NOWAIT` |
| [internal/domain/identity/organization_reporting_lines.go:112](../../internal/domain/identity/organization_reporting_lines.go#L112) | `lockOrganizationReportingProjects` | `FOR UPDATE OF project NOWAIT` |
| [internal/domain/identity/password_change.go:64](../../internal/domain/identity/password_change.go#L64) | `lockCurrentPassword` | `FOR UPDATE` |
| [internal/domain/identity/password_change.go:181](../../internal/domain/identity/password_change.go#L181) | `ChangeAccountPassword` | `FOR SHARE OF s` |
| [internal/domain/identity/password_logins.go:208](../../internal/domain/identity/password_logins.go#L208) | `lockMemberForAccount` | `FOR NO KEY UPDATE` |
| [internal/domain/identity/password_logins.go:219](../../internal/domain/identity/password_logins.go#L219) | `lockPasswordSessionAccount` | `FOR NO KEY UPDATE` |
| [internal/domain/identity/password_logins.go:240](../../internal/domain/identity/password_logins.go#L240) | `lockUserAccount` | `FOR NO KEY UPDATE` |
| [internal/domain/identity/password_setups.go:58](../../internal/domain/identity/password_setups.go#L58) | `passwordLoginMember` | `FOR NO KEY UPDATE OF m` |
| [internal/domain/identity/password_setups.go:325](../../internal/domain/identity/password_setups.go#L325) | `lockPasswordRow` | `FOR UPDATE` |
| [internal/domain/identity/tenant_directory.go:249](../../internal/domain/identity/tenant_directory.go#L249) | `deactivateTenantMember` | `FOR UPDATE OF p` |
| [internal/domain/identity/tenant_directory.go:266](../../internal/domain/identity/tenant_directory.go#L266) | `deactivateTenantMember` | `FOR UPDATE OF s` |
| [internal/domain/identity/tenant_permission_groups.go:73](../../internal/domain/identity/tenant_permission_groups.go#L73) | `loadTenantPermissionGroup` | `FOR UPDATE` |
| [internal/domain/identity/tenant_provisioning.go:123](../../internal/domain/identity/tenant_provisioning.go#L123) | `requireUninitializedSingleTenant` | `pg_advisory_xact_lock(20261212,1)` |
| [internal/domain/identity/tenant_roles.go:58](../../internal/domain/identity/tenant_roles.go#L58) | `lockTenantRoleAccounts` | `FOR NO KEY UPDATE OF m` |
| [internal/domain/identity/tenant_roles.go:64](../../internal/domain/identity/tenant_roles.go#L64) | `lockTenantRoleAccounts` | `FOR NO KEY UPDATE OF u` |
| [internal/domain/importexport/application_execution.go:50](../../internal/domain/importexport/application_execution.go#L50) | `loadImportInstallationProof` | `FOR UPDATE` |
| [internal/domain/importexport/application_execution.go:167](../../internal/domain/importexport/application_execution.go#L167) | `LockBatchErrorProjectScopeTx` | `FOR UPDATE` |
| [internal/domain/importexport/execution.go:198](../../internal/domain/importexport/execution.go#L198) | `lockRecordImportAdmission` | `pg_advisory_xact_lock(hashtext('record_import:' \|\| $1))` |
| [internal/domain/importexport/execution.go:205](../../internal/domain/importexport/execution.go#L205) | `checkIncompleteRecordImportLimit` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/domain/importexport/execution.go:212](../../internal/domain/importexport/execution.go#L212) | `checkIncompleteRecordImportLimit` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/domain/importexport/sessions.go:290](../../internal/domain/importexport/sessions.go#L290) | `loadRecordImportSessionRow` | `FOR UPDATE` |
| [internal/domain/importexport/worker.go:87](../../internal/domain/importexport/worker.go#L87) | `loadReadyImportRows` | `FOR UPDATE OF r` |
| [internal/domain/importexport/worker.go:209](../../internal/domain/importexport/worker.go#L209) | `claimRecordImport` | `FOR UPDATE OF s SKIP LOCKED` |
| [internal/domain/importexport/worker.go:721](../../internal/domain/importexport/worker.go#L721) | `lockRecordImportSessionSkipLocked` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/importexport/worker.go:922](../../internal/domain/importexport/worker.go#L922) | `lockRecordImportMaintenanceProject` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/importexport/worker.go:955](../../internal/domain/importexport/worker.go#L955) | `CleanupExpiredRecordImports` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/importexport/worker.go:993](../../internal/domain/importexport/worker.go#L993) | `CleanupExpiredRecordImports` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/notification/automation_channels.go:29](../../internal/domain/notification/automation_channels.go#L29) | `ProjectAutomationChannelTx` | `FOR SHARE OF c` |
| [internal/domain/notification/member_notification_actions.go:102](../../internal/domain/notification/member_notification_actions.go#L102) | `NotificationActionSeedTx` | `FOR SHARE OF notification` |
| [internal/domain/notification/member_notification_merge.go:48](../../internal/domain/notification/member_notification_merge.go#L48) | `LockMemberNotificationRecipientsTx` | `pg_advisory_xact_lock(high, low) FROM keys ORDER BY high, low` |
| [internal/domain/notification/member_notifications.go:373](../../internal/domain/notification/member_notifications.go#L373) | `lockMemberNotificationWrite` | `FOR SHARE OF project` |
| [internal/domain/notification/member_notifications.go:386](../../internal/domain/notification/member_notifications.go#L386) | `lockMemberNotificationWrite` | `FOR SHARE OF space` |
| [internal/domain/notification/member_notifications.go:406](../../internal/domain/notification/member_notifications.go#L406) | `lockMemberNotificationWrite` | `FOR SHARE OF g` |
| [internal/domain/notification/member_notifications.go:437](../../internal/domain/notification/member_notifications.go#L437) | `markVisibleMemberNotificationsRead` | `FOR UPDATE OF notification` |
| [internal/domain/notification/notification_channel_delivery.go:148](../../internal/domain/notification/notification_channel_delivery.go#L148) | `claimNotificationChannelDeliveryTx` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/domain/notification/notification_channel_delivery.go:209](../../internal/domain/notification/notification_channel_delivery.go#L209) | `lockNotificationDeliveryChannel` | `FOR SHARE` |
| [internal/domain/notification/notification_channel_delivery.go:291](../../internal/domain/notification/notification_channel_delivery.go#L291) | `prepareNotificationChannelDeliveryOnce` | `FOR SHARE` |
| [internal/domain/notification/notification_channel_delivery.go:370](../../internal/domain/notification/notification_channel_delivery.go#L370) | `loadNotificationDeliveryAuthority` | `FOR UPDATE OF d` |
| [internal/domain/notification/notification_channels.go:273](../../internal/domain/notification/notification_channels.go#L273) | `lockNotificationChannel` | `FOR UPDATE` |
| [internal/domain/openplatform/application_authorization.go:44](../../internal/domain/openplatform/application_authorization.go#L44) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/domain/openplatform/application_authorization.go:62](../../internal/domain/openplatform/application_authorization.go#L62) | `lockTenantAdmin` | `FOR SHARE OF account` |
| [internal/domain/openplatform/application_authorization.go:67](../../internal/domain/openplatform/application_authorization.go#L67) | `lockTenantAdmin` | `FOR SHARE` |
| [internal/domain/openplatform/application_credentials.go:95](../../internal/domain/openplatform/application_credentials.go#L95) | `IssueApplicationToken` | `FOR UPDATE` |
| [internal/domain/openplatform/application_management.go:265](../../internal/domain/openplatform/application_management.go#L265) | `findApplicationInstallation` | `FOR UPDATE OF i` |
| [internal/domain/openplatform/event_subscriptions.go:112](../../internal/domain/openplatform/event_subscriptions.go#L112) | `loadEventSubscription` | `FOR UPDATE OF s` |
| [internal/domain/openplatform/event_subscriptions.go:144](../../internal/domain/openplatform/event_subscriptions.go#L144) | `lockEventInstallation` | `FOR UPDATE` |
| [internal/domain/openplatform/event_subscriptions.go:229](../../internal/domain/openplatform/event_subscriptions.go#L229) | `requireEventInstallationScope` | `FOR UPDATE` |
| [internal/domain/openplatform/event_subscriptions.go:258](../../internal/domain/openplatform/event_subscriptions.go#L258) | `lockEventProject` | `FOR UPDATE OF p` |
| [internal/domain/openplatform/webhook_delivery_enqueue.go:69](../../internal/domain/openplatform/webhook_delivery_enqueue.go#L69) | `EnqueueWebhookDeliveries` | `FOR UPDATE OF s SKIP LOCKED` |
| [internal/domain/openplatform/webhook_delivery_worker.go:150](../../internal/domain/openplatform/webhook_delivery_worker.go#L150) | `claimWebhookDeliveryTx` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/domain/openplatform/webhook_delivery_worker.go:198](../../internal/domain/openplatform/webhook_delivery_worker.go#L198) | `ArchiveWebhookDeliveries` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/domain/openplatform/webhook_delivery_worker.go:269](../../internal/domain/openplatform/webhook_delivery_worker.go#L269) | `finishWebhookDelivery` | `FOR UPDATE OF d` |
| [internal/domain/planning/cross_project_node_start_worker.go:85](../../internal/domain/planning/cross_project_node_start_worker.go#L85) | `runClaimedCrossProjectNodeStart` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/planning/cross_project_node_start_worker.go:95](../../internal/domain/planning/cross_project_node_start_worker.go#L95) | `runClaimedCrossProjectNodeStart` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/planning/cross_project_node_start_worker.go:120](../../internal/domain/planning/cross_project_node_start_worker.go#L120) | `runClaimedCrossProjectNodeStart` | `FOR UPDATE` |
| [internal/domain/planning/cross_project_plan_schedule_undo.go:188](../../internal/domain/planning/cross_project_plan_schedule_undo.go#L188) | `loadCrossProjectPlanScheduleUndoResult` | `FOR UPDATE` |
| [internal/domain/planning/plan_access.go:271](../../internal/domain/planning/plan_access.go#L271) | `appInstallationAccess` | `FOR UPDATE` |
| [internal/domain/planning/plan_access.go:342](../../internal/domain/planning/plan_access.go#L342) | `applicationProjectRevision` | `FOR UPDATE OF p` |
| [internal/domain/planning/plan_access.go:471](../../internal/domain/planning/plan_access.go#L471) | `lockTenantAdminSubject` | `FOR SHARE` |
| [internal/domain/planning/plan_access.go:627](../../internal/domain/planning/plan_access.go#L627) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/domain/planning/planning_teams.go:239](../../internal/domain/planning/planning_teams.go#L239) | `loadPlanningTeamTx` | `FOR UPDATE` |
| [internal/domain/planning/record_plan_activity_dependencies.go:368](../../internal/domain/planning/record_plan_activity_dependencies.go#L368) | `planDependencyCycleAcrossProjects` | `pg_advisory_xact_lock(20261126, hashtext($1))` |
| [internal/domain/planning/record_plan_baselines.go:189](../../internal/domain/planning/record_plan_baselines.go#L189) | `createRecordPlanBaselineInTx` | `FOR UPDATE` |
| [internal/domain/planning/record_plan_baselines.go:607](../../internal/domain/planning/record_plan_baselines.go#L607) | `UpdateRecordPlanBaseline` | `FOR UPDATE` |
| [internal/domain/planning/record_plan_draft_dependencies.go:197](../../internal/domain/planning/record_plan_draft_dependencies.go#L197) | `requireAcyclicDraftDependencies` | `pg_advisory_xact_lock(20261126, hashtext($1))` |
| [internal/domain/planning/record_plan_schedule_locks.go:54](../../internal/domain/planning/record_plan_schedule_locks.go#L54) | `lockScheduleRecordClosure` | `FOR NO KEY UPDATE OF r` |
| [internal/domain/planning/record_plan_schedule_snapshot.go:158](../../internal/domain/planning/record_plan_schedule_snapshot.go#L158) | `lockCrossProjectWriteProjects` | `FOR UPDATE OF p` |
| [internal/domain/planning/record_plan_schedule_undo.go:219](../../internal/domain/planning/record_plan_schedule_undo.go#L219) | `loadRecordPlanScheduleApplication` | `FOR UPDATE` |
| [internal/domain/planning/service.go:438](../../internal/domain/planning/service.go#L438) | `lockTenantDirectoryTx` | `FOR NO KEY UPDATE` |
| [internal/domain/planning/service.go:440](../../internal/domain/planning/service.go#L440) | `lockTenantDirectoryTx` | `FOR SHARE` |
| [internal/domain/planning/work_time_entries.go:621](../../internal/domain/planning/work_time_entries.go#L621) | `lockWorkTimeDailyLimitTx` | `pg_advisory_xact_lock($1::integer,` |
| [internal/domain/search/recent_search.go:202](../../internal/domain/search/recent_search.go#L202) | `RecordRecentSearchItem` | `pg_advisory_xact_lock($3::int,` |
| [internal/domain/search/recent_search.go:235](../../internal/domain/search/recent_search.go#L235) | `lockRecentSearchMember` | `FOR SHARE` |
| [internal/domain/search/recent_search.go:244](../../internal/domain/search/recent_search.go#L244) | `lockRecentSearchMember` | `FOR SHARE OF member` |
| [internal/domain/search/recent_search.go:253](../../internal/domain/search/recent_search.go#L253) | `lockRecentSearchMember` | `FOR SHARE OF account` |
| [internal/domain/search/recent_search.go:347](../../internal/domain/search/recent_search.go#L347) | `lockRecentSearchTarget` | `FOR SHARE OF project, membership` |
| [internal/domain/search/recent_search.go:357](../../internal/domain/search/recent_search.go#L357) | `lockRecentSearchTarget` | `FOR SHARE OF space` |
| [internal/domain/search/recent_search.go:375](../../internal/domain/search/recent_search.go#L375) | `lockResource` | `FOR SHARE OF r` |
| [internal/domain/search/recent_search.go:388](../../internal/domain/search/recent_search.go#L388) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/domain/search/recent_search.go:393](../../internal/domain/search/recent_search.go#L393) | `lockResource` | `FOR SHARE OF view` |
| [internal/domain/search/recent_search.go:409](../../internal/domain/search/recent_search.go#L409) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/domain/search/recent_search.go:414](../../internal/domain/search/recent_search.go#L414) | `lockResource` | `FOR SHARE OF view` |
| [internal/domain/search/recent_search.go:426](../../internal/domain/search/recent_search.go#L426) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/domain/search/recent_search.go:432](../../internal/domain/search/recent_search.go#L432) | `lockResource` | `FOR SHARE OF board` |
| [internal/domain/search/recent_search.go:444](../../internal/domain/search/recent_search.go#L444) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/domain/search/reindex.go:147](../../internal/domain/search/reindex.go#L147) | `reindexSearchRecordBatch` | `FOR UPDATE` |
| [internal/domain/search/reindex.go:211](../../internal/domain/search/reindex.go#L211) | `reindexSearchCatalogBatch` | `FOR UPDATE` |
| [internal/domain/search/reindex.go:244](../../internal/domain/search/reindex.go#L244) | `queryReindexCatalogRows` | `FOR UPDATE OF v` |
| [internal/domain/search/reindex.go:250](../../internal/domain/search/reindex.go#L250) | `queryReindexCatalogRows` | `FOR UPDATE OF board` |
| [internal/domain/search/reindex.go:257](../../internal/domain/search/reindex.go#L257) | `queryReindexCatalogRows` | `FOR UPDATE OF chart` |
| [internal/domain/search/reindex.go:262](../../internal/domain/search/reindex.go#L262) | `queryReindexCatalogRows` | `FOR UPDATE OF v` |
| [internal/domain/search/reindex.go:269](../../internal/domain/search/reindex.go#L269) | `queryReindexCatalogRows` | `FOR UPDATE OF board` |
| [internal/domain/search/reindex.go:277](../../internal/domain/search/reindex.go#L277) | `queryReindexCatalogRows` | `FOR UPDATE OF chart` |
| [internal/domain/views/metric_boards.go:231](../../internal/domain/views/metric_boards.go#L231) | `resolveMetricBoardScope` | `FOR SHARE` |
| [internal/domain/views/metric_boards.go:275](../../internal/domain/views/metric_boards.go#L275) | `findMetricBoard` | `FOR UPDATE OF b` |
| [internal/domain/views/metric_boards.go:593](../../internal/domain/views/metric_boards.go#L593) | `RestoreMetricBoardFromRecycleBin` | `FOR UPDATE` |
| [internal/domain/views/panorama_view_access.go:269](../../internal/domain/views/panorama_view_access.go#L269) | `validatePanoramaViewGroups` | `FOR SHARE` |
| [internal/domain/views/panorama_view_access.go:599](../../internal/domain/views/panorama_view_access.go#L599) | `PinPanoramaWorkloadView` | `FOR SHARE OF v` |
| [internal/domain/views/project_view_access.go:309](../../internal/domain/views/project_view_access.go#L309) | `validateViewAccessGroups` | `FOR SHARE OF permission_group` |
| [internal/domain/views/project_view_commands.go:58](../../internal/domain/views/project_view_commands.go#L58) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/domain/views/project_view_commands.go:445](../../internal/domain/views/project_view_commands.go#L445) | `lockProjectViewReadableGroups` | `FOR SHARE OF g` |
| [internal/domain/views/service.go:321](../../internal/domain/views/service.go#L321) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/domain/views/service.go:354](../../internal/domain/views/service.go#L354) | `spaceAccess` | `FOR UPDATE OF s` |
| [internal/domain/workitem/access.go:46](../../internal/domain/workitem/access.go#L46) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/domain/workitem/access.go:48](../../internal/domain/workitem/access.go#L48) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/domain/workitem/access.go:169](../../internal/domain/workitem/access.go#L169) | `appInstallationAccessWithLock` | `FOR SHARE` |
| [internal/domain/workitem/access.go:171](../../internal/domain/workitem/access.go#L171) | `appInstallationAccessWithLock` | `FOR UPDATE` |
| [internal/domain/workitem/access.go:222](../../internal/domain/workitem/access.go#L222) | `applicationProjectRevisionWithLock` | `FOR SHARE OF p` |
| [internal/domain/workitem/access.go:224](../../internal/domain/workitem/access.go#L224) | `applicationProjectRevisionWithLock` | `FOR UPDATE OF p` |
| [internal/domain/workitem/access.go:251](../../internal/domain/workitem/access.go#L251) | `applicationProjectRevisionWithLock` | `FOR SHARE OF grant_role` |
| [internal/domain/workitem/access.go:460](../../internal/domain/workitem/access.go#L460) | `lockOrdinaryRecordWrite` | `FOR NO KEY UPDATE OF r` |
| [internal/domain/workitem/access.go:541](../../internal/domain/workitem/access.go#L541) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/domain/workitem/attachments.go:31](../../internal/domain/workitem/attachments.go#L31) | `fileGrantID` | `FOR SHARE` |
| [internal/domain/workitem/automation_worker_access.go:58](../../internal/domain/workitem/automation_worker_access.go#L58) | `lockSharedAutomationWorkerSource` | `FOR SHARE OF r` |
| [internal/domain/workitem/cross_space_link_write_access.go:96](../../internal/domain/workitem/cross_space_link_write_access.go#L96) | `lockCrossSpaceLinkWriteProjects` | `FOR UPDATE OF p` |
| [internal/domain/workitem/history.go:739](../../internal/domain/workitem/history.go#L739) | `resolveBusinessLineNodeGrant` | `FOR SHARE OF directory` |
| [internal/domain/workitem/idempotency.go:40](../../internal/domain/workitem/idempotency.go#L40) | `lockIdempotencyReceiptScope` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/domain/workitem/node_intent_locks.go:48](../../internal/domain/workitem/node_intent_locks.go#L48) | `lockNodeIntentRoots` | `FOR NO KEY UPDATE OF r NOWAIT` |
| [internal/domain/workitem/node_intents.go:413](../../internal/domain/workitem/node_intents.go#L413) | `WithdrawRecordNodeIntent` | `FOR UPDATE` |
| [internal/domain/workitem/node_intents.go:459](../../internal/domain/workitem/node_intents.go#L459) | `SettleNodeIntentFailureTx` | `FOR UPDATE` |
| [internal/domain/workitem/node_intents.go:517](../../internal/domain/workitem/node_intents.go#L517) | `ApplyNodeIntentTx` | `FOR UPDATE` |
| [internal/domain/workitem/node_intents.go:564](../../internal/domain/workitem/node_intents.go#L564) | `lockNodeIntentWorkerScopes` | `FOR SHARE SKIP LOCKED` |
| [internal/domain/workitem/node_intents.go:571](../../internal/domain/workitem/node_intents.go#L571) | `lockNodeIntentWorkerScopes` | `FOR SHARE SKIP LOCKED` |
| [internal/domain/workitem/node_intents.go:574](../../internal/domain/workitem/node_intents.go#L574) | `lockNodeIntentWorkerScopes` | `FOR UPDATE SKIP LOCKED` |
| [internal/domain/workitem/record_access_writes.go:410](../../internal/domain/workitem/record_access_writes.go#L410) | `lockTenantAdminSubject` | `FOR SHARE OF account` |
| [internal/domain/workitem/record_access_writes.go:415](../../internal/domain/workitem/record_access_writes.go#L415) | `lockTenantAdminSubject` | `FOR SHARE` |
| [internal/domain/workitem/record_access_writes.go:515](../../internal/domain/workitem/record_access_writes.go#L515) | `manageProjectConfiguration` | `FOR UPDATE OF p` |
| [internal/domain/workitem/record_access_writes.go:536](../../internal/domain/workitem/record_access_writes.go#L536) | `manageProjectConfiguration` | `FOR UPDATE` |
| [internal/domain/workitem/record_batch_node_action.go:661](../../internal/domain/workitem/record_batch_node_action.go#L661) | `readNodeIntentMemberFence` | `FOR SHARE OF s` |
| [internal/domain/workitem/record_batch_node_action.go:685](../../internal/domain/workitem/record_batch_node_action.go#L685) | `readNodeIntentMemberFence` | `FOR SHARE OF member,account` |
| [internal/domain/workitem/record_business_line.go:170](../../internal/domain/workitem/record_business_line.go#L170) | `readCreateBusinessLineDirectoryRevision` | `FOR SHARE` |
| [internal/domain/workitem/record_business_line.go:226](../../internal/domain/workitem/record_business_line.go#L226) | `resolveRecordBusinessLine` | `FOR SHARE` |
| [internal/domain/workitem/record_cross_space.go:287](../../internal/domain/workitem/record_cross_space.go#L287) | `sqlLockCreationProjectShare` | `FOR SHARE OF p` |
| [internal/domain/workitem/record_cross_space.go:288](../../internal/domain/workitem/record_cross_space.go#L288) | `sqlLockCreationProjectUpdate` | `FOR UPDATE OF p` |
| [internal/kernel/authzread/installation_project_editor.go:30](../../internal/kernel/authzread/installation_project_editor.go#L30) | `ReadApplicationProjectEditorGrant` | `FOR SHARE OF i` |
| [internal/kernel/authzread/installation_project_editor.go:42](../../internal/kernel/authzread/installation_project_editor.go#L42) | `ReadApplicationProjectEditorGrant` | `FOR SHARE` |
| [internal/kernel/authzread/project_access.go:65](../../internal/kernel/authzread/project_access.go#L65) | `ShareMemberIdentities` | `FOR SHARE` |
| [internal/kernel/authzread/project_access.go:72](../../internal/kernel/authzread/project_access.go#L72) | `ShareMemberIdentities` | `FOR SHARE OF account` |
| [internal/kernel/authzread/project_access.go:227](../../internal/kernel/authzread/project_access.go#L227) | `MatchesPermissionGroup` | `FOR SHARE OF g` |
| [internal/kernel/authzsql/project_access.go:20](../../internal/kernel/authzsql/project_access.go#L20) | `ProjectRoleAccessLockSQL` | `FOR UPDATE OF p, m` |
| [internal/kernel/authzsql/project_access.go:23](../../internal/kernel/authzsql/project_access.go#L23) | `ProjectRoleAccessShareSQL` | `FOR SHARE OF p, m` |
| [internal/kernel/authzsql/project_access.go:33](../../internal/kernel/authzsql/project_access.go#L33) | `ProjectRoleAccessWithProjectLockSQL` | `FOR UPDATE OF p, m` |
| [internal/kernel/events/projection_offsets.go:114](../../internal/kernel/events/projection_offsets.go#L114) | `ApplyBrokerRecord` | `FOR UPDATE` |
| [internal/kernel/events/projection_rebuild.go:25](../../internal/kernel/events/projection_rebuild.go#L25) | `RebuildBrokerProjection` | `LOCK TABLE event_projection_inbox, event_projection_counts IN SHARE ROW EXCLUSIVE MODE` |
| [internal/kernel/events/relay.go:34](../../internal/kernel/events/relay.go#L34) | `LeaseEventRelay` | `FOR UPDATE OF q SKIP LOCKED` |
| [internal/platform/files/bindings.go:24](../../internal/platform/files/bindings.go#L24) | `LockQuotaTx` | `FOR UPDATE` |
| [internal/platform/files/client.go:247](../../internal/platform/files/client.go#L247) | `load` | `FOR UPDATE` |
| [internal/platform/files/media.go:26](../../internal/platform/files/media.go#L26) | `SourceTx` | `FOR UPDATE OF o` |
| [internal/platform/files/reconcile.go:162](../../internal/platform/files/reconcile.go#L162) | `reclaim` | `FOR UPDATE SKIP LOCKED` |
| [internal/platform/files/worker.go:34](../../internal/platform/files/worker.go#L34) | `candidateSQL` | `FOR UPDATE OF u SKIP LOCKED` |
| [internal/platform/files/worker.go:147](../../internal/platform/files/worker.go#L147) | `renew` | `FOR UPDATE` |
| [internal/platform/files/worker.go:229](../../internal/platform/files/worker.go#L229) | `runWithStore` | `FOR UPDATE` |
| [internal/platform/jobs/delivery.go:26](../../internal/platform/jobs/delivery.go#L26) | `TryLockDeliveryTenantTx` | `pg_try_advisory_xact_lock(hashtextextended(` |
| [internal/platform/jobs/store.go:185](../../internal/platform/jobs/store.go#L185) | `lockedLease` | `FOR UPDATE` |
| [internal/platform/media/query.go:53](../../internal/platform/media/query.go#L53) | `read` | `FOR SHARE` |
| [internal/platform/media/worker.go:107](../../internal/platform/media/worker.go#L107) | `sweep` | `FOR UPDATE SKIP LOCKED) RETURNING attempt_id,prefix` |
| [internal/platform/media/worker.go:133](../../internal/platform/media/worker.go#L133) | `claim` | `FOR UPDATE SKIP LOCKED` |
| [internal/platform/media/worker.go:166](../../internal/platform/media/worker.go#L166) | `lock` | `FOR UPDATE` |
| [internal/platform/schema/migrate.go:40](../../internal/platform/schema/migrate.go#L40) | `Migrate` | `pg_advisory_xact_lock(49464612282)` |
| [internal/platform/schema/migrate.go:98](../../internal/platform/schema/migrate.go#L98) | `seedDemo` | `pg_advisory_xact_lock(20261212, 1)` |
| [internal/tools/testworld/identityfixture/tenant_admin.go:15](../../internal/tools/testworld/identityfixture/tenant_admin.go#L15) | `BootstrapTenantAdmin` | `FOR NO KEY UPDATE` |

## 命名的游标编解码入口

当前 Go 源码共找到 37 个 `encode` / `decode` 命名入口。直接内联编码的游标及无编解码器的工作水位见锁序地图。

| 源码 | 函数 |
|---|---|
| [internal/app/query/metrics/drilldown_sql.go:36](../../internal/app/query/metrics/drilldown_sql.go#L36) | `encodeMetricCursor` |
| [internal/app/query/metrics/drilldown_sql.go:41](../../internal/app/query/metrics/drilldown_sql.go#L41) | `decodeMetricOperationCursor` |
| [internal/app/query/panorama/view_operations.go:825](../../internal/app/query/panorama/view_operations.go#L825) | `encodePanoramaOperationCursor` |
| [internal/app/query/panorama/view_operations.go:832](../../internal/app/query/panorama/view_operations.go#L832) | `decodePanoramaOperationCursor` |
| [internal/app/query/panorama/view_query.go:1165](../../internal/app/query/panorama/view_query.go#L1165) | `encodePanoramaViewCursor` |
| [internal/app/query/panorama/view_query.go:1175](../../internal/app/query/panorama/view_query.go#L1175) | `encodePanoramaCursor` |
| [internal/app/query/panorama/view_query.go:1180](../../internal/app/query/panorama/view_query.go#L1180) | `decodePanoramaViewCursor` |
| [internal/app/query/panorama/workload_timeline.go:964](../../internal/app/query/panorama/workload_timeline.go#L964) | `encodePanoramaWorkloadTimelineCursor` |
| [internal/app/query/panorama/workload_timeline.go:972](../../internal/app/query/panorama/workload_timeline.go#L972) | `decodePanoramaWorkloadTimelineCursor` |
| [internal/app/query/search/types.go:258](../../internal/app/query/search/types.go#L258) | `decodeSearchPosition` |
| [internal/app/query/search/types.go:273](../../internal/app/query/search/types.go#L273) | `encodeSearchPosition` |
| [internal/app/query/views/tree.go:121](../../internal/app/query/views/tree.go#L121) | `encodeRecordQueryCursor` |
| [internal/app/query/views/tree.go:141](../../internal/app/query/views/tree.go#L141) | `decodeRecordQueryCursor` |
| [internal/app/query/views/tree.go:668](../../internal/app/query/views/tree.go#L668) | `encodeCursor` |
| [internal/app/query/workitem/cross_project.go:1018](../../internal/app/query/workitem/cross_project.go#L1018) | `encodeCrossProjectRecordCursor` |
| [internal/app/query/workitem/cross_project.go:1026](../../internal/app/query/workitem/cross_project.go#L1026) | `decodeCrossProjectRecordCursor` |
| [internal/app/query/workitem/query_sql.go:260](../../internal/app/query/workitem/query_sql.go#L260) | `encodeRecordQueryCursor` |
| [internal/app/query/workitem/query_sql.go:278](../../internal/app/query/workitem/query_sql.go#L278) | `decodeRecordQueryCursor` |
| [internal/domain/crossspace/sync_receipts.go:106](../../internal/domain/crossspace/sync_receipts.go#L106) | `decodeSyncReceiptPosition` |
| [internal/domain/definition/permission_group_historical_usage.go:153](../../internal/domain/definition/permission_group_historical_usage.go#L153) | `decodePermissionGroupHistoricalCursor` |
| [internal/domain/definition/permission_group_usage.go:131](../../internal/domain/definition/permission_group_usage.go#L131) | `decodePermissionGroupUsageCursor` |
| [internal/domain/definition/space_access_request_query.go:115](../../internal/domain/definition/space_access_request_query.go#L115) | `decodeSpaceAccessRequestPosition` |
| [internal/domain/definition/space_audit.go:112](../../internal/domain/definition/space_audit.go#L112) | `decodeSpaceAuditPosition` |
| [internal/domain/notification/member_notifications.go:458](../../internal/domain/notification/member_notifications.go#L458) | `decodeMemberNotificationPosition` |
| [internal/domain/openplatform/event_subscription_cursor.go:88](../../internal/domain/openplatform/event_subscription_cursor.go#L88) | `encodeEventCursor` |
| [internal/domain/openplatform/event_subscription_cursor.go:137](../../internal/domain/openplatform/event_subscription_cursor.go#L137) | `decodeEventCursor` |
| [internal/domain/planning/cross_project_plan_dependency_query.go:97](../../internal/domain/planning/cross_project_plan_dependency_query.go#L97) | `encodeCrossProjectPlanDependencyPosition` |
| [internal/domain/planning/work_time_entries.go:752](../../internal/domain/planning/work_time_entries.go#L752) | `encodeWorkTimeEntryCursor` |
| [internal/domain/planning/work_time_entries.go:760](../../internal/domain/planning/work_time_entries.go#L760) | `decodeWorkTimeEntryCursor` |
| [internal/domain/review/issues.go:326](../../internal/domain/review/issues.go#L326) | `decodeReviewIssueCursor` |
| [internal/domain/workitem/link_filter.go:143](../../internal/domain/workitem/link_filter.go#L143) | `encodeRecordCandidateCursor` |
| [internal/domain/workitem/link_filter.go:152](../../internal/domain/workitem/link_filter.go#L152) | `decodeRecordCandidateCursor` |
| [internal/domain/workitem/link_query.go:232](../../internal/domain/workitem/link_query.go#L232) | `encodeRecordLinkCursor` |
| [internal/domain/workitem/link_query.go:238](../../internal/domain/workitem/link_query.go#L238) | `decodeRecordLinkCursor` |
| [internal/domain/workitem/related_view_read.go:279](../../internal/domain/workitem/related_view_read.go#L279) | `decodeDetailRelatedPosition` |
| [internal/domain/workitem/related_view_read.go:619](../../internal/domain/workitem/related_view_read.go#L619) | `decodeRelatedViewOperationCursor` |
| [internal/domain/workitem/service.go:435](../../internal/domain/workitem/service.go#L435) | `decodeRecordHistoryPosition` |
