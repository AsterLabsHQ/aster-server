package planning

import (
	"context"
	"database/sql"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

// RecordPlanDraftPublication holds the locked draft and evaluated proposal.
type RecordPlanDraftPublication struct {
	access   recordPlanDraftAccess
	state    recordPlanDraftState
	snapshot recordPlanScheduleSnapshot
	proposal recordPlanDraftProposal
	applied  recordPlanScheduleWriteResult
}

func (s *Service) LockPlanDraftPublication(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, recordID string,
	revision planningbiz.RecordPlanDraftRevision,
) (context.Context, *RecordPlanDraftPublication, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	ctx, draft, state, err := s.loadRecordPlanDraftWrite(ctx, tx, actor, projectID, recordID, revision, publishPlanDraft)
	if err != nil {
		return ctx, nil, err
	}
	if err := lockScheduleHolidayRegion(ctx, tx, actor.TenantID()); err != nil {
		return ctx, nil, err
	}
	return ctx, &RecordPlanDraftPublication{access: draft, state: state}, nil
}

func (p *RecordPlanDraftPublication) VerifyPreview(ctx context.Context, direction, hash string) error {
	if len(p.state.head.cells) == 0 {
		return planningbiz.InvalidRecordPlanDraft()
	}
	var err error
	p.snapshot, err = p.access.snapshot(ctx, p.state.head, direction)
	if err != nil {
		return err
	}
	p.proposal, err = p.access.preview(ctx, p.snapshot, p.state.head, direction, hash)
	return err
}

func (p *RecordPlanDraftPublication) Apply(ctx context.Context) error {
	var err error
	p.applied, err = applyRecordPlanSchedule(ctx, p.access.access, p.access.configRevision, p.snapshot, p.proposal.items)
	return err
}

func (p *RecordPlanDraftPublication) PublishDetails(ctx context.Context) (planningbiz.RecordPlanDraftPublishResult, error) {
	head := p.state.head
	if err := p.access.publishDetails(ctx, p.snapshot, head.edits(), p.proposal, &p.applied); err != nil {
		return planningbiz.RecordPlanDraftPublishResult{}, err
	}
	if err := p.access.persistDraftCells(ctx, head.revision, nil, nil, nil); err != nil {
		return planningbiz.RecordPlanDraftPublishResult{}, err
	}
	revision, err := p.access.visibleRevision(nil, p.state.scope.pin)
	return planningbiz.RecordPlanDraftPublishResult{
		Revision:                      revision,
		RecordPlanScheduleApplyResult: p.applied.RecordPlanScheduleApplyResult,
	}, err
}

func (p *RecordPlanDraftPublication) CreateBaseline(ctx context.Context, input planningbiz.CreateRecordPlanBaselineInput) (*planningbiz.RecordPlanBaselineSummary, error) {
	access := p.access.access
	root, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, p.access.root.ID)
	if err != nil {
		return nil, err
	}
	summary, err := createRecordPlanBaselineInTx(ctx, access, p.access.configRevision, root, input)
	if err != nil {
		return nil, err
	}
	return &summary, nil
}

func (p *RecordPlanDraftPublication) AppendEvent(ctx context.Context, result planningbiz.RecordPlanDraftPublishResult) error {
	return p.access.access.appendEvent(ctx, planningmodel.RecordPlanDraftPublishedEvent, "work_item_plan", p.access.root.ID, p.state.head.revision+1, map[string]any{
		"draftRevision": p.state.head.revision, "planRevision": result.PlanRevision, "recordRevision": result.RecordRevision, "changedCount": result.ChangedCount,
	})
}

// CrossProjectSchedule holds a plan request and the locked inputs to its evaluation.
type CrossProjectSchedule struct {
	service  *Service
	request  planningbiz.CrossProjectPlanScheduleInput
	projects []string

	tx        *sql.Tx
	actor     planningbiz.Actor
	revisions map[string]int64
	locked    scheduleRecordLocks
	snapshot  crossProjectPlanScheduleSnapshot
	changes   []crossProjectPlanScheduleAppliedPlan
}

func (s *Service) PrepareCrossProjectSchedule(input planningbiz.ApplyCrossProjectPlanScheduleInput) (*CrossProjectSchedule, error) {
	request, projects, err := normalizeCrossProjectPlanScheduleInput(input.CrossProjectPlanScheduleInput)
	if err != nil {
		return nil, err
	}
	if !planningbiz.ValidSchedulePreviewHash(input.PreviewHash) {
		return nil, planningbiz.Invalid("invalid_cross_project_plan_schedule_preview", "须提供有效的跨项目排期预览标识")
	}
	return &CrossProjectSchedule{service: s, request: request, projects: projects}, nil
}

func (p *CrossProjectSchedule) Lock(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor) (context.Context, error) {
	p.tx, p.actor = tx, actor
	ctx = planningtx.WithWriter(ctx, p.service.Writer())
	txCtx, err := authorizeScheduleTopology(ctx, tx, actor, true)
	if err != nil {
		return txCtx, err
	}
	p.revisions, err = completeScheduleProjectRevisions(txCtx, tx, actor, p.projects, scheduleProjectShared)
	if err != nil {
		return txCtx, err
	}
	if err := lockScheduleGraphForApply(txCtx, tx, actor.TenantID(), p.projects...); err != nil {
		return txCtx, err
	}
	p.locked, err = lockScheduleRecordClosure(txCtx, tx, actor, p.request.Plans)
	return txCtx, err
}

func (p *CrossProjectSchedule) VerifyPreview(ctx context.Context, hash string) error {
	var err error
	p.snapshot, err = p.service.loadCrossProjectPlanScheduleSnapshot(ctx, p.tx, p.actor, p.revisions, p.request.Plans, true)
	if err != nil {
		return err
	}
	if err := p.snapshot.requirePlanPublication(ctx); err != nil {
		return err
	}
	if err := p.snapshot.loadRequestedChangeContainment(ctx, p.request); err != nil {
		return err
	}
	currentHash, err := p.snapshot.previewHash(p.request)
	if err != nil {
		return err
	}
	if !p.locked.coversCrossProject(p.snapshot) || currentHash != hash {
		return conflict("stale_cross_project_plan_schedule_preview", "跨项目排期预览已失效，请重新预览后再提交")
	}
	return nil
}

func (p *CrossProjectSchedule) Apply(ctx context.Context) (planningbiz.CrossProjectPlanScheduleApplyResult, error) {
	if err := p.snapshot.plan(ctx, p.request); err != nil {
		return planningbiz.CrossProjectPlanScheduleApplyResult{}, err
	}
	if err := p.snapshot.validateMilestoneTaskDates(ctx); err != nil {
		return planningbiz.CrossProjectPlanScheduleApplyResult{}, err
	}
	result, changes, err := p.snapshot.apply(ctx)
	p.changes = changes
	return result, err
}

func (p *CrossProjectSchedule) SaveReceipt(ctx context.Context) (string, error) {
	postApply, err := p.service.loadCrossProjectPlanScheduleSnapshot(ctx, p.tx, p.actor, p.revisions, p.request.Plans, true)
	if err != nil {
		return "", err
	}
	if !p.locked.coversCrossProject(postApply) {
		return "", conflict("stale_cross_project_plan_schedule_preview", "跨项目排期预览已失效，请重新预览后再提交")
	}
	if scope := p.snapshot.changeContainment; scope != nil {
		if err := postApply.loadChangeContainment(ctx, scope.Origin, scope.Direction); err != nil {
			return "", err
		}
	}
	return saveCrossProjectPlanScheduleApplication(ctx, p.tx, p.actor, p.request.Plans[0].ProjectID, postApply, p.changes)
}

var _ planningbiz.Repo = (*Service)(nil)

func (s *Service) WithDraftPublication(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, revision planningbiz.RecordPlanDraftRevision, run func(context.Context, planningbiz.DraftPublication) error) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		ctx, draft, err := s.LockPlanDraftPublication(ctx, tx, actor, projectID, recordID, revision)
		if err != nil {
			return err
		}
		return run(ctx, draft)
	})
}

func (s *Service) WithCrossProjectSchedule(ctx context.Context, actor planningbiz.Actor, input planningbiz.ApplyCrossProjectPlanScheduleInput, run func(context.Context, planningbiz.ScheduleApplication) error) error {
	schedule, err := s.PrepareCrossProjectSchedule(input)
	if err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		ctx, err := schedule.Lock(ctx, tx, actor)
		if err != nil {
			return err
		}
		return run(ctx, schedule)
	})
}
