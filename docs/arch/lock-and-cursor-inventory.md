# SQL 显式锁位点索引

冻结源码共找到 150 处显式行锁、表锁和 advisory lock。索引由 `cmd/archmap` 生成。事务边界和锁序解释见 [锁序与游标地图](lock-and-cursor-map.md)。

| 冻结源码 | 函数或常量 | 锁语句片段 |
|---|---|---|
| [internal/store/administration_authorization.go:60](../../internal/store/administration_authorization.go#L60) | `lockTenantAdminSubject` | `FOR SHARE OF account` |
| [internal/store/administration_authorization.go:65](../../internal/store/administration_authorization.go#L65) | `lockTenantAdminSubject` | `FOR SHARE` |
| [internal/store/application_credentials.go:71](../../internal/store/application_credentials.go#L71) | `IssueApplicationToken` | `FOR UPDATE` |
| [internal/store/application_credentials.go:183](../../internal/store/application_credentials.go#L183) | `appInstallationAccess` | `FOR UPDATE` |
| [internal/store/application_management.go:282](../../internal/store/application_management.go#L282) | `findApplicationInstallation` | `FOR UPDATE OF i` |
| [internal/store/application_project_access.go:45](../../internal/store/application_project_access.go#L45) | `applicationProjectRevision` | `FOR UPDATE OF p` |
| [internal/store/automation_deadline.go:111](../../internal/store/automation_deadline.go#L111) | `lockScheduledAutomationProject` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/store/automation_execution.go:35](../../internal/store/automation_execution.go#L35) | `readAutomationGrant` | `FOR UPDATE OF i` |
| [internal/store/automation_execution.go:50](../../internal/store/automation_execution.go#L50) | `readAutomationGrant` | `FOR SHARE` |
| [internal/store/automation_worker.go:103](../../internal/store/automation_worker.go#L103) | `RunNextAutomation` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/store/business_line_node_grants.go:77](../../internal/store/business_line_node_grants.go#L77) | `ReplaceSpaceBusinessLineNodeGrants` | `FOR UPDATE` |
| [internal/store/business_line_node_grants.go:201](../../internal/store/business_line_node_grants.go#L201) | `resolveBusinessLineNodeGrant` | `FOR SHARE OF directory` |
| [internal/store/configuration.go:47](../../internal/store/configuration.go#L47) | `manageProjectConfiguration` | `FOR UPDATE OF p` |
| [internal/store/configuration.go:66](../../internal/store/configuration.go#L66) | `manageProjectConfiguration` | `FOR UPDATE` |
| [internal/store/cross_project_node_start_worker.go:26](../../internal/store/cross_project_node_start_worker.go#L26) | `RunNextCrossProjectNodeStart` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/store/cross_project_plan_schedule_undo.go:171](../../internal/store/cross_project_plan_schedule_undo.go#L171) | `loadCrossProjectPlanScheduleUndoResult` | `FOR UPDATE` |
| [internal/store/cross_space_record_fields.go:224](../../internal/store/cross_space_record_fields.go#L224) | `lockRecordCreationProjects` | `FOR SHARE OF p` |
| [internal/store/cross_space_record_fields.go:226](../../internal/store/cross_space_record_fields.go#L226) | `lockRecordCreationProjects` | `FOR UPDATE OF p` |
| [internal/store/cross_space_record_links.go:423](../../internal/store/cross_space_record_links.go#L423) | `lockCrossProjectWriteProjects` | `FOR UPDATE OF p` |
| [internal/store/cross_space_relations.go:76](../../internal/store/cross_space_relations.go#L76) | `loadCrossSpaceRelation` | `FOR UPDATE` |
| [internal/store/cross_space_relations.go:352](../../internal/store/cross_space_relations.go#L352) | `lockCrossSpaceDefinitionProjects` | `FOR UPDATE OF project` |
| [internal/store/cross_space_sync_queue.go:241](../../internal/store/cross_space_sync_queue.go#L241) | `consumeCrossSpaceSync` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/cross_space_sync_queue.go:277](../../internal/store/cross_space_sync_queue.go#L277) | `consumeCrossSpaceSync` | `FOR SHARE` |
| [internal/store/cross_space_sync_queue.go:297](../../internal/store/cross_space_sync_queue.go#L297) | `loadReadyCrossSpaceSyncJob` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/event_projection_offsets.go:109](../../internal/store/event_projection_offsets.go#L109) | `ApplyBrokerRecord` | `FOR UPDATE` |
| [internal/store/event_projection_rebuild.go:21](../../internal/store/event_projection_rebuild.go#L21) | `RebuildBrokerProjection` | `LOCK TABLE event_projection_inbox, event_projection_counts IN SHARE ROW EXCLUSIVE MODE` |
| [internal/store/event_relay.go:29](../../internal/store/event_relay.go#L29) | `LeaseEventRelay` | `FOR UPDATE OF q SKIP LOCKED` |
| [internal/store/event_subscriptions.go:94](../../internal/store/event_subscriptions.go#L94) | `loadEventSubscription` | `FOR UPDATE OF s` |
| [internal/store/event_subscriptions.go:124](../../internal/store/event_subscriptions.go#L124) | `lockEventInstallation` | `FOR UPDATE` |
| [internal/store/event_subscriptions.go:200](../../internal/store/event_subscriptions.go#L200) | `lockEventProject` | `FOR UPDATE OF p` |
| [internal/store/member_access_tokens.go:129](../../internal/store/member_access_tokens.go#L129) | `lockMemberAccessTokenActorAccount` | `FOR NO KEY UPDATE OF account` |
| [internal/store/member_login.go:47](../../internal/store/member_login.go#L47) | `StartMemberLogin` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/member_login.go:53](../../internal/store/member_login.go#L53) | `StartMemberLogin` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/member_notifications.go:325](../../internal/store/member_notifications.go#L325) | `lockMemberNotificationWrite` | `FOR SHARE OF project` |
| [internal/store/member_notifications.go:334](../../internal/store/member_notifications.go#L334) | `lockMemberNotificationWrite` | `FOR SHARE OF space` |
| [internal/store/member_notifications.go:350](../../internal/store/member_notifications.go#L350) | `lockMemberNotificationWrite` | `FOR SHARE OF g` |
| [internal/store/member_notifications.go:370](../../internal/store/member_notifications.go#L370) | `markVisibleMemberNotificationsRead` | `FOR UPDATE OF notification` |
| [internal/store/member_oidc_identities.go:61](../../internal/store/member_oidc_identities.go#L61) | `lockMemberOIDCIdentity` | `pg_advisory_xact_lock($1::integer,` |
| [internal/store/member_oidc_identities.go:69](../../internal/store/member_oidc_identities.go#L69) | `bindMemberOIDC` | `FOR UPDATE` |
| [internal/store/member_oidc_identities.go:77](../../internal/store/member_oidc_identities.go#L77) | `bindMemberOIDC` | `FOR NO KEY UPDATE` |
| [internal/store/member_oidc_identities.go:91](../../internal/store/member_oidc_identities.go#L91) | `bindMemberOIDC` | `FOR NO KEY UPDATE` |
| [internal/store/member_provider_session.go:32](../../internal/store/member_provider_session.go#L32) | `lockMemberProviderSession` | `pg_advisory_xact_lock($1::integer, $2::integer)` |
| [internal/store/member_sessions.go:79](../../internal/store/member_sessions.go#L79) | `CreateMemberSession` | `FOR NO KEY UPDATE OF m` |
| [internal/store/member_sessions.go:82](../../internal/store/member_sessions.go#L82) | `CreateMemberSession` | `FOR NO KEY UPDATE OF u` |
| [internal/store/member_sessions.go:87](../../internal/store/member_sessions.go#L87) | `CreateMemberSession` | `FOR NO KEY UPDATE OF identity` |
| [internal/store/member_sessions.go:129](../../internal/store/member_sessions.go#L129) | `issuePasswordSession` | `FOR NO KEY UPDATE OF m` |
| [internal/store/member_sessions.go:132](../../internal/store/member_sessions.go#L132) | `issuePasswordSession` | `FOR NO KEY UPDATE OF u` |
| [internal/store/metric_board_recycle_bin.go:158](../../internal/store/metric_board_recycle_bin.go#L158) | `RestoreMetricBoardFromRecycleBin` | `FOR UPDATE` |
| [internal/store/metric_boards.go:119](../../internal/store/metric_boards.go#L119) | `resolveMetricBoardScope` | `FOR SHARE` |
| [internal/store/metric_boards.go:214](../../internal/store/metric_boards.go#L214) | `findMetricBoard` | `FOR UPDATE OF b` |
| [internal/store/metric_digest_authority.go:106](../../internal/store/metric_digest_authority.go#L106) | `lockMetricDigestProjectGrants` | `FOR SHARE OF g` |
| [internal/store/metric_digest_authority.go:125](../../internal/store/metric_digest_authority.go#L125) | `lockMetricDigestPublisherMemberships` | `FOR SHARE OF m` |
| [internal/store/migrate.go:28](../../internal/store/migrate.go#L28) | `Migrate` | `pg_advisory_xact_lock(49464612282)` |
| [internal/store/migrate.go:78](../../internal/store/migrate.go#L78) | `SeedDemo` | `pg_advisory_xact_lock(49464612283)` |
| [internal/store/notification_channel_delivery.go:102](../../internal/store/notification_channel_delivery.go#L102) | `leaseNotificationChannelDelivery` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/notification_channel_delivery.go:157](../../internal/store/notification_channel_delivery.go#L157) | `lockNotificationDeliveryChannel` | `FOR SHARE` |
| [internal/store/notification_channel_delivery.go:220](../../internal/store/notification_channel_delivery.go#L220) | `prepareNotificationChannelDeliveryOnce` | `FOR SHARE` |
| [internal/store/notification_channel_delivery.go:299](../../internal/store/notification_channel_delivery.go#L299) | `loadNotificationDeliveryAuthority` | `FOR UPDATE OF d` |
| [internal/store/notification_channels.go:320](../../internal/store/notification_channels.go#L320) | `lockNotificationChannel` | `FOR UPDATE` |
| [internal/store/notification_channels.go:369](../../internal/store/notification_channels.go#L369) | `requireProjectNotificationChannel` | `FOR SHARE OF c` |
| [internal/store/organization_directory.go:377](../../internal/store/organization_directory.go#L377) | `lockOrganizationDirectorySpaces` | `FOR UPDATE OF space NOWAIT` |
| [internal/store/organization_directory.go:393](../../internal/store/organization_directory.go#L393) | `lockOrganizationDepartmentGroups` | `FOR UPDATE OF permission_group NOWAIT` |
| [internal/store/organization_reporting_lines.go:110](../../internal/store/organization_reporting_lines.go#L110) | `lockOrganizationReportingProjects` | `FOR UPDATE OF project NOWAIT` |
| [internal/store/panorama_view_access.go:320](../../internal/store/panorama_view_access.go#L320) | `validatePanoramaViewGroups` | `FOR SHARE` |
| [internal/store/panorama_view_validation.go:183](../../internal/store/panorama_view_validation.go#L183) | `lockPanoramaProjectsForWrite` | `FOR UPDATE` |
| [internal/store/panorama_view_validation.go:217](../../internal/store/panorama_view_validation.go#L217) | `lockPanoramaSourceGroupsForWrite` | `FOR SHARE OF g` |
| [internal/store/panorama_workload_pins.go:101](../../internal/store/panorama_workload_pins.go#L101) | `PinPanoramaWorkloadView` | `FOR SHARE OF v` |
| [internal/store/panorama_workload_view_defaults.go:50](../../internal/store/panorama_workload_view_defaults.go#L50) | `lockPanoramaWorkloadDefaultTeams` | `FOR SHARE OF team` |
| [internal/store/password_logins.go:153](../../internal/store/password_logins.go#L153) | `passwordLoginMember` | `FOR NO KEY UPDATE` |
| [internal/store/password_logins.go:165](../../internal/store/password_logins.go#L165) | `lockPasswordSessionAccount` | `FOR NO KEY UPDATE` |
| [internal/store/password_logins.go:187](../../internal/store/password_logins.go#L187) | `lockUserAccount` | `FOR NO KEY UPDATE` |
| [internal/store/password_logins.go:348](../../internal/store/password_logins.go#L348) | `lockPasswordSetupIssuer` | `FOR SHARE OF admin, issuer` |
| [internal/store/password_logins.go:357](../../internal/store/password_logins.go#L357) | `lockPasswordSetupIssuer` | `FOR SHARE` |
| [internal/store/password_logins.go:503](../../internal/store/password_logins.go#L503) | `ChangePassword` | `FOR UPDATE` |
| [internal/store/planning_teams.go:205](../../internal/store/planning_teams.go#L205) | `loadPlanningTeam` | `FOR UPDATE` |
| [internal/store/project_creation_idempotency.go:47](../../internal/store/project_creation_idempotency.go#L47) | `lockCreationKey` | `pg_advisory_xact_lock($1)` |
| [internal/store/project_creation_preview.go:208](../../internal/store/project_creation_preview.go#L208) | `authorizeProjectTemplateUse` | `FOR SHARE` |
| [internal/store/project_creation_preview.go:477](../../internal/store/project_creation_preview.go#L477) | `previewGroups` | `FOR SHARE` |
| [internal/store/project_cross_space_field_bindings.go:397](../../internal/store/project_cross_space_field_bindings.go#L397) | `lockCrossSpaceFieldBindingRelations` | `FOR UPDATE` |
| [internal/store/project_recycle_bin.go:129](../../internal/store/project_recycle_bin.go#L129) | `changeProjectLifecycle` | `FOR UPDATE OF p` |
| [internal/store/project_recycle_bin.go:134](../../internal/store/project_recycle_bin.go#L134) | `changeProjectLifecycle` | `FOR UPDATE` |
| [internal/store/project_template_persistence.go:93](../../internal/store/project_template_persistence.go#L93) | `loadProjectTemplateRoot` | `FOR UPDATE OF t` |
| [internal/store/project_template_recycle_bin.go:104](../../internal/store/project_template_recycle_bin.go#L104) | `changeTemplateLifecycle` | `FOR UPDATE OF t` |
| [internal/store/project_view_settings_projection.go:199](../../internal/store/project_view_settings_projection.go#L199) | `lockProjectViewReadableGroups` | `FOR SHARE OF g` |
| [internal/store/project_workflow_upgrade_jobs.go:235](../../internal/store/project_workflow_upgrade_jobs.go#L235) | `RunNextProjectWorkflowUpgrade` | `FOR UPDATE OF job SKIP LOCKED` |
| [internal/store/recent_search.go:72](../../internal/store/recent_search.go#L72) | `RecordRecentSearchItem` | `pg_advisory_xact_lock($3::int,` |
| [internal/store/recent_search.go:130](../../internal/store/recent_search.go#L130) | `lockRecentSearchMember` | `FOR SHARE OF member` |
| [internal/store/recent_search.go:136](../../internal/store/recent_search.go#L136) | `lockRecentSearchMember` | `FOR SHARE OF account` |
| [internal/store/recent_search.go:167](../../internal/store/recent_search.go#L167) | `lockRecentSearchTarget` | `FOR SHARE OF project, membership` |
| [internal/store/recent_search.go:177](../../internal/store/recent_search.go#L177) | `lockRecentSearchTarget` | `FOR SHARE OF space` |
| [internal/store/recent_search.go:193](../../internal/store/recent_search.go#L193) | `lockResource` | `FOR SHARE OF r` |
| [internal/store/recent_search.go:200](../../internal/store/recent_search.go#L200) | `lockResource` | `FOR SHARE OF view` |
| [internal/store/recent_search.go:210](../../internal/store/recent_search.go#L210) | `lockResource` | `FOR SHARE OF view` |
| [internal/store/recent_search.go:217](../../internal/store/recent_search.go#L217) | `lockResource` | `FOR SHARE OF board` |
| [internal/store/recent_search.go:237](../../internal/store/recent_search.go#L237) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/store/record_action_access.go:212](../../internal/store/record_action_access.go#L212) | `matchesPermissionGroup` | `FOR SHARE OF g` |
| [internal/store/record_create_business_line.go:105](../../internal/store/record_create_business_line.go#L105) | `readCreateBusinessLineDirectoryRevision` | `FOR SHARE` |
| [internal/store/record_creation_cross_project_date_rules.go:135](../../internal/store/record_creation_cross_project_date_rules.go#L135) | `lockCreateRecordDateRuleMemberAccount` | `FOR SHARE OF account` |
| [internal/store/record_import_application_execution.go:31](../../internal/store/record_import_application_execution.go#L31) | `loadRecordImportInstallationProof` | `FOR UPDATE` |
| [internal/store/record_import_execution.go:79](../../internal/store/record_import_execution.go#L79) | `ApplyRecordImport` | `pg_advisory_xact_lock(hashtext('record_import:' \|\| $1))` |
| [internal/store/record_import_execution.go:340](../../internal/store/record_import_execution.go#L340) | `loadReadyImportRows` | `FOR UPDATE OF r` |
| [internal/store/record_import_execution.go:888](../../internal/store/record_import_execution.go#L888) | `lockRecordImportSessionSkipLocked` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/record_import_execution.go:1004](../../internal/store/record_import_execution.go#L1004) | `handleRecordImportBatchError` | `FOR UPDATE` |
| [internal/store/record_import_sessions.go:289](../../internal/store/record_import_sessions.go#L289) | `loadRecordImportSessionRow` | `FOR UPDATE` |
| [internal/store/record_node_intent.go:328](../../internal/store/record_node_intent.go#L328) | `WithdrawRecordNodeIntent` | `FOR UPDATE` |
| [internal/store/record_node_intent_fences.go:25](../../internal/store/record_node_intent_fences.go#L25) | `readNodeIntentMemberFence` | `FOR SHARE OF s` |
| [internal/store/record_node_intent_fences.go:49](../../internal/store/record_node_intent_fences.go#L49) | `readNodeIntentMemberFence` | `FOR SHARE OF member,account` |
| [internal/store/record_node_intent_worker.go:87](../../internal/store/record_node_intent_worker.go#L87) | `consumeNodeIntent` | `FOR UPDATE` |
| [internal/store/record_node_intent_worker.go:125](../../internal/store/record_node_intent_worker.go#L125) | `lockNodeIntentWorkerScopes` | `FOR SHARE SKIP LOCKED` |
| [internal/store/record_node_intent_worker.go:128](../../internal/store/record_node_intent_worker.go#L128) | `lockNodeIntentWorkerScopes` | `FOR UPDATE SKIP LOCKED` |
| [internal/store/record_node_notification_intent.go:84](../../internal/store/record_node_notification_intent.go#L84) | `verifyNotificationNodeIntent` | `FOR SHARE OF notification` |
| [internal/store/record_plan_activity_dependencies.go:398](../../internal/store/record_plan_activity_dependencies.go#L398) | `planDependencyCycleAcrossProjects` | `pg_advisory_xact_lock(20261126, hashtext($1))` |
| [internal/store/record_plan_baselines.go:253](../../internal/store/record_plan_baselines.go#L253) | `createRecordPlanBaselineInTx` | `FOR UPDATE` |
| [internal/store/record_plan_baselines.go:675](../../internal/store/record_plan_baselines.go#L675) | `UpdateRecordPlanBaseline` | `FOR UPDATE` |
| [internal/store/record_plan_draft_dependencies.go:193](../../internal/store/record_plan_draft_dependencies.go#L193) | `requireAcyclicDraftDependencies` | `pg_advisory_xact_lock(20261126, hashtext($1))` |
| [internal/store/record_visibility_audience.go:42](../../internal/store/record_visibility_audience.go#L42) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/store/search_reindex.go:99](../../internal/store/search_reindex.go#L99) | `reindexSearchRecordBatch` | `FOR UPDATE` |
| [internal/store/search_reindex.go:137](../../internal/store/search_reindex.go#L137) | `searchReindexProjectSources` | `FOR UPDATE OF v` |
| [internal/store/search_reindex.go:141](../../internal/store/search_reindex.go#L141) | `searchReindexProjectSources` | `FOR UPDATE OF board` |
| [internal/store/search_reindex.go:146](../../internal/store/search_reindex.go#L146) | `searchReindexProjectSources` | `FOR UPDATE OF chart` |
| [internal/store/search_reindex.go:152](../../internal/store/search_reindex.go#L152) | `searchReindexSpaceSources` | `FOR UPDATE OF v` |
| [internal/store/search_reindex.go:157](../../internal/store/search_reindex.go#L157) | `searchReindexSpaceSources` | `FOR UPDATE OF board` |
| [internal/store/search_reindex.go:163](../../internal/store/search_reindex.go#L163) | `searchReindexSpaceSources` | `FOR UPDATE OF chart` |
| [internal/store/search_reindex.go:194](../../internal/store/search_reindex.go#L194) | `reindexSearchCatalogBatch` | `FOR UPDATE` |
| [internal/store/space_access_requests.go:271](../../internal/store/space_access_requests.go#L271) | `lockSpaceAccessRequestScope` | `FOR UPDATE` |
| [internal/store/space_business_lines.go:151](../../internal/store/space_business_lines.go#L151) | `readBusinessLineDirectory` | `FOR UPDATE` |
| [internal/store/space_business_lines.go:239](../../internal/store/space_business_lines.go#L239) | `resolveRecordBusinessLine` | `FOR SHARE` |
| [internal/store/space_recycle_bin.go:141](../../internal/store/space_recycle_bin.go#L141) | `changeSpaceLifecycle` | `FOR UPDATE` |
| [internal/store/space_recycle_bin.go:145](../../internal/store/space_recycle_bin.go#L145) | `changeSpaceLifecycle` | `FOR UPDATE OF s` |
| [internal/store/space_user_groups.go:198](../../internal/store/space_user_groups.go#L198) | `lockSpaceUserGroups` | `FOR UPDATE OF g NOWAIT` |
| [internal/store/spaces.go:42](../../internal/store/spaces.go#L42) | `spaceAccess` | `FOR UPDATE OF s` |
| [internal/store/spaces.go:117](../../internal/store/spaces.go#L117) | `lockSpacePair` | `FOR UPDATE` |
| [internal/store/store.go:59](../../internal/store/store.go#L59) | `projectRoleAccess` | `FOR UPDATE OF p, m` |
| [internal/store/tenant_directory.go:324](../../internal/store/tenant_directory.go#L324) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/store/tenant_directory.go:326](../../internal/store/tenant_directory.go#L326) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/store/tenant_directory.go:382](../../internal/store/tenant_directory.go#L382) | `deactivateTenantMember` | `FOR UPDATE OF p` |
| [internal/store/tenant_directory.go:395](../../internal/store/tenant_directory.go#L395) | `deactivateTenantMember` | `FOR UPDATE OF s` |
| [internal/store/tenant_permission_groups.go:130](../../internal/store/tenant_permission_groups.go#L130) | `loadPermissionGroup` | `FOR UPDATE` |
| [internal/store/view_access.go:362](../../internal/store/view_access.go#L362) | `validateViewAccessGroups` | `FOR SHARE OF permission_group` |
| [internal/store/webhook_delivery_enqueue.go:64](../../internal/store/webhook_delivery_enqueue.go#L64) | `enqueueWebhookDeliveries` | `FOR UPDATE OF s SKIP LOCKED` |
| [internal/store/webhook_delivery_worker.go:57](../../internal/store/webhook_delivery_worker.go#L57) | `LeaseWebhookDelivery` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/store/webhook_delivery_worker.go:87](../../internal/store/webhook_delivery_worker.go#L87) | `finishOverdueWebhookDeliveries` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/store/webhook_delivery_worker.go:138](../../internal/store/webhook_delivery_worker.go#L138) | `FinishWebhookDelivery` | `FOR UPDATE OF d` |
| [internal/store/work_item_type_reuse.go:72](../../internal/store/work_item_type_reuse.go#L72) | `readWorkItemTypeReuse` | `FOR UPDATE` |
| [internal/store/work_item_type_reuse_publication.go:20](../../internal/store/work_item_type_reuse_publication.go#L20) | `wakeWorkItemTypeReusesAfterPublication` | `FOR UPDATE` |
| [internal/store/work_item_type_reuse_source.go:109](../../internal/store/work_item_type_reuse_source.go#L109) | `lockWorkItemTypeReuseEndpoints` | `FOR SHARE` |
| [internal/store/work_item_type_reuse_source.go:118](../../internal/store/work_item_type_reuse_source.go#L118) | `lockWorkItemTypeReuseEndpoints` | `FOR UPDATE` |
| [internal/store/work_item_type_reuse_source.go:125](../../internal/store/work_item_type_reuse_source.go#L125) | `lockWorkItemTypeReuseEndpoints` | `FOR UPDATE` |
| [internal/store/work_time_daily_limit.go:24](../../internal/store/work_time_daily_limit.go#L24) | `lockWorkTimeDailyLimit` | `pg_advisory_xact_lock($1::integer,` |
| [internal/store/migrations/0001_baseline.sql:1470](../../internal/store/migrations/0001_baseline.sql#L1470) | `基线 DDL` | `FOR NO KEY UPDATE', TG_TABLE_SCHEMA)` |

## 命名的游标编解码入口

冻结 Go 源码共找到 28 个 `encode` / `decode` 命名入口。直接内联编码的游标及无编解码器的工作水位见锁序地图。

| 冻结源码 | 函数 |
|---|---|
| [internal/store/cross_project_plan_dependency_query.go:58](../../internal/store/cross_project_plan_dependency_query.go#L58) | `encodeCrossProjectPlanDependencyPosition` |
| [internal/store/cross_project_record_query.go:584](../../internal/store/cross_project_record_query.go#L584) | `encodeCrossProjectRecordCursor` |
| [internal/store/cross_project_record_query.go:592](../../internal/store/cross_project_record_query.go#L592) | `decodeCrossProjectRecordCursor` |
| [internal/store/cross_space_record_link_query.go:59](../../internal/store/cross_space_record_link_query.go#L59) | `decodeCrossSpaceCursor` |
| [internal/store/cross_space_record_link_query.go:81](../../internal/store/cross_space_record_link_query.go#L81) | `encodeCrossSpaceCursor` |
| [internal/store/event_subscription_cursor.go:85](../../internal/store/event_subscription_cursor.go#L85) | `encodeEventCursor` |
| [internal/store/event_subscription_cursor.go:134](../../internal/store/event_subscription_cursor.go#L134) | `decodeEventCursor` |
| [internal/store/global_search_model.go:217](../../internal/store/global_search_model.go#L217) | `decodeSearchPosition` |
| [internal/store/global_search_model.go:232](../../internal/store/global_search_model.go#L232) | `encodeSearchPosition` |
| [internal/store/panorama_view_operations.go:441](../../internal/store/panorama_view_operations.go#L441) | `encodePanoramaOperationCursor` |
| [internal/store/panorama_view_operations.go:448](../../internal/store/panorama_view_operations.go#L448) | `decodePanoramaOperationCursor` |
| [internal/store/panorama_view_query.go:496](../../internal/store/panorama_view_query.go#L496) | `encodePanoramaViewCursor` |
| [internal/store/panorama_view_query.go:506](../../internal/store/panorama_view_query.go#L506) | `encodePanoramaCursor` |
| [internal/store/panorama_view_query.go:511](../../internal/store/panorama_view_query.go#L511) | `decodePanoramaViewCursor` |
| [internal/store/panorama_workload_timeline_cursor.go:17](../../internal/store/panorama_workload_timeline_cursor.go#L17) | `encodePanoramaWorkloadTimelineCursor` |
| [internal/store/panorama_workload_timeline_cursor.go:25](../../internal/store/panorama_workload_timeline_cursor.go#L25) | `decodePanoramaWorkloadTimelineCursor` |
| [internal/store/permission_group_historical_usage.go:132](../../internal/store/permission_group_historical_usage.go#L132) | `decodePermissionGroupHistoricalCursor` |
| [internal/store/permission_group_usage.go:132](../../internal/store/permission_group_usage.go#L132) | `decodePermissionGroupUsageCursor` |
| [internal/store/record_history.go:375](../../internal/store/record_history.go#L375) | `decodeRecordHistoryPosition` |
| [internal/store/record_link_query.go:262](../../internal/store/record_link_query.go#L262) | `encodeRecordLinkCursor` |
| [internal/store/record_link_query.go:268](../../internal/store/record_link_query.go#L268) | `decodeRecordLinkCursor` |
| [internal/store/record_query_cursor.go:56](../../internal/store/record_query_cursor.go#L56) | `encodeRecordQueryCursor` |
| [internal/store/record_query_cursor.go:71](../../internal/store/record_query_cursor.go#L71) | `decodeRecordQueryCursor` |
| [internal/store/record_related_view_operations.go:180](../../internal/store/record_related_view_operations.go#L180) | `decodeRelatedViewOperationCursor` |
| [internal/store/record_related_view_read.go:296](../../internal/store/record_related_view_read.go#L296) | `decodeDetailRelatedPosition` |
| [internal/store/record_tree_query.go:243](../../internal/store/record_tree_query.go#L243) | `encodeCursor` |
| [internal/store/work_time_entries.go:103](../../internal/store/work_time_entries.go#L103) | `encodeWorkTimeEntryCursor` |
| [internal/store/work_time_entries.go:111](../../internal/store/work_time_entries.go#L111) | `decodeWorkTimeEntryCursor` |
