package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/viewskit"
)

// ViewsActor converts a legacy Principal into a viewskit.Actor preserving
// verified subject and installation bearer proofs.
func ViewsActor(principal Principal) viewskit.Actor {
	subject, _ := principal.AuthorizationSubject()
	bearer, _ := principal.InstallationBearer()
	return viewskit.Actor{
		Subject:   subject,
		Bearer:    bearer,
		RequestID: principal.RequestID,
	}
}

// PrincipalFromViewsActor converts a viewskit.Actor back into a legacy
// Principal for read-only collaborators inside the caller's transaction.
func PrincipalFromViewsActor(actor viewskit.Actor) Principal {
	if actor.IsApplication() {
		if principal, err := PrincipalFromInstallationBearer(actor.Bearer); err == nil {
			principal.RequestID = actor.RequestID
			return principal
		}
		return Principal{
			TenantID:       actor.TenantID(),
			MemberID:       actor.MemberID(),
			AppID:          actor.ApplicationID(),
			InstallationID: actor.InstallationID(),
			RequestID:      actor.RequestID,
		}
	}
	if actor.Kind() == authz.Member {
		return Principal{
			TenantID:  actor.TenantID(),
			MemberID:  actor.MemberID(),
			RequestID: actor.RequestID,
		}
	}
	return Principal{RequestID: actor.RequestID}
}

// AppendViewsProjectEventTx appends a project-scoped audit and outbox event
// inside the caller's write transaction.
func AppendViewsProjectEventTx(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	return appendEvent(ctx, tx, PrincipalFromViewsActor(actor), projectID, eventType,
		eventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
}

// CalculateMetricChartSnapshotTx resolves, authorizes, and calculates a metric
// chart snapshot inside the caller's RepeatableRead transaction without any
// SQL writes.
func CalculateMetricChartSnapshotTx(holidays RegionalHolidayReader) viewskit.SnapshotCalculatorFunc {
	return func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, input MetricChartSnapshotRefreshInput) (viewskit.SnapshotCalculation, error) {
		principal := PrincipalFromViewsActor(actor)
		chart, err := resolveMetricSnapshotChart(ctx, tx, holidays, principal, input.Chart, true)
		if err != nil {
			return viewskit.SnapshotCalculation{}, err
		}
		if chart.chart.Revision != input.ChartRevision {
			return viewskit.SnapshotCalculation{}, staleMetricChartRevision()
		}
		if chart.chart.UpdateMode != metricChartSnapshotMode {
			return viewskit.SnapshotCalculation{}, conflict("metric_chart_snapshot_mode_required", "请先将图表设置为快照模式")
		}
		if chart.sourceError != nil {
			return viewskit.SnapshotCalculation{}, chart.sourceError
		}
		plan, err := preparePublicMetricPlan(ctx, tx, chart.plan, true)
		if err != nil {
			return viewskit.SnapshotCalculation{}, err
		}
		metrics, proof, err := capturePublicMetricResult(ctx, tx, plan)
		if err != nil {
			return viewskit.SnapshotCalculation{}, err
		}
		display, err := configengine.NormalizeMetricChartDisplay(*chart.chart.Display, plan.input)
		if err != nil {
			return viewskit.SnapshotCalculation{}, err
		}
		if err := applyMetricChartDisplay(display, &metrics); err != nil {
			return viewskit.SnapshotCalculation{}, err
		}
		proof.ProjectIDs = validate.SliceOrEmpty(proof.ProjectIDs)
		proof.Fields = validate.SliceOrEmpty(proof.Fields)
		proof.Records = validate.SliceOrEmpty(proof.Records)
		proof.Nodes = validate.SliceOrEmpty(proof.Nodes)
		proofJSON, err := json.Marshal(proof)
		if err != nil {
			return viewskit.SnapshotCalculation{}, err
		}
		return viewskit.SnapshotCalculation{
			Scope:         chart.scope,
			ChartRevision: chart.chart.Revision,
			SourceScope:   chart.sourceScope,
			QueryScope:    chart.queryScope,
			Result:        MetricChartSnapshotResult{Buckets: metrics.Buckets, Pivot: metrics.Pivot, Display: display},
			ProofJSON:     proofJSON,
		}, nil
	}
}

// ViewsCollaborators bundles the transaction-bound collaborators supplied by
// legacy store read/definition/metrics packages for the L3 views domain.
func ViewsCollaborators(holidays RegionalHolidayReader) viewskit.Collaborators {
	return viewskit.Collaborators{
		ProjectEvents:       viewskit.ProjectEventWriterFunc(AppendViewsProjectEventTx),
		SnapshotCalculator:  CalculateMetricChartSnapshotTx(holidays),
		ProjectViews:        viewsProjectViewCollaborators(),
		PanoramaViews:       viewsPanoramaViewCollaborators(),
		Metrics:             viewsMetricsCollaborators(),
		RelatedViewSettings: viewsRelatedViewSettingsCollaborators(),
	}
}

func viewsProjectViewCollaborators() viewskit.ProjectViewCollaborators {
	return viewskit.ProjectViewCollaborators{
		NormalizeView:       normalizeView,
		NormalizeStoredView: normalizeStoredProjectView,
		PrepareCreate: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, role string, input ViewInput, view *SavedView) (string, error) {
			principal := PrincipalFromViewsActor(actor)
			catalog, err := readViewCatalog(ctx, tx, principal.TenantID, projectID, []SavedView{*view})
			if err != nil {
				return "", err
			}
			viewAccess := newRecordAccess(tx, principal, projectID)
			viewAccess.writing = true
			projection := newProjectViewSettingsProjection(viewAccess, catalog, role)
			if err := projection.validateTreeSelection(ctx, view.ViewInput); err != nil {
				return "", err
			}
			if err := projection.validateSubmittedFields(ctx, view.ViewInput); err != nil {
				return "", err
			}
			if err := catalog.Validate(view.ViewInput); err != nil {
				return "", err
			}
			view.TreeBinding, err = configengine.BindProjectTreeView(catalog.Definition, view.ViewInput)
			if err != nil {
				return "", err
			}
			if err := projection.validateSubmittedScheduleColumns(ctx, input, input.Schedule, view.TreeBinding); err != nil {
				return "", err
			}
			data, err := configengine.MarshalProjectViewSettings(input, view.TreeBinding)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
		PrepareUpdate: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, role string, item SavedView, edit ProjectViewEditInput) (viewskit.ProjectViewUpdatePlan, error) {
			principal := PrincipalFromViewsActor(actor)
			input := edit.ViewInput
			fullCriteria := role == "admin" || (item.Visibility == "private" && edit.ReplaceCriteria)
			candidate := item
			candidate.ViewInput = input
			catalog, err := readViewCatalog(ctx, tx, principal.TenantID, projectID, []SavedView{item, candidate})
			if err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			viewAccess := newRecordAccess(tx, principal, projectID)
			viewAccess.writing = true
			projection := newProjectViewSettingsProjection(viewAccess, catalog, role)
			visible := item
			if err := projection.metadata(ctx, &visible); err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			if visible.SettingsRevision != edit.Revision {
				return viewskit.ProjectViewUpdatePlan{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
			}
			if item.TypeID != input.TypeID {
				scope := configScope{tx: tx, tenant: principal.TenantID, project: projectID}
				if err := scope.requireViewUnbound(ctx, item.ID); err != nil {
					return viewskit.ProjectViewUpdatePlan{}, err
				}
			}
			if edit.ReplaceCriteria {
				if err := projection.validateTreeSelection(ctx, input); err != nil {
					return viewskit.ProjectViewUpdatePlan{}, err
				}
			}
			if err := projection.validateSubmittedFields(ctx, input); err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			if item.CriteriaAudience == projectViewCriteriaAdmins && !edit.ReplaceCriteria {
				input.Search, input.StatusID, input.AssigneeID = item.Search, item.StatusID, item.AssigneeID
				input.BusinessLineFilter, input.Descending = item.BusinessLineFilter, item.Descending
				if fullCriteria {
					input.Filter, input.FormulaSort, input.GroupFieldID = item.Filter, item.FormulaSort, item.GroupFieldID
				}
			}
			candidate.TreeBinding, err = projection.prepareTreeViewUpdate(ctx, item, visible, &input, edit.ReplaceCriteria)
			if err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			submittedSchedule := input.Schedule
			if err := projection.validateSubmittedScheduleColumns(ctx, input, submittedSchedule, candidate.TreeBinding); err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			if err := projection.prepareScheduleUpdate(ctx, item, visible, &input, edit.ReplaceCriteria); err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			validation := input
			if !fullCriteria {
				fields, err := projection.readableFields(ctx, item.TypeID)
				if err != nil {
					return viewskit.ProjectViewUpdatePlan{}, err
				}
				input, err = mergeScopedProjectViewSettings(item.ViewInput, visible.ViewInput, input, fields)
				if err != nil {
					return viewskit.ProjectViewUpdatePlan{}, err
				}
				validation.Filter, validation.FormulaSort, validation.GroupFieldID = nil, nil, ""
				validation.Schedule = submittedSchedule
				if validation.Tree != nil {
					settings := *validation.Tree
					settings.Levels = nil
					validation.Tree = &settings
				}
			}
			validationView := candidate
			validationView.ViewInput = validation
			if err := catalog.ValidateSaved(validationView); err != nil && (edit.ReplaceCriteria || !configengine.IsStaleProjectTreeView(err)) {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			input.Revision = item.Revision
			if item.TreeBinding == candidate.TreeBinding && reflect.DeepEqual(item.ViewInput, input) {
				if err := projectViewMembershipMetadata(ctx, projection.access, &visible); err != nil {
					return viewskit.ProjectViewUpdatePlan{}, err
				}
				return viewskit.ProjectViewUpdatePlan{Visible: visible, Unchanged: true}, nil
			}
			candidate.ViewInput = input
			input.Revision = 0
			data, err := configengine.MarshalProjectViewSettings(input, candidate.TreeBinding)
			if err != nil {
				return viewskit.ProjectViewUpdatePlan{}, err
			}
			return viewskit.ProjectViewUpdatePlan{Candidate: candidate, SettingsJSON: string(data)}, nil
		},
		ProjectCommandMetadata: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, role string, view *SavedView) error {
			principal := PrincipalFromViewsActor(actor)
			catalog, err := readViewCatalog(ctx, tx, principal.TenantID, projectID, []SavedView{*view})
			if err != nil {
				return err
			}
			access := newRecordAccess(tx, principal, projectID)
			access.admin, access.writing = role == "admin", true
			return newProjectViewSettingsProjection(access, catalog, role).commandMetadata(ctx, view)
		},
		CheckMembershipRevision: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, role string, view SavedView, expected ProjectViewMembershipRevision) error {
			principal := PrincipalFromViewsActor(actor)
			catalog, err := readViewCatalog(ctx, tx, principal.TenantID, projectID, []SavedView{view})
			if err != nil {
				return err
			}
			access := newRecordAccess(tx, principal, projectID)
			access.admin, access.writing = role == "admin", true
			projection := newProjectViewSettingsProjection(access, catalog, role)
			visible := view
			if err := projection.metadata(ctx, &visible); err != nil {
				return err
			}
			revision, err := projectViewMembershipRevision(ctx, access, visible)
			if err != nil {
				return err
			}
			if revision != expected {
				return conflict("stale_view_revision", "视图已更改，请刷新后重试")
			}
			return nil
		},
		CheckFixedViewRecords: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, typeID, role string, ids []string, activeOnly bool) error {
			return checkFixedViewRecords(ctx, tx, PrincipalFromViewsActor(actor), projectID, typeID, role, ids, activeOnly)
		},
		AuthorizeCompleteWrite: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID string) error {
			principal := PrincipalFromViewsActor(actor)
			denied := fixedViewAddAuthorityRequired()
			if err := requireCompleteProjectTenantAdmin(ctx, tx, principal, true, denied); err != nil {
				return err
			}
			_, err := requireCompleteProjectAdmin(ctx, tx, principal, projectID, true, denied)
			return err
		},
		ValidateSharedRestore: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID string, view SavedView) error {
			principal := PrincipalFromViewsActor(actor)
			catalog, err := readViewCatalog(ctx, tx, principal.TenantID, projectID, []SavedView{view})
			if err != nil {
				return err
			}
			if err := catalog.ValidateCriteriaAudience(view.ViewInput); err != nil {
				return err
			}
			if view.Mode == projectViewModeTree {
				if tree, err := configengine.ResolveProjectTreeView(catalog.Definition, view); err == nil {
					if err := catalog.ValidateTreeCriteriaAudience(tree, view.ViewInput); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
}

func viewsPanoramaViewCollaborators() viewskit.PanoramaViewCollaborators {
	return viewskit.PanoramaViewCollaborators{
		NormalizeCreate: func(input PanoramaViewInput) (PanoramaViewInput, error) {
			if err := normalizePanoramaViewScope(&input); err != nil {
				return PanoramaViewInput{}, err
			}
			return normalizePanoramaView(input)
		},
		NormalizeEdit:            normalizePanoramaViewEdit,
		NormalizeWorkloadDefault: normalizePanoramaWorkloadViewDefaults,
		ProjectDetail: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, view PanoramaView) (PanoramaView, error) {
			return projectPanoramaViewDetail(ctx, tx, PrincipalFromViewsActor(actor), view)
		},
		Summarize: summarizePanoramaView,
		LockWorkloadDefaultTeams: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, spaceID string, defaults *PanoramaWorkloadTimelineDefaults) (bool, error) {
			return lockPanoramaWorkloadDefaultTeams(ctx, tx, PrincipalFromViewsActor(actor), spaceID, defaults)
		},
		LockProjectsForWrite: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, before, after []PanoramaViewSource) error {
			return lockPanoramaProjectsForWrite(ctx, tx, PrincipalFromViewsActor(actor), before, after)
		},
		LockSourceGroupsForWrite: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, before, after []PanoramaViewSource) error {
			return lockPanoramaSourceGroupsForWrite(ctx, tx, PrincipalFromViewsActor(actor), before, after)
		},
		VisibleSourcesBeforeLock: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, view PanoramaView) ([]PanoramaViewSource, error) {
			scope, err := loadPanoramaSettingsVisibility(ctx, tx, PrincipalFromViewsActor(actor), view.Sources)
			if err != nil {
				return nil, err
			}
			return scope.viewProjection(view).Sources, nil
		},
		ValidateSourcesForWrite: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, input PanoramaViewInput) (map[string]string, error) {
			return validatePanoramaSourcesForWrite(ctx, tx, PrincipalFromViewsActor(actor), input)
		},
		ApplySourceAndColumnEdit: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, stored, visible PanoramaView, edit PanoramaViewEditInput) (PanoramaView, error) {
			return applyPanoramaSourceAndColumnEdit(ctx, tx, PrincipalFromViewsActor(actor), stored, visible, edit)
		},
		ReadableWorkloadDefaults: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, view PanoramaView) (bool, error) {
			return panoramaReadableWorkloadDefaults(ctx, tx, PrincipalFromViewsActor(actor), view)
		},
		CheckViewRecords: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, sources []PanoramaViewSource, roles map[string]string, refs []PanoramaViewRecordRef, activeOnly bool) error {
			return checkPanoramaViewRecords(ctx, tx, PrincipalFromViewsActor(actor), sources, roles, refs, activeOnly)
		},
	}
}

func viewsMetricsCollaborators() viewskit.MetricsCollaborators {
	return viewskit.MetricsCollaborators{
		AuthorizeInstallation: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, scope string, lock bool) error {
			return appInstallationAccess(ctx, tx, PrincipalFromViewsActor(actor), scope, lock)
		},
		AuthorizeInstallationProject: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, scope string, lock bool) (int64, error) {
			return applicationProjectRevision(ctx, tx, PrincipalFromViewsActor(actor), projectID, scope, lock)
		},
		NormalizeMetricChart:      normalizeMetricChart,
		NormalizeMetricQuery:      normalizePanoramaMetricQuery,
		NormalizeBoardChartSource: normalizeMetricBoardChartSource,
		ProjectPanoramaChart: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, view PanoramaView, chart *MetricChart, skipUnavailableApp bool) (bool, error) {
			principal := PrincipalFromViewsActor(actor)
			effective, err := panoramaSavedMetricReadScope(ctx, tx, principal, view, *chart)
			if err != nil {
				if skipUnavailableApp && principal.IsApplication() && panoramaSourceUnavailable(err) {
					return true, nil
				}
				return false, err
			}
			sources, err := loadPanoramaMetricReadSources(ctx, tx, principal, effective, false)
			if err != nil {
				if skipUnavailableApp && principal.IsApplication() && panoramaSourceUnavailable(err) {
					return true, nil
				}
				return false, err
			}
			if err := projectPanoramaMetricChart(ctx, tx, principal, effective, sources, chart); err != nil {
				return false, err
			}
			return false, nil
		},
		CapturePanoramaPublication: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, view PanoramaView) (*viewskit.PanoramaMetricSourcePublication, error) {
			return capturePanoramaMetricPublication(ctx, tx, PrincipalFromViewsActor(actor), view)
		},
		ValidatePanoramaMetricQuery: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, view PanoramaView, query PanoramaMetricQueryInput) error {
			return validatePanoramaMetricQuery(ctx, tx, PrincipalFromViewsActor(actor), view, query)
		},
		ProjectProjectViewChart: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID string, view SavedView, chart *MetricChart) error {
			return projectViewMetricChartMetadata(ctx, tx, PrincipalFromViewsActor(actor), projectID, view, chart)
		},
		ValidateProjectViewMetricQuery: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID string, view SavedView, query PanoramaMetricQueryInput) error {
			return validateProjectViewMetricQuery(ctx, tx, PrincipalFromViewsActor(actor), projectID, view, query)
		},
		ProjectMetricBoardChart: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, board MetricBoard, chart MetricChart) (MetricBoardChart, error) {
			return projectMetricBoardChart(ctx, tx, PrincipalFromViewsActor(actor), board, chart)
		},
		LockMetricBoardChartSourceProjects: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, board MetricBoard, source MetricBoardChartSource) (*viewskit.PanoramaMetricSourcePublication, error) {
			return lockMetricBoardChartSourceProjects(ctx, tx, PrincipalFromViewsActor(actor), board, source)
		},
		ValidateMetricBoardChartPlan: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, board MetricBoard, source MetricBoardChartSource, publication *viewskit.PanoramaMetricSourcePublication, query PanoramaMetricQueryInput) error {
			_, err := prepareMetricBoardChartPlan(ctx, tx, nil, PrincipalFromViewsActor(actor), board, source, publication, true, query, false)
			return err
		},
	}
}

func viewsRelatedViewSettingsCollaborators() viewskit.RelatedViewSettingsCollaborators {
	return viewskit.RelatedViewSettingsCollaborators{
		NormalizeOperations: func(operations RecordRelatedViewOperations) (RecordRelatedViewOperations, error) {
			return normalizeRecordRelatedViewOperations(RecordRelatedViewQuery{
				Filter:        operations.Filter,
				SortColumnID:  operations.SortColumnID,
				SortDirection: operations.SortDirection,
				GroupColumnID: operations.GroupColumnID,
			})
		},
		AuthorizeRead: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, recordID, viewID string) (viewskit.RelatedViewSettingsContext, error) {
			principal := PrincipalFromViewsActor(actor)
			anchor, err := readCrossSpaceLinkAnchorAccess(ctx, tx, principal, projectID, recordID)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			view, err := findConfiguredDetailLinkView(ctx, anchor.access, anchor.ID, anchor.configRevision, viewID)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			canEdit, err := recordRelatedViewSettingsEditAllowed(ctx, anchor, view)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			return viewskit.RelatedViewSettingsContext{
				ViewID:                 view.definition.ID,
				FormID:                 view.formID,
				ConfigRevision:         anchor.configRevision,
				HasCollaboratorsPolicy: view.definition.Collaborators != nil,
				CanEdit:                canEdit,
				ValidateOperations: func(ctx context.Context, operations RecordRelatedViewOperations) error {
					return validateRecordRelatedViewSettingsOperations(ctx, anchor, view, operations)
				},
			}, nil
		},
		AuthorizeWrite: func(ctx context.Context, tx *sql.Tx, actor viewskit.Actor, projectID, recordID, viewID string, expectedConfigRevision int64, expectedFormID string) (viewskit.RelatedViewSettingsContext, error) {
			principal := PrincipalFromViewsActor(actor)
			_, revision, role, err := projectRoleAccess(ctx, tx, principal, projectID, true)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			access := recordAccess{tx: tx, actor: principal, projectID: projectID, admin: role == "admin", writing: true}
			if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			if expectedConfigRevision != revision {
				return viewskit.RelatedViewSettingsContext{}, conflict("stale_config_revision", "项目配置已更新，请重新打开关联视图")
			}
			record, err := loadCrossSpaceLinkRecord(ctx, tx, principal.TenantID, projectID, recordID)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			anchor := crossSpaceLinkReadAnchor{crossSpaceLinkRecord: record, access: access, configRevision: revision}
			view, err := findConfiguredDetailLinkView(ctx, access, recordID, revision, viewID)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			if view.formID != expectedFormID {
				return viewskit.RelatedViewSettingsContext{}, staleRecordRelatedViewSettings()
			}
			allowed, err := recordRelatedViewSettingsEditAllowed(ctx, anchor, view)
			if err != nil {
				return viewskit.RelatedViewSettingsContext{}, err
			}
			if !allowed {
				return viewskit.RelatedViewSettingsContext{}, &Error{Code: "related_view_settings_forbidden", Message: "当前成员无权修改此关联视图的设置", Status: 403}
			}
			return viewskit.RelatedViewSettingsContext{
				ViewID:                 view.definition.ID,
				FormID:                 view.formID,
				ConfigRevision:         revision,
				HasCollaboratorsPolicy: view.definition.Collaborators != nil,
				CanEdit:                true,
				ValidateOperations: func(ctx context.Context, operations RecordRelatedViewOperations) error {
					return validateRecordRelatedViewSettingsOperations(ctx, anchor, view, operations)
				},
			}, nil
		},
	}
}
