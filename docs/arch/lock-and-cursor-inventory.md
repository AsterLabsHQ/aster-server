# SQL 显式锁位点索引

当前源码和建库基线共找到 313 处显式行锁、表锁和 advisory lock。索引由 `cmd/archmap` 生成。事务边界和锁序解释见 [锁序与游标地图](lock-and-cursor-map.md)。

| 源码 | 函数或常量 | 锁语句片段 |
|---|---|---|
| [internal/biz/authz/permissions.go:129](../../internal/biz/authz/permissions.go#L129) | `permissions` | `FOR SHARE in the same transaction without bumping source revision, skip hidden fields and subtasks without hints, drop invalid values with caller-readable field IDs, and create through the standard creation path` |
| [internal/data/agent/attempt_control.go:85](../../internal/data/agent/attempt_control.go#L85) | `lockAttempt` | `FOR UPDATE OF a` |
| [internal/data/agent/claim.go:46](../../internal/data/agent/claim.go#L46) | `Claim` | `pg_advisory_xact_lock(hashtextextended($1,0))` |
| [internal/data/agent/config_store.go:33](../../internal/data/agent/config_store.go#L33) | `lockAgentMember` | `FOR UPDATE` |
| [internal/data/agent/config_store.go:35](../../internal/data/agent/config_store.go#L35) | `lockAgentMember` | `FOR SHARE` |
| [internal/data/agent/config_store.go:48](../../internal/data/agent/config_store.go#L48) | `lockActiveRuntime` | `FOR SHARE) locked` |
| [internal/data/agent/config_store.go:99](../../internal/data/agent/config_store.go#L99) | `Publish` | `FOR UPDATE` |
| [internal/data/agent/config_store.go:232](../../internal/data/agent/config_store.go#L232) | `LoadPinnedConfigTx` | `FOR SHARE OF a` |
| [internal/data/agent/execution_access.go:75](../../internal/data/agent/execution_access.go#L75) | `lockExecution` | `FOR UPDATE` |
| [internal/data/agent/execution_access.go:77](../../internal/data/agent/execution_access.go#L77) | `lockExecution` | `FOR SHARE` |
| [internal/data/agent/execution_access.go:102](../../internal/data/agent/execution_access.go#L102) | `lockExecution` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/agent/execution_access.go:107](../../internal/data/agent/execution_access.go#L107) | `lockExecution` | `FOR UPDATE` |
| [internal/data/agent/execution_access.go:141](../../internal/data/agent/execution_access.go#L141) | `shortenDeadlines` | `FOR UPDATE OF r)` |
| [internal/data/agent/human.go:92](../../internal/data/agent/human.go#L92) | `ActOnRun` | `FOR UPDATE` |
| [internal/data/agent/recovery.go:72](../../internal/data/agent/recovery.go#L72) | `cancelRuntimeRuns` | `FOR UPDATE` |
| [internal/data/agent/recovery.go:117](../../internal/data/agent/recovery.go#L117) | `CleanupExpiredAgentRuns` | `FOR UPDATE OF r SKIP LOCKED` |
| [internal/data/agent/registration.go:66](../../internal/data/agent/registration.go#L66) | `lockRuntimeBinding` | `FOR UPDATE` |
| [internal/data/agent/registration.go:68](../../internal/data/agent/registration.go#L68) | `lockRuntimeBinding` | `FOR SHARE` |
| [internal/data/agent/run_access.go:35](../../internal/data/agent/run_access.go#L35) | `lockMembers` | `FOR SHARE` |
| [internal/data/agent/run_access.go:47](../../internal/data/agent/run_access.go#L47) | `lockRecord` | `FOR SHARE OF r` |
| [internal/data/agent/run_access.go:60](../../internal/data/agent/run_access.go#L60) | `lockRecord` | `FOR SHARE OF g` |
| [internal/data/agent/run_access.go:78](../../internal/data/agent/run_access.go#L78) | `pin` | `FOR SHARE OF l,a` |
| [internal/data/agent/run_events.go:130](../../internal/data/agent/run_events.go#L130) | `withdraw` | `FOR UPDATE OF a` |
| [internal/data/agent/run_events.go:139](../../internal/data/agent/run_events.go#L139) | `withdraw` | `FOR UPDATE OF a` |
| [internal/data/agent/runtime.go:133](../../internal/data/agent/runtime.go#L133) | `lockRuntime` | `FOR UPDATE` |
| [internal/data/agent/service.go:77](../../internal/data/agent/service.go#L77) | `requireAdmin` | `FOR SHARE` |
| [internal/data/agent/service.go:85](../../internal/data/agent/service.go#L85) | `requireAdmin` | `FOR SHARE` |
| [internal/data/agent/service.go:139](../../internal/data/agent/service.go#L139) | `write` | `pg_advisory_xact_lock($1)` |
| [internal/data/authzread/installation_project_editor.go:32](../../internal/data/authzread/installation_project_editor.go#L32) | `ReadApplicationProjectEditorGrant` | `FOR SHARE OF i` |
| [internal/data/authzread/installation_project_editor.go:45](../../internal/data/authzread/installation_project_editor.go#L45) | `ReadApplicationProjectEditorGrant` | `FOR SHARE` |
| [internal/data/authzread/project_access.go:65](../../internal/data/authzread/project_access.go#L65) | `ShareMemberIdentities` | `FOR SHARE` |
| [internal/data/authzread/project_access.go:72](../../internal/data/authzread/project_access.go#L72) | `ShareMemberIdentities` | `FOR SHARE OF account` |
| [internal/data/authzread/project_access.go:227](../../internal/data/authzread/project_access.go#L227) | `MatchesPermissionGroup` | `FOR SHARE OF g` |
| [internal/data/authzsql/project_access.go:20](../../internal/data/authzsql/project_access.go#L20) | `ProjectRoleAccessLockSQL` | `FOR UPDATE OF p, m` |
| [internal/data/authzsql/project_access.go:23](../../internal/data/authzsql/project_access.go#L23) | `ProjectRoleAccessShareSQL` | `FOR SHARE OF p, m` |
| [internal/data/authzsql/project_access.go:33](../../internal/data/authzsql/project_access.go#L33) | `ProjectRoleAccessWithProjectLockSQL` | `FOR UPDATE OF p, m` |
| [internal/data/automation/record_projections.go:47](../../internal/data/automation/record_projections.go#L47) | `RefreshPlanNodeDatesTx` | `FOR NO KEY UPDATE` |
| [internal/data/automation/worker.go:70](../../internal/data/automation/worker.go#L70) | `automationProjectCandidateSQL` | `FOR SHARE OF p SKIP LOCKED` |
| [internal/data/automation/worker.go:167](../../internal/data/automation/worker.go#L167) | `runAutomationEventProject` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/data/automation/worker.go:169](../../internal/data/automation/worker.go#L169) | `runAutomationEventProject` | `FOR SHARE OF p SKIP LOCKED` |
| [internal/data/automation/worker.go:179](../../internal/data/automation/worker.go#L179) | `runAutomationEventProject` | `pg_try_advisory_xact_lock(hashtextextended(` |
| [internal/data/automation/worker_jobs.go:41](../../internal/data/automation/worker_jobs.go#L41) | `selectScheduledAutomationJobEnd` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/data/automation/worker_jobs.go:116](../../internal/data/automation/worker_jobs.go#L116) | `runScheduledAutomation` | `FOR UPDATE OF p SKIP LOCKED` |
| [internal/data/automation/worker_jobs.go:216](../../internal/data/automation/worker_jobs.go#L216) | `settleAutomationFailure` | `FOR UPDATE NOWAIT` |
| [internal/data/crossspace/field_bindings.go:309](../../internal/data/crossspace/field_bindings.go#L309) | `lockCrossSpaceFieldBindingRelations` | `FOR UPDATE` |
| [internal/data/crossspace/relations.go:39](../../internal/data/crossspace/relations.go#L39) | `loadCrossSpaceRelation` | `FOR UPDATE` |
| [internal/data/crossspace/relations.go:242](../../internal/data/crossspace/relations.go#L242) | `lockCrossSpaceDefinitionProjects` | `FOR UPDATE OF project` |
| [internal/data/crossspace/worker.go:117](../../internal/data/crossspace/worker.go#L117) | `settleCrossSpaceSyncFailure` | `FOR UPDATE` |
| [internal/data/crossspace/worker.go:161](../../internal/data/crossspace/worker.go#L161) | `consumeCrossSpaceSync` | `FOR SHARE SKIP LOCKED` |
| [internal/data/crossspace/worker.go:163](../../internal/data/crossspace/worker.go#L163) | `consumeCrossSpaceSync` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/crossspace/worker.go:226](../../internal/data/crossspace/worker.go#L226) | `consumeCrossSpaceSync` | `FOR SHARE` |
| [internal/data/crossspace/worker.go:242](../../internal/data/crossspace/worker.go#L242) | `lockCrossSpaceFieldRecords` | `FOR NO KEY UPDATE OF r NOWAIT` |
| [internal/data/crossspace/worker.go:260](../../internal/data/crossspace/worker.go#L260) | `loadReadyCrossSpaceSyncJob` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/definition/configuration.go:37](../../internal/data/definition/configuration.go#L37) | `manageProjectConfiguration` | `FOR UPDATE OF p` |
| [internal/data/definition/configuration.go:62](../../internal/data/definition/configuration.go#L62) | `manageProjectConfiguration` | `FOR UPDATE` |
| [internal/data/definition/cross_space_access.go:85](../../internal/data/definition/cross_space_access.go#L85) | `lockCrossSpaceSpacePair` | `FOR UPDATE` |
| [internal/data/definition/cross_space_access.go:91](../../internal/data/definition/cross_space_access.go#L91) | `shareActiveCrossSpaceSpacePair` | `FOR SHARE NOWAIT` |
| [internal/data/definition/invitation_roles.go:130](../../internal/data/definition/invitation_roles.go#L130) | `runClaimedInvitationRoles` | `FOR UPDATE` |
| [internal/data/definition/project_access.go:221](../../internal/data/definition/project_access.go#L221) | `lockProjectAccess` | `FOR UPDATE` |
| [internal/data/definition/project_access.go:228](../../internal/data/definition/project_access.go#L228) | `lockProjectAccess` | `FOR SHARE` |
| [internal/data/definition/project_access_requests.go:140](../../internal/data/definition/project_access_requests.go#L140) | `lockProjectAccessRequest` | `FOR UPDATE` |
| [internal/data/definition/project_creation_idempotency.go:82](../../internal/data/definition/project_creation_idempotency.go#L82) | `lockCreationKey` | `pg_advisory_xact_lock($1)` |
| [internal/data/definition/project_creation_preview.go:143](../../internal/data/definition/project_creation_preview.go#L143) | `authorizeProjectTemplateUse` | `FOR SHARE` |
| [internal/data/definition/project_creation_preview.go:436](../../internal/data/definition/project_creation_preview.go#L436) | `previewGroups` | `FOR SHARE` |
| [internal/data/definition/project_recycle_bin.go:24](../../internal/data/definition/project_recycle_bin.go#L24) | `projectLifecycleChangeLockQuery` | `FOR UPDATE OF p` |
| [internal/data/definition/project_recycle_bin.go:116](../../internal/data/definition/project_recycle_bin.go#L116) | `changeProjectLifecycle` | `FOR UPDATE` |
| [internal/data/definition/project_template_persistence.go:91](../../internal/data/definition/project_template_persistence.go#L91) | `projectTemplateRootLockQuery` | `FOR UPDATE OF t` |
| [internal/data/definition/project_template_recycle_bin.go:85](../../internal/data/definition/project_template_recycle_bin.go#L85) | `changeTemplateLifecycle` | `FOR UPDATE OF t` |
| [internal/data/definition/project_workflow_upgrade_jobs.go:88](../../internal/data/definition/project_workflow_upgrade_jobs.go#L88) | `runClaimedWorkflowUpgrade` | `FOR UPDATE OF job SKIP LOCKED` |
| [internal/data/definition/project_workflow_upgrade_jobs.go:118](../../internal/data/definition/project_workflow_upgrade_jobs.go#L118) | `runClaimedWorkflowUpgrade` | `FOR UPDATE` |
| [internal/data/definition/service.go:154](../../internal/data/definition/service.go#L154) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/data/definition/service.go:156](../../internal/data/definition/service.go#L156) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/data/definition/space_access_requests.go:277](../../internal/data/definition/space_access_requests.go#L277) | `lockSpaceAccessRequestScope` | `FOR UPDATE` |
| [internal/data/definition/space_business_lines.go:115](../../internal/data/definition/space_business_lines.go#L115) | `lockBusinessLineDirectoryRevisionSQL` | `FOR UPDATE` |
| [internal/data/definition/space_recycle_bin.go:159](../../internal/data/definition/space_recycle_bin.go#L159) | `changeSpaceLifecycle` | `FOR UPDATE` |
| [internal/data/definition/space_recycle_bin.go:163](../../internal/data/definition/space_recycle_bin.go#L163) | `changeSpaceLifecycle` | `FOR UPDATE OF s` |
| [internal/data/definition/space_user_groups.go:267](../../internal/data/definition/space_user_groups.go#L267) | `lockSpaceUserGroups` | `FOR UPDATE OF g NOWAIT` |
| [internal/data/definition/space_user_groups.go:302](../../internal/data/definition/space_user_groups.go#L302) | `loadSpacePermissionGroup` | `FOR UPDATE` |
| [internal/data/definition/spaces.go:31](../../internal/data/definition/spaces.go#L31) | `spaceAccess` | `FOR UPDATE OF s` |
| [internal/data/definition/work_item_type_reuse.go:32](../../internal/data/definition/work_item_type_reuse.go#L32) | `selectWorkItemTypeReuseLockSQL` | `FOR UPDATE` |
| [internal/data/definition/work_item_type_reuse.go:306](../../internal/data/definition/work_item_type_reuse.go#L306) | `lockWorkItemTypeReuseEndpoints` | `FOR SHARE` |
| [internal/data/definition/work_item_type_reuse.go:311](../../internal/data/definition/work_item_type_reuse.go#L311) | `lockWorkItemTypeReuseEndpoints` | `FOR UPDATE` |
| [internal/data/definition/work_item_type_reuse.go:323](../../internal/data/definition/work_item_type_reuse.go#L323) | `lockWorkItemTypeReuseEndpoints` | `FOR UPDATE` |
| [internal/data/definition/work_item_type_reuse_hooks.go:46](../../internal/data/definition/work_item_type_reuse_hooks.go#L46) | `wakeWorkItemTypeReusesAfterPublication` | `FOR UPDATE` |
| [internal/data/files/bindings.go:24](../../internal/data/files/bindings.go#L24) | `LockQuotaTx` | `FOR UPDATE` |
| [internal/data/files/client.go:199](../../internal/data/files/client.go#L199) | `load` | `FOR UPDATE` |
| [internal/data/files/media.go:26](../../internal/data/files/media.go#L26) | `SourceTx` | `FOR UPDATE OF o` |
| [internal/data/files/reconcile.go:164](../../internal/data/files/reconcile.go#L164) | `reclaim` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/files/worker.go:37](../../internal/data/files/worker.go#L37) | `candidateSQL` | `FOR UPDATE OF u SKIP LOCKED` |
| [internal/data/files/worker.go:150](../../internal/data/files/worker.go#L150) | `renew` | `FOR UPDATE` |
| [internal/data/files/worker.go:232](../../internal/data/files/worker.go#L232) | `runWithStore` | `FOR UPDATE` |
| [internal/data/identity/account_operator.go:54](../../internal/data/identity/account_operator.go#L54) | `SetAccountContact` | `FOR NO KEY UPDATE` |
| [internal/data/identity/account_operator.go:66](../../internal/data/identity/account_operator.go#L66) | `lockOperatorContact` | `pg_advisory_xact_lock(20261213,hashtext($1))` |
| [internal/data/identity/account_operator.go:76](../../internal/data/identity/account_operator.go#L76) | `lockPersonalAccountByContact` | `FOR NO KEY UPDATE OF u` |
| [internal/data/identity/account_sessions.go:181](../../internal/data/identity/account_sessions.go#L181) | `requirePlatformAdminSessionTx` | `FOR SHARE OF s` |
| [internal/data/identity/account_sessions.go:188](../../internal/data/identity/account_sessions.go#L188) | `requirePlatformAdminSessionTx` | `FOR SHARE` |
| [internal/data/identity/authorization.go:72](../../internal/data/identity/authorization.go#L72) | `RequireTenantAdminTx` | `FOR SHARE OF account` |
| [internal/data/identity/authorization.go:77](../../internal/data/identity/authorization.go#L77) | `RequireTenantAdminTx` | `FOR SHARE` |
| [internal/data/identity/authorization.go:111](../../internal/data/identity/authorization.go#L111) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/data/identity/authorization.go:113](../../internal/data/identity/authorization.go#L113) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/data/identity/connection_sign_in.go:221](../../internal/data/identity/connection_sign_in.go#L221) | `requireActiveConnection` | `FOR SHARE` |
| [internal/data/identity/identity_connections.go:585](../../internal/data/identity/identity_connections.go#L585) | `OperatorDisableSSORequired` | `FOR NO KEY UPDATE` |
| [internal/data/identity/identity_connections.go:722](../../internal/data/identity/identity_connections.go#L722) | `VerifyTenantDomain` | `FOR UPDATE` |
| [internal/data/identity/identity_connections.go:785](../../internal/data/identity/identity_connections.go#L785) | `VerifyTenantDomain` | `FOR UPDATE` |
| [internal/data/identity/invitations.go:482](../../internal/data/identity/invitations.go#L482) | `ResendTenantInvitation` | `FOR UPDATE OF i` |
| [internal/data/identity/invitations.go:558](../../internal/data/identity/invitations.go#L558) | `RevokeTenantInvitation` | `FOR UPDATE` |
| [internal/data/identity/invitations.go:698](../../internal/data/identity/invitations.go#L698) | `AcceptAccountInvitation` | `FOR NO KEY UPDATE` |
| [internal/data/identity/invitations.go:705](../../internal/data/identity/invitations.go#L705) | `AcceptAccountInvitation` | `FOR NO KEY UPDATE` |
| [internal/data/identity/invitations.go:720](../../internal/data/identity/invitations.go#L720) | `AcceptAccountInvitation` | `FOR UPDATE` |
| [internal/data/identity/invitations.go:838](../../internal/data/identity/invitations.go#L838) | `DeclineAccountInvitation` | `FOR NO KEY UPDATE` |
| [internal/data/identity/invitations.go:852](../../internal/data/identity/invitations.go#L852) | `DeclineAccountInvitation` | `FOR UPDATE` |
| [internal/data/identity/member_access_tokens.go:107](../../internal/data/identity/member_access_tokens.go#L107) | `lockMemberAccessTokenActorAccount` | `FOR NO KEY UPDATE OF account` |
| [internal/data/identity/member_login.go:139](../../internal/data/identity/member_login.go#L139) | `IssueSignInTicket` | `FOR SHARE OF s` |
| [internal/data/identity/member_login.go:181](../../internal/data/identity/member_login.go#L181) | `IssueSignInTicket` | `FOR UPDATE` |
| [internal/data/identity/member_login.go:248](../../internal/data/identity/member_login.go#L248) | `RedeemSignInTicket` | `FOR SHARE OF s` |
| [internal/data/identity/member_login.go:320](../../internal/data/identity/member_login.go#L320) | `CleanupExpiredMemberSessions` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/identity/member_login.go:329](../../internal/data/identity/member_login.go#L329) | `CleanupExpiredMemberSessions` | `FOR UPDATE OF sign SKIP LOCKED` |
| [internal/data/identity/member_login.go:336](../../internal/data/identity/member_login.go#L336) | `CleanupExpiredMemberSessions` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/identity/member_login.go:345](../../internal/data/identity/member_login.go#L345) | `CleanupExpiredMemberSessions` | `FOR UPDATE OF a SKIP LOCKED` |
| [internal/data/identity/member_login.go:353](../../internal/data/identity/member_login.go#L353) | `CleanupExpiredMemberSessions` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/identity/member_login.go:362](../../internal/data/identity/member_login.go#L362) | `CleanupExpiredMemberSessions` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/identity/member_login.go:370](../../internal/data/identity/member_login.go#L370) | `CleanupExpiredMemberSessions` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/identity/member_sessions.go:351](../../internal/data/identity/member_sessions.go#L351) | `requireMemberSession` | `FOR SHARE OF session` |
| [internal/data/identity/organization_directory.go:328](../../internal/data/identity/organization_directory.go#L328) | `lockOrganizationDirectorySpaces` | `FOR UPDATE OF space NOWAIT` |
| [internal/data/identity/organization_directory.go:344](../../internal/data/identity/organization_directory.go#L344) | `lockOrganizationDepartmentGroups` | `FOR UPDATE OF permission_group NOWAIT` |
| [internal/data/identity/organization_reporting_lines.go:108](../../internal/data/identity/organization_reporting_lines.go#L108) | `lockOrganizationReportingProjects` | `FOR UPDATE OF project NOWAIT` |
| [internal/data/identity/password_change.go:64](../../internal/data/identity/password_change.go#L64) | `lockCurrentPassword` | `FOR UPDATE` |
| [internal/data/identity/password_change.go:175](../../internal/data/identity/password_change.go#L175) | `ChangeAccountPassword` | `FOR SHARE OF s` |
| [internal/data/identity/password_logins.go:153](../../internal/data/identity/password_logins.go#L153) | `lockMemberForAccount` | `FOR NO KEY UPDATE` |
| [internal/data/identity/password_logins.go:164](../../internal/data/identity/password_logins.go#L164) | `lockPasswordSessionAccount` | `FOR NO KEY UPDATE` |
| [internal/data/identity/password_logins.go:185](../../internal/data/identity/password_logins.go#L185) | `lockUserAccount` | `FOR NO KEY UPDATE` |
| [internal/data/identity/password_setups.go:37](../../internal/data/identity/password_setups.go#L37) | `passwordLoginMember` | `FOR NO KEY UPDATE OF m` |
| [internal/data/identity/password_setups.go:304](../../internal/data/identity/password_setups.go#L304) | `lockPasswordRow` | `FOR UPDATE` |
| [internal/data/identity/platform_admin.go:112](../../internal/data/identity/platform_admin.go#L112) | `loadPlatformSettingsForShareTx` | `FOR SHARE` |
| [internal/data/identity/tenant_directory.go:245](../../internal/data/identity/tenant_directory.go#L245) | `deactivateTenantMember` | `FOR UPDATE OF p` |
| [internal/data/identity/tenant_directory.go:262](../../internal/data/identity/tenant_directory.go#L262) | `deactivateTenantMember` | `FOR UPDATE OF s` |
| [internal/data/identity/tenant_permission_groups.go:69](../../internal/data/identity/tenant_permission_groups.go#L69) | `loadTenantPermissionGroup` | `FOR UPDATE` |
| [internal/data/identity/tenant_provisioning.go:133](../../internal/data/identity/tenant_provisioning.go#L133) | `CreateAccountOrganization` | `FOR NO KEY UPDATE` |
| [internal/data/identity/tenant_provisioning.go:144](../../internal/data/identity/tenant_provisioning.go#L144) | `CreateAccountOrganization` | `FOR SHARE` |
| [internal/data/identity/tenant_provisioning.go:217](../../internal/data/identity/tenant_provisioning.go#L217) | `requireUninitializedSingleTenant` | `pg_advisory_xact_lock(20261212,1)` |
| [internal/data/identity/tenant_roles.go:59](../../internal/data/identity/tenant_roles.go#L59) | `lockTenantRoleAccounts` | `FOR NO KEY UPDATE OF m` |
| [internal/data/identity/tenant_roles.go:65](../../internal/data/identity/tenant_roles.go#L65) | `lockTenantRoleAccounts` | `FOR NO KEY UPDATE OF u` |
| [internal/data/identity/verification_codes.go:147](../../internal/data/identity/verification_codes.go#L147) | `requireAccountSession` | `FOR SHARE OF s` |
| [internal/data/identity/verification_codes.go:243](../../internal/data/identity/verification_codes.go#L243) | `RequestVerificationCode` | `pg_advisory_xact_lock(20261225,hashtext($1))` |
| [internal/data/identity/verification_codes.go:756](../../internal/data/identity/verification_codes.go#L756) | `DeliverNextIdentityMail` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/identity/verification_codes.go:773](../../internal/data/identity/verification_codes.go#L773) | `DeliverNextIdentityMail` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/importexport/application_execution.go:52](../../internal/data/importexport/application_execution.go#L52) | `loadImportInstallationProof` | `FOR UPDATE` |
| [internal/data/importexport/application_execution.go:169](../../internal/data/importexport/application_execution.go#L169) | `LockBatchErrorProjectScopeTx` | `FOR UPDATE` |
| [internal/data/importexport/execution.go:199](../../internal/data/importexport/execution.go#L199) | `lockRecordImportAdmission` | `pg_advisory_xact_lock(hashtext('record_import:' \|\| $1))` |
| [internal/data/importexport/execution.go:206](../../internal/data/importexport/execution.go#L206) | `checkIncompleteRecordImportLimit` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/data/importexport/execution.go:213](../../internal/data/importexport/execution.go#L213) | `checkIncompleteRecordImportLimit` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/data/importexport/exports.go:218](../../internal/data/importexport/exports.go#L218) | `CancelRecordExport` | `FOR UPDATE` |
| [internal/data/importexport/exports.go:364](../../internal/data/importexport/exports.go#L364) | `claimRecordExport` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/importexport/exports.go:422](../../internal/data/importexport/exports.go#L422) | `runRecordExport` | `FOR UPDATE` |
| [internal/data/importexport/sessions.go:238](../../internal/data/importexport/sessions.go#L238) | `loadRecordImportSessionRow` | `FOR UPDATE` |
| [internal/data/importexport/worker.go:95](../../internal/data/importexport/worker.go#L95) | `loadReadyImportRows` | `FOR UPDATE OF r` |
| [internal/data/importexport/worker.go:218](../../internal/data/importexport/worker.go#L218) | `claimRecordImport` | `FOR UPDATE OF s SKIP LOCKED` |
| [internal/data/importexport/worker.go:763](../../internal/data/importexport/worker.go#L763) | `lockRecordImportSessionSkipLocked` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/importexport/worker.go:1032](../../internal/data/importexport/worker.go#L1032) | `lockRecordImportMaintenanceProject` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/importexport/worker.go:1065](../../internal/data/importexport/worker.go#L1065) | `CleanupExpiredRecordImports` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/importexport/worker.go:1103](../../internal/data/importexport/worker.go#L1103) | `CleanupExpiredRecordImports` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/jobs/delivery.go:26](../../internal/data/jobs/delivery.go#L26) | `TryLockDeliveryTenantTx` | `pg_try_advisory_xact_lock(hashtextextended(` |
| [internal/data/jobs/store.go:172](../../internal/data/jobs/store.go#L172) | `lockedLease` | `FOR UPDATE` |
| [internal/data/media/query.go:53](../../internal/data/media/query.go#L53) | `read` | `FOR SHARE` |
| [internal/data/media/worker.go:109](../../internal/data/media/worker.go#L109) | `sweep` | `FOR UPDATE SKIP LOCKED) RETURNING attempt_id,prefix` |
| [internal/data/media/worker.go:135](../../internal/data/media/worker.go#L135) | `claim` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/media/worker.go:168](../../internal/data/media/worker.go#L168) | `lock` | `FOR UPDATE` |
| [internal/data/notification/automation_channels.go:30](../../internal/data/notification/automation_channels.go#L30) | `ProjectAutomationChannelTx` | `FOR SHARE OF c` |
| [internal/data/notification/mail.go:142](../../internal/data/notification/mail.go#L142) | `claimDailyNotificationMailSQL` | `FOR UPDATE OF pref SKIP LOCKED` |
| [internal/data/notification/mail.go:158](../../internal/data/notification/mail.go#L158) | `claimRetryingInstantMailSQL` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/data/notification/mail.go:176](../../internal/data/notification/mail.go#L176) | `claimFreshInstantMailSQL` | `FOR UPDATE OF n SKIP LOCKED` |
| [internal/data/notification/mail.go:584](../../internal/data/notification/mail.go#L584) | `settleDailyMailTx` | `FOR UPDATE` |
| [internal/data/notification/member_notification_actions.go:104](../../internal/data/notification/member_notification_actions.go#L104) | `NotificationActionSeedTx` | `FOR SHARE OF notification` |
| [internal/data/notification/member_notification_merge.go:48](../../internal/data/notification/member_notification_merge.go#L48) | `LockMemberNotificationRecipientsTx` | `pg_advisory_xact_lock(high, low) FROM keys ORDER BY high, low` |
| [internal/data/notification/member_notifications.go:400](../../internal/data/notification/member_notifications.go#L400) | `lockMemberNotificationWrite` | `FOR SHARE OF project` |
| [internal/data/notification/member_notifications.go:415](../../internal/data/notification/member_notifications.go#L415) | `lockMemberNotificationWrite` | `FOR SHARE OF space` |
| [internal/data/notification/member_notifications.go:435](../../internal/data/notification/member_notifications.go#L435) | `lockMemberNotificationWrite` | `FOR SHARE OF g` |
| [internal/data/notification/member_notifications.go:467](../../internal/data/notification/member_notifications.go#L467) | `markVisibleMemberNotificationsRead` | `FOR UPDATE OF notification` |
| [internal/data/notification/notification_channel_delivery.go:151](../../internal/data/notification/notification_channel_delivery.go#L151) | `claimNotificationChannelDeliveryTx` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/data/notification/notification_channel_delivery.go:212](../../internal/data/notification/notification_channel_delivery.go#L212) | `lockNotificationDeliveryChannel` | `FOR SHARE` |
| [internal/data/notification/notification_channel_delivery.go:294](../../internal/data/notification/notification_channel_delivery.go#L294) | `prepareNotificationChannelDeliveryOnce` | `FOR SHARE` |
| [internal/data/notification/notification_channel_delivery.go:373](../../internal/data/notification/notification_channel_delivery.go#L373) | `loadNotificationDeliveryAuthority` | `FOR UPDATE OF d` |
| [internal/data/notification/notification_channels.go:261](../../internal/data/notification/notification_channels.go#L261) | `lockNotificationChannel` | `FOR UPDATE` |
| [internal/data/notification/preferences.go:158](../../internal/data/notification/preferences.go#L158) | `UpdateMemberNotificationPreferences` | `FOR UPDATE` |
| [internal/data/openplatform/application_authorization.go:44](../../internal/data/openplatform/application_authorization.go#L44) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/data/openplatform/application_authorization.go:62](../../internal/data/openplatform/application_authorization.go#L62) | `lockTenantAdmin` | `FOR SHARE OF account` |
| [internal/data/openplatform/application_authorization.go:67](../../internal/data/openplatform/application_authorization.go#L67) | `lockTenantAdmin` | `FOR SHARE` |
| [internal/data/openplatform/application_credentials.go:74](../../internal/data/openplatform/application_credentials.go#L74) | `IssueApplicationToken` | `FOR UPDATE` |
| [internal/data/openplatform/application_grants.go:60](../../internal/data/openplatform/application_grants.go#L60) | `PutApplicationProjectGrant` | `FOR UPDATE` |
| [internal/data/openplatform/application_management.go:220](../../internal/data/openplatform/application_management.go#L220) | `findApplicationInstallation` | `FOR UPDATE OF i` |
| [internal/data/openplatform/event_subscriptions.go:72](../../internal/data/openplatform/event_subscriptions.go#L72) | `loadEventSubscription` | `FOR UPDATE OF s` |
| [internal/data/openplatform/event_subscriptions.go:104](../../internal/data/openplatform/event_subscriptions.go#L104) | `lockEventInstallation` | `FOR UPDATE` |
| [internal/data/openplatform/event_subscriptions.go:189](../../internal/data/openplatform/event_subscriptions.go#L189) | `requireEventInstallationScope` | `FOR UPDATE` |
| [internal/data/openplatform/event_subscriptions.go:218](../../internal/data/openplatform/event_subscriptions.go#L218) | `lockEventProject` | `FOR UPDATE OF p` |
| [internal/data/openplatform/webhook_delivery_enqueue.go:70](../../internal/data/openplatform/webhook_delivery_enqueue.go#L70) | `EnqueueWebhookDeliveries` | `FOR UPDATE OF s SKIP LOCKED` |
| [internal/data/openplatform/webhook_delivery_worker.go:153](../../internal/data/openplatform/webhook_delivery_worker.go#L153) | `claimWebhookDeliveryTx` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/data/openplatform/webhook_delivery_worker.go:201](../../internal/data/openplatform/webhook_delivery_worker.go#L201) | `ArchiveWebhookDeliveries` | `FOR UPDATE OF d SKIP LOCKED` |
| [internal/data/openplatform/webhook_delivery_worker.go:272](../../internal/data/openplatform/webhook_delivery_worker.go#L272) | `finishWebhookDelivery` | `FOR UPDATE OF d` |
| [internal/data/outbox/message_inbox.go:73](../../internal/data/outbox/message_inbox.go#L73) | `atOffset` | `FOR UPDATE` |
| [internal/data/outbox/message_inbox.go:136](../../internal/data/outbox/message_inbox.go#L136) | `project` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/data/outbox/message_inbox.go:161](../../internal/data/outbox/message_inbox.go#L161) | `project` | `FOR UPDATE` |
| [internal/data/outbox/message_relay.go:32](../../internal/data/outbox/message_relay.go#L32) | `LeaseMessageRelay` | `FOR UPDATE OF q SKIP LOCKED` |
| [internal/data/outbox/projection_offsets.go:115](../../internal/data/outbox/projection_offsets.go#L115) | `ApplyBrokerRecord` | `FOR UPDATE` |
| [internal/data/outbox/projection_rebuild.go:25](../../internal/data/outbox/projection_rebuild.go#L25) | `RebuildBrokerProjection` | `LOCK TABLE event_projection_inbox, event_projection_counts IN SHARE ROW EXCLUSIVE MODE` |
| [internal/data/outbox/relay.go:34](../../internal/data/outbox/relay.go#L34) | `LeaseEventRelay` | `FOR UPDATE OF q SKIP LOCKED` |
| [internal/data/planning/cross_project_node_start_worker.go:89](../../internal/data/planning/cross_project_node_start_worker.go#L89) | `runClaimedCrossProjectNodeStart` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/planning/cross_project_node_start_worker.go:99](../../internal/data/planning/cross_project_node_start_worker.go#L99) | `runClaimedCrossProjectNodeStart` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/planning/cross_project_node_start_worker.go:124](../../internal/data/planning/cross_project_node_start_worker.go#L124) | `runClaimedCrossProjectNodeStart` | `FOR UPDATE` |
| [internal/data/planning/cross_project_plan_schedule_undo.go:189](../../internal/data/planning/cross_project_plan_schedule_undo.go#L189) | `loadCrossProjectPlanScheduleUndoResult` | `FOR UPDATE` |
| [internal/data/planning/holiday_calendar.go:32](../../internal/data/planning/holiday_calendar.go#L32) | `lockScheduleHolidayRegion` | `pg_advisory_xact_lock_shared($2::integer, hashtext(region))` |
| [internal/data/planning/holiday_calendar.go:40](../../internal/data/planning/holiday_calendar.go#L40) | `lockHolidayRegionForWrite` | `pg_advisory_xact_lock($2::integer, hashtext($1))` |
| [internal/data/planning/plan_access.go:280](../../internal/data/planning/plan_access.go#L280) | `appInstallationAccess` | `FOR UPDATE` |
| [internal/data/planning/plan_access.go:351](../../internal/data/planning/plan_access.go#L351) | `applicationProjectRevision` | `FOR UPDATE OF p` |
| [internal/data/planning/plan_access.go:480](../../internal/data/planning/plan_access.go#L480) | `lockTenantAdminSubject` | `FOR SHARE` |
| [internal/data/planning/plan_access.go:636](../../internal/data/planning/plan_access.go#L636) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/data/planning/planning_teams.go:192](../../internal/data/planning/planning_teams.go#L192) | `loadPlanningTeamTx` | `FOR UPDATE` |
| [internal/data/planning/record_plan_activity_dependencies.go:370](../../internal/data/planning/record_plan_activity_dependencies.go#L370) | `lockPlanDependencyGraph` | `pg_advisory_xact_lock(20261126, hashtext($1))` |
| [internal/data/planning/record_plan_baselines.go:74](../../internal/data/planning/record_plan_baselines.go#L74) | `lockRecordMutableForBaseline` | `FOR SHARE` |
| [internal/data/planning/record_plan_baselines.go:208](../../internal/data/planning/record_plan_baselines.go#L208) | `createRecordPlanBaselineInTx` | `FOR UPDATE` |
| [internal/data/planning/record_plan_baselines.go:633](../../internal/data/planning/record_plan_baselines.go#L633) | `UpdateRecordPlanBaseline` | `FOR UPDATE` |
| [internal/data/planning/record_plan_draft_dependencies.go:200](../../internal/data/planning/record_plan_draft_dependencies.go#L200) | `requireAcyclicDraftDependencies` | `pg_advisory_xact_lock(20261126, hashtext($1))` |
| [internal/data/planning/record_plan_schedule_locks.go:83](../../internal/data/planning/record_plan_schedule_locks.go#L83) | `lockScheduleRecords` | `FOR NO KEY UPDATE OF r` |
| [internal/data/planning/record_plan_schedule_snapshot.go:196](../../internal/data/planning/record_plan_schedule_snapshot.go#L196) | `lockCrossProjectWriteProjects` | `FOR UPDATE OF p` |
| [internal/data/planning/record_plan_schedule_undo.go:224](../../internal/data/planning/record_plan_schedule_undo.go#L224) | `loadRecordPlanScheduleApplication` | `FOR UPDATE` |
| [internal/data/planning/service.go:281](../../internal/data/planning/service.go#L281) | `lockTenantDirectoryTx` | `FOR NO KEY UPDATE` |
| [internal/data/planning/service.go:283](../../internal/data/planning/service.go#L283) | `lockTenantDirectoryTx` | `FOR SHARE` |
| [internal/data/planning/work_calendar.go:334](../../internal/data/planning/work_calendar.go#L334) | `authorizeMemberWorkTimeTx` | `FOR SHARE` |
| [internal/data/planning/work_calendar.go:372](../../internal/data/planning/work_calendar.go#L372) | `loadMemberWorkTimeTx` | `FOR UPDATE` |
| [internal/data/planning/work_time_entries.go:568](../../internal/data/planning/work_time_entries.go#L568) | `lockWorkTimeDailyLimitTx` | `pg_advisory_xact_lock($1::integer,` |
| [internal/data/query/metrics/notification_digest.go:270](../../internal/data/query/metrics/notification_digest.go#L270) | `lockDigestInstallationProjects` | `FOR SHARE OF g` |
| [internal/data/query/metrics/notification_digest.go:289](../../internal/data/query/metrics/notification_digest.go#L289) | `lockDigestPublisherProjects` | `FOR SHARE OF m` |
| [internal/data/query/panorama/view_commands.go:276](../../internal/data/query/panorama/view_commands.go#L276) | `lockPanoramaProjectsForWrite` | `FOR UPDATE` |
| [internal/data/query/panorama/view_commands.go:306](../../internal/data/query/panorama/view_commands.go#L306) | `lockPanoramaSourceGroupsForWrite` | `FOR SHARE OF g` |
| [internal/data/query/panorama/view_commands.go:876](../../internal/data/query/panorama/view_commands.go#L876) | `lockPanoramaWorkloadDefaultTeams` | `FOR SHARE OF team` |
| [internal/data/schema/migrate/executor.go:94](../../internal/data/schema/migrate/executor.go#L94) | `attempt` | `pg_advisory_lock(49464612282)` |
| [internal/data/schema/migrate.go:167](../../internal/data/schema/migrate.go#L167) | `seedDemo` | `pg_advisory_xact_lock(20261212, 1)` |
| [internal/data/search/recent_search.go:172](../../internal/data/search/recent_search.go#L172) | `RecordRecentSearchItem` | `pg_advisory_xact_lock($3::int,` |
| [internal/data/search/recent_search.go:205](../../internal/data/search/recent_search.go#L205) | `lockRecentSearchMember` | `FOR SHARE` |
| [internal/data/search/recent_search.go:214](../../internal/data/search/recent_search.go#L214) | `lockRecentSearchMember` | `FOR SHARE OF member` |
| [internal/data/search/recent_search.go:223](../../internal/data/search/recent_search.go#L223) | `lockRecentSearchMember` | `FOR SHARE OF account` |
| [internal/data/search/recent_search.go:317](../../internal/data/search/recent_search.go#L317) | `lockRecentSearchTarget` | `FOR SHARE OF project, membership` |
| [internal/data/search/recent_search.go:327](../../internal/data/search/recent_search.go#L327) | `lockRecentSearchTarget` | `FOR SHARE OF space` |
| [internal/data/search/recent_search.go:345](../../internal/data/search/recent_search.go#L345) | `lockResource` | `FOR SHARE OF r` |
| [internal/data/search/recent_search.go:358](../../internal/data/search/recent_search.go#L358) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/data/search/recent_search.go:363](../../internal/data/search/recent_search.go#L363) | `lockResource` | `FOR SHARE OF view` |
| [internal/data/search/recent_search.go:379](../../internal/data/search/recent_search.go#L379) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/data/search/recent_search.go:384](../../internal/data/search/recent_search.go#L384) | `lockResource` | `FOR SHARE OF view` |
| [internal/data/search/recent_search.go:396](../../internal/data/search/recent_search.go#L396) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/data/search/recent_search.go:402](../../internal/data/search/recent_search.go#L402) | `lockResource` | `FOR SHARE OF board` |
| [internal/data/search/recent_search.go:414](../../internal/data/search/recent_search.go#L414) | `lockResource` | `FOR SHARE OF permission_group` |
| [internal/data/search/reindex.go:148](../../internal/data/search/reindex.go#L148) | `reindexSearchRecordBatch` | `FOR UPDATE` |
| [internal/data/search/reindex.go:212](../../internal/data/search/reindex.go#L212) | `reindexSearchCatalogBatch` | `FOR UPDATE` |
| [internal/data/search/reindex.go:245](../../internal/data/search/reindex.go#L245) | `queryReindexCatalogRows` | `FOR UPDATE OF v` |
| [internal/data/search/reindex.go:251](../../internal/data/search/reindex.go#L251) | `queryReindexCatalogRows` | `FOR UPDATE OF board` |
| [internal/data/search/reindex.go:258](../../internal/data/search/reindex.go#L258) | `queryReindexCatalogRows` | `FOR UPDATE OF chart` |
| [internal/data/search/reindex.go:263](../../internal/data/search/reindex.go#L263) | `queryReindexCatalogRows` | `FOR UPDATE OF v` |
| [internal/data/search/reindex.go:270](../../internal/data/search/reindex.go#L270) | `queryReindexCatalogRows` | `FOR UPDATE OF board` |
| [internal/data/search/reindex.go:278](../../internal/data/search/reindex.go#L278) | `queryReindexCatalogRows` | `FOR UPDATE OF chart` |
| [internal/data/tx/planning/schedule_graph_lock.go:12](../../internal/data/tx/planning/schedule_graph_lock.go#L12) | `ScheduleGraphReadLockSQL` | `pg_advisory_xact_lock_shared(key) FROM keys ORDER BY key` |
| [internal/data/tx/planning/schedule_graph_lock.go:17](../../internal/data/tx/planning/schedule_graph_lock.go#L17) | `ScheduleGraphWriteLockSQL` | `pg_advisory_xact_lock(key) FROM keys ORDER BY key` |
| [internal/data/views/metric_boards.go:231](../../internal/data/views/metric_boards.go#L231) | `resolveMetricBoardScope` | `FOR SHARE` |
| [internal/data/views/metric_boards.go:275](../../internal/data/views/metric_boards.go#L275) | `findMetricBoard` | `FOR UPDATE OF b` |
| [internal/data/views/metric_boards.go:593](../../internal/data/views/metric_boards.go#L593) | `RestoreMetricBoardFromRecycleBin` | `FOR UPDATE` |
| [internal/data/views/panorama_view_access.go:269](../../internal/data/views/panorama_view_access.go#L269) | `validatePanoramaViewGroups` | `FOR SHARE` |
| [internal/data/views/panorama_view_access.go:599](../../internal/data/views/panorama_view_access.go#L599) | `PinPanoramaWorkloadView` | `FOR SHARE OF v` |
| [internal/data/views/project_view_access.go:309](../../internal/data/views/project_view_access.go#L309) | `validateViewAccessGroups` | `FOR SHARE OF permission_group` |
| [internal/data/views/project_view_commands.go:59](../../internal/data/views/project_view_commands.go#L59) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/data/views/project_view_commands.go:477](../../internal/data/views/project_view_commands.go#L477) | `lockProjectViewReadableGroups` | `FOR SHARE OF g` |
| [internal/data/views/service.go:327](../../internal/data/views/service.go#L327) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/data/views/service.go:360](../../internal/data/views/service.go#L360) | `spaceAccess` | `FOR UPDATE OF s` |
| [internal/data/views/status_spans.go:176](../../internal/data/views/status_spans.go#L176) | `advanceStatusSpansTx` | `FOR UPDATE` |
| [internal/data/workitem/access.go:49](../../internal/data/workitem/access.go#L49) | `lockTenantDirectory` | `FOR NO KEY UPDATE` |
| [internal/data/workitem/access.go:51](../../internal/data/workitem/access.go#L51) | `lockTenantDirectory` | `FOR SHARE` |
| [internal/data/workitem/access.go:172](../../internal/data/workitem/access.go#L172) | `appInstallationAccessWithLock` | `FOR SHARE` |
| [internal/data/workitem/access.go:174](../../internal/data/workitem/access.go#L174) | `appInstallationAccessWithLock` | `FOR UPDATE` |
| [internal/data/workitem/access.go:225](../../internal/data/workitem/access.go#L225) | `applicationProjectRevisionWithLock` | `FOR SHARE OF p` |
| [internal/data/workitem/access.go:227](../../internal/data/workitem/access.go#L227) | `applicationProjectRevisionWithLock` | `FOR UPDATE OF p` |
| [internal/data/workitem/access.go:254](../../internal/data/workitem/access.go#L254) | `applicationProjectRevisionWithLock` | `FOR SHARE OF grant_role` |
| [internal/data/workitem/access.go:460](../../internal/data/workitem/access.go#L460) | `lockOrdinaryRecordWrite` | `FOR NO KEY UPDATE OF r` |
| [internal/data/workitem/access.go:549](../../internal/data/workitem/access.go#L549) | `lockRecordVisibilityGroups` | `FOR SHARE OF g` |
| [internal/data/workitem/attachments.go:31](../../internal/data/workitem/attachments.go#L31) | `fileGrantID` | `FOR SHARE` |
| [internal/data/workitem/automation_worker_access.go:64](../../internal/data/workitem/automation_worker_access.go#L64) | `lockSharedAutomationWorkerSource` | `FOR SHARE OF r` |
| [internal/data/workitem/comment_files.go:124](../../internal/data/workitem/comment_files.go#L124) | `CleanupOrphanedCommentFiles` | `FOR UPDATE OF b SKIP LOCKED` |
| [internal/data/workitem/cross_space_link_write_access.go:98](../../internal/data/workitem/cross_space_link_write_access.go#L98) | `lockCrossSpaceLinkWriteProjects` | `FOR UPDATE OF p` |
| [internal/data/workitem/development_links.go:180](../../internal/data/workitem/development_links.go#L180) | `refreshDevelopmentLink` | `FOR UPDATE` |
| [internal/data/workitem/history.go:1058](../../internal/data/workitem/history.go#L1058) | `resolveBusinessLineNodeGrant` | `FOR SHARE OF directory` |
| [internal/data/workitem/idempotency.go:42](../../internal/data/workitem/idempotency.go#L42) | `lockIdempotencyReceiptScope` | `pg_advisory_xact_lock(hashtextextended(` |
| [internal/data/workitem/node_intent_locks.go:48](../../internal/data/workitem/node_intent_locks.go#L48) | `lockNodeIntentRoots` | `FOR NO KEY UPDATE OF r NOWAIT` |
| [internal/data/workitem/node_intents.go:411](../../internal/data/workitem/node_intents.go#L411) | `WithdrawRecordNodeIntent` | `FOR UPDATE` |
| [internal/data/workitem/node_intents.go:457](../../internal/data/workitem/node_intents.go#L457) | `SettleNodeIntentFailureTx` | `FOR UPDATE` |
| [internal/data/workitem/node_intents.go:515](../../internal/data/workitem/node_intents.go#L515) | `ApplyNodeIntentTx` | `FOR UPDATE` |
| [internal/data/workitem/node_intents.go:562](../../internal/data/workitem/node_intents.go#L562) | `lockNodeIntentWorkerScopes` | `FOR SHARE SKIP LOCKED` |
| [internal/data/workitem/node_intents.go:569](../../internal/data/workitem/node_intents.go#L569) | `lockNodeIntentWorkerScopes` | `FOR SHARE SKIP LOCKED` |
| [internal/data/workitem/node_intents.go:572](../../internal/data/workitem/node_intents.go#L572) | `lockNodeIntentWorkerScopes` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/workitem/record_access_writes.go:376](../../internal/data/workitem/record_access_writes.go#L376) | `lockTenantAdminSubject` | `FOR SHARE OF account` |
| [internal/data/workitem/record_access_writes.go:381](../../internal/data/workitem/record_access_writes.go#L381) | `lockTenantAdminSubject` | `FOR SHARE` |
| [internal/data/workitem/record_access_writes.go:461](../../internal/data/workitem/record_access_writes.go#L461) | `manageProjectConfiguration` | `FOR UPDATE OF p` |
| [internal/data/workitem/record_access_writes.go:482](../../internal/data/workitem/record_access_writes.go#L482) | `manageProjectConfiguration` | `FOR UPDATE` |
| [internal/data/workitem/record_automation.go:192](../../internal/data/workitem/record_automation.go#L192) | `automationAssigneeIDs` | `FOR SHARE OF m, u NOWAIT` |
| [internal/data/workitem/record_batch_job.go:310](../../internal/data/workitem/record_batch_job.go#L310) | `CancelRecordBatch` | `FOR UPDATE` |
| [internal/data/workitem/record_batch_job.go:393](../../internal/data/workitem/record_batch_job.go#L393) | `claimRecordBatch` | `FOR UPDATE SKIP LOCKED` |
| [internal/data/workitem/record_batch_job.go:464](../../internal/data/workitem/record_batch_job.go#L464) | `runRecordBatch` | `FOR UPDATE` |
| [internal/data/workitem/record_batch_job.go:673](../../internal/data/workitem/record_batch_job.go#L673) | `CleanupExpiredRecordBatches` | `FOR UPDATE SKIP LOCKED) due` |
| [internal/data/workitem/record_batch_node_action.go:699](../../internal/data/workitem/record_batch_node_action.go#L699) | `readNodeIntentMemberFence` | `FOR SHARE OF s` |
| [internal/data/workitem/record_batch_node_action.go:723](../../internal/data/workitem/record_batch_node_action.go#L723) | `readNodeIntentMemberFence` | `FOR SHARE OF member,account` |
| [internal/data/workitem/record_business_line.go:138](../../internal/data/workitem/record_business_line.go#L138) | `readCreateBusinessLineDirectoryRevision` | `FOR SHARE` |
| [internal/data/workitem/record_business_line.go:194](../../internal/data/workitem/record_business_line.go#L194) | `resolveRecordBusinessLine` | `FOR SHARE` |
| [internal/data/workitem/record_copy.go:333](../../internal/data/workitem/record_copy.go#L333) | `lockRecordForCopy` | `FOR SHARE OF r` |
| [internal/data/workitem/record_copy.go:382](../../internal/data/workitem/record_copy.go#L382) | `loadCopyableSubtasks` | `FOR SHARE OF r` |
| [internal/data/workitem/record_cross_space.go:293](../../internal/data/workitem/record_cross_space.go#L293) | `sqlLockCreationProjectShare` | `FOR SHARE OF p` |
| [internal/data/workitem/record_cross_space.go:294](../../internal/data/workitem/record_cross_space.go#L294) | `sqlLockCreationProjectUpdate` | `FOR UPDATE OF p` |
| [internal/data/workitem/sprint_scope.go:321](../../internal/data/workitem/sprint_scope.go#L321) | `lockActiveSprintRowTx` | `FOR NO KEY UPDATE OF sprint` |
| [test/testworld/identityfixture/tenant_admin.go:15](../../test/testworld/identityfixture/tenant_admin.go#L15) | `BootstrapTenantAdmin` | `FOR NO KEY UPDATE` |

## 命名的游标编解码入口

当前 Go 源码共找到 43 个 `encode` / `decode` 命名入口。直接内联编码的游标及无编解码器的工作水位见锁序地图。

| 源码 | 函数 |
|---|---|
| [internal/data/crossspace/sync_receipts.go:106](../../internal/data/crossspace/sync_receipts.go#L106) | `decodeSyncReceiptPosition` |
| [internal/data/definition/permission_group_historical_usage.go:123](../../internal/data/definition/permission_group_historical_usage.go#L123) | `decodePermissionGroupHistoricalCursor` |
| [internal/data/definition/permission_group_usage.go:111](../../internal/data/definition/permission_group_usage.go#L111) | `decodePermissionGroupUsageCursor` |
| [internal/data/definition/space_access_request_query.go:104](../../internal/data/definition/space_access_request_query.go#L104) | `decodeSpaceAccessRequestPosition` |
| [internal/data/definition/space_audit.go:105](../../internal/data/definition/space_audit.go#L105) | `decodeSpaceAuditPosition` |
| [internal/data/identity/invitations.go:109](../../internal/data/identity/invitations.go#L109) | `decodeTenantInvitationCursor` |
| [internal/data/notification/member_notifications.go:488](../../internal/data/notification/member_notifications.go#L488) | `decodeMemberNotificationPosition` |
| [internal/data/openplatform/event_subscription_cursor.go:89](../../internal/data/openplatform/event_subscription_cursor.go#L89) | `encodeEventCursor` |
| [internal/data/openplatform/event_subscription_cursor.go:138](../../internal/data/openplatform/event_subscription_cursor.go#L138) | `decodeEventCursor` |
| [internal/data/planning/cross_project_plan_dependency_query.go:99](../../internal/data/planning/cross_project_plan_dependency_query.go#L99) | `encodeCrossProjectPlanDependencyPosition` |
| [internal/data/planning/work_time_entries.go:699](../../internal/data/planning/work_time_entries.go#L699) | `encodeWorkTimeEntryCursor` |
| [internal/data/planning/work_time_entries.go:707](../../internal/data/planning/work_time_entries.go#L707) | `decodeWorkTimeEntryCursor` |
| [internal/data/query/metrics/drilldown_sql.go:38](../../internal/data/query/metrics/drilldown_sql.go#L38) | `encodeMetricCursor` |
| [internal/data/query/metrics/drilldown_sql.go:43](../../internal/data/query/metrics/drilldown_sql.go#L43) | `decodeMetricOperationCursor` |
| [internal/data/query/panorama/view_operations.go:826](../../internal/data/query/panorama/view_operations.go#L826) | `encodePanoramaOperationCursor` |
| [internal/data/query/panorama/view_operations.go:833](../../internal/data/query/panorama/view_operations.go#L833) | `decodePanoramaOperationCursor` |
| [internal/data/query/panorama/view_query.go:1200](../../internal/data/query/panorama/view_query.go#L1200) | `encodePanoramaViewCursor` |
| [internal/data/query/panorama/view_query.go:1210](../../internal/data/query/panorama/view_query.go#L1210) | `encodePanoramaCursor` |
| [internal/data/query/panorama/view_query.go:1215](../../internal/data/query/panorama/view_query.go#L1215) | `decodePanoramaViewCursor` |
| [internal/data/query/panorama/workload_timeline.go:1053](../../internal/data/query/panorama/workload_timeline.go#L1053) | `encodePanoramaWorkloadTimelineCursor` |
| [internal/data/query/panorama/workload_timeline.go:1061](../../internal/data/query/panorama/workload_timeline.go#L1061) | `decodePanoramaWorkloadTimelineCursor` |
| [internal/data/query/search/types.go:138](../../internal/data/query/search/types.go#L138) | `decodeSearchPosition` |
| [internal/data/query/search/types.go:153](../../internal/data/query/search/types.go#L153) | `encodeSearchPosition` |
| [internal/data/query/views/tree.go:122](../../internal/data/query/views/tree.go#L122) | `encodeRecordQueryCursor` |
| [internal/data/query/views/tree.go:142](../../internal/data/query/views/tree.go#L142) | `decodeRecordQueryCursor` |
| [internal/data/query/views/tree.go:697](../../internal/data/query/views/tree.go#L697) | `encodeCursor` |
| [internal/data/query/workitem/changes.go:37](../../internal/data/query/workitem/changes.go#L37) | `encodeRecordChangeCursor` |
| [internal/data/query/workitem/changes.go:43](../../internal/data/query/workitem/changes.go#L43) | `decodeRecordChangeCursor` |
| [internal/data/query/workitem/cross_project.go:1022](../../internal/data/query/workitem/cross_project.go#L1022) | `encodeCrossProjectRecordCursor` |
| [internal/data/query/workitem/cross_project.go:1030](../../internal/data/query/workitem/cross_project.go#L1030) | `decodeCrossProjectRecordCursor` |
| [internal/data/query/workitem/history.go:99](../../internal/data/query/workitem/history.go#L99) | `decodeRecordHistoryQueryPosition` |
| [internal/data/query/workitem/presets.go:57](../../internal/data/query/workitem/presets.go#L57) | `encodeRecordPresetCursor` |
| [internal/data/query/workitem/query_sql.go:294](../../internal/data/query/workitem/query_sql.go#L294) | `encodeRecordQueryCursor` |
| [internal/data/query/workitem/query_sql.go:313](../../internal/data/query/workitem/query_sql.go#L313) | `decodeRecordQueryCursor` |
| [internal/data/query/workitem/sprints.go:82](../../internal/data/query/workitem/sprints.go#L82) | `encodeSprintListCursor` |
| [internal/data/review/issues.go:327](../../internal/data/review/issues.go#L327) | `decodeReviewIssueCursor` |
| [internal/data/workitem/link_filter.go:142](../../internal/data/workitem/link_filter.go#L142) | `encodeRecordCandidateCursor` |
| [internal/data/workitem/link_filter.go:151](../../internal/data/workitem/link_filter.go#L151) | `decodeRecordCandidateCursor` |
| [internal/data/workitem/link_query.go:233](../../internal/data/workitem/link_query.go#L233) | `encodeRecordLinkCursor` |
| [internal/data/workitem/link_query.go:239](../../internal/data/workitem/link_query.go#L239) | `decodeRecordLinkCursor` |
| [internal/data/workitem/related_view_read.go:280](../../internal/data/workitem/related_view_read.go#L280) | `decodeDetailRelatedPosition` |
| [internal/data/workitem/related_view_read.go:620](../../internal/data/workitem/related_view_read.go#L620) | `decodeRelatedViewOperationCursor` |
| [internal/data/workitem/service.go:393](../../internal/data/workitem/service.go#L393) | `decodeRecordHistoryPosition` |
