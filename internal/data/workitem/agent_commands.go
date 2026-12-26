package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"maps"
	"slices"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// agentParties are the two members whose permissions limit a running agent.
// The agent is the author. The human is the member who started the run.
type agentParties struct {
	agent, human workitembiz.Actor
	projectID    string
	recordID     string
	runID        string
}

func newAgentParties(run workitembiz.AgentRun, scope agentbiz.RunScope) (agentParties, error) {
	subject := scope.Subject
	agent, err := authz.NewMemberSubject(subject.TenantID(), subject.MemberID())
	if err != nil {
		return agentParties{}, err
	}
	human, err := authz.NewMemberSubject(subject.TenantID(), subject.RepresentedMemberID())
	if err != nil {
		return agentParties{}, err
	}
	return agentParties{
		agent: workitembiz.Actor{Subject: agent, RequestID: run.RequestID},
		human: workitembiz.Actor{Subject: human, RequestID: run.RequestID},

		projectID: subject.ProjectID(), recordID: scope.RecordID, runID: subject.RunID(),
	}, nil
}

// lock takes the locks of an ordinary work item command for both members, in
// its order. It returns the project configuration revision.
func (p agentParties) lock(ctx context.Context, tx *sql.Tx, sharedProjectLock bool) (int64, error) {
	tenantID := p.human.TenantID()
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		return 0, err
	}
	if err := authzread.ShareMemberIdentities(ctx, tx, tenantID, p.agent.MemberID(), p.human.MemberID()); err != nil {
		return 0, err
	}
	readOnly := forbidden("project_read_only", "智能体或发起人没有项目写权限")
	var revision int64
	var role string
	var err error
	if sharedProjectLock {
		revision, role, err = authzread.ShareProjectRoleAccess(ctx, tx, p.human.Subject, p.projectID)
	} else {
		revision, role, err = authzread.ProjectRoleAccess(ctx, tx, p.human.Subject, p.projectID, true)
	}
	if err != nil {
		return 0, err
	}
	if role == "viewer" {
		return 0, readOnly
	}
	// The members' own commands reject an agent. Here the run is its authority.
	if _, role, err = authzread.ShareProjectParticipantRoleAccess(ctx, tx, p.agent.Subject, p.projectID); err != nil {
		return 0, err
	}
	if role == "viewer" {
		return 0, readOnly
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := loadRecordWriteAccess(ctx, tx, p.human, p.projectID)
	if err != nil {
		return 0, err
	}
	return revision, access.lockOrdinaryRecordWrite(ctx, p.recordID)
}

// runAgentCommand admits one change of the work item that the run is about.
func (s *Service) runAgentCommand(ctx context.Context, run workitembiz.AgentRun, tool string, sharedProjectLock bool,
	apply func(tx *sql.Tx, parties agentParties, configRevision int64) (*agentbiz.ToolEvidence, error),
) error {
	if s.agentRuns == nil {
		return errors.New("agent runs are not configured")
	}
	var parties agentParties
	var revision int64
	return s.agentRuns.WithRun(ctx, agenttx.RunCommand{
		Subject: run.Subject, Token: run.Token, Tool: tool,
		Lock: func(tx *sql.Tx, scope agentbiz.RunScope) error {
			var err error
			if parties, err = newAgentParties(run, scope); err != nil {
				return err
			}
			revision, err = parties.lock(ctx, tx, sharedProjectLock)
			return err
		},
		Apply: func(tx *sql.Tx, _ agentbiz.RunScope) (*agentbiz.ToolEvidence, error) {
			return apply(tx, parties, revision)
		},
	})
}

// CommentAsAgent adds a comment to the work item of the run. It cannot mention
// anybody, so that one agent does not start another.
func (s *Service) CommentAsAgent(ctx context.Context, run workitembiz.AgentRun, body, idempotencyKey string) (workitembiz.RecordComment, error) {
	body, err := workitemmodel.NormalizeRecordCommentBody(body)
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	if err := workitemmodel.ValidateIdempotencyKey(idempotencyKey); err != nil {
		return workitembiz.RecordComment{}, err
	}
	var result workitembiz.RecordComment
	err = s.runAgentCommand(ctx, run, agentbiz.ToolAddComment, true, func(tx *sql.Tx, p agentParties, _ int64) (*agentbiz.ToolEvidence, error) {
		if _, err := loadRecordCommentWriteAccess(ctx, tx, p.human, p.projectID, p.recordID); err != nil {
			return nil, err
		}
		access, err := loadRecordCommentWriteAccess(ctx, tx, p.agent, p.projectID, p.recordID)
		if err != nil {
			return nil, err
		}
		// Every attempt of the run shares its keys. Another run cannot meet them.
		key := sha256.Sum256([]byte(idempotencyKey))
		receipt := newIdempotencyReceiptScope(p.agent, p.projectID, createRecordCommentOperation, "run-"+p.runID+"-"+hex.EncodeToString(key[:]))
		receipt.recordID = p.recordID
		var created bool
		input := workitembiz.CreateRecordCommentInput{Body: body}
		result, created, err = s.insertRecordComment(ctx, access, p.recordID, input, receipt, sha256.Sum256([]byte(p.recordID+"\x00"+body)))
		if err != nil || !created {
			return nil, err
		}
		return &agentbiz.ToolEvidence{Tool: agentbiz.ToolAddComment, Summary: "添加了一条评论", CommentID: result.ID}, nil
	})
	if err != nil {
		return workitembiz.RecordComment{}, err
	}
	return result, nil
}

// UpdateAsAgent changes the title and ordinary fields. The command first runs
// as the human without writing, then as the agent: both must be allowed to
// make this exact change and to see its result.
func (s *Service) UpdateAsAgent(ctx context.Context, run workitembiz.AgentRun, input workitembiz.AgentUpdateInput) (workitembiz.WorkItemRevision, error) {
	if !input.Revision.Valid() || (input.Title == nil && len(input.Values) == 0) {
		return "", invalid("invalid_update", "提交有效修订号和至少一项变更")
	}
	var result workitembiz.WorkItemRevision
	write := func(shared bool) error {
		return s.runAgentCommand(ctx, run, agentbiz.ToolPatchRecord, shared, func(tx *sql.Tx, p agentParties, configRevision int64) (*agentbiz.ToolEvidence, error) {
			human, err := loadRecordWriteAccess(ctx, tx, p.human, p.projectID)
			if err != nil {
				return nil, err
			}
			before, err := human.fullRecord(ctx, p.recordID)
			if err != nil {
				return nil, err
			}
			if err := human.requireAgentFields(ctx, before, configRevision, slices.Sorted(maps.Keys(input.Values))); err != nil {
				return nil, err
			}
			update := recordUpdate{UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{Title: input.Title, Values: input.Values, Revision: before.Revision}, sharedProjectLock: shared}
			if _, err := s.updateRecordInTransaction(ctx, human, configRevision, p.recordID, update, true); err != nil {
				return nil, err
			}
			agent, err := loadRecordWriteAccess(ctx, tx, p.agent, p.projectID)
			if err != nil {
				return nil, err
			}
			update.workItemRevision = input.Revision
			after, err := s.updateRecordInTransaction(ctx, agent, configRevision, p.recordID, update, false)
			if err != nil {
				return nil, err
			}
			if err := human.requireVisible(ctx, p.recordID); err != nil {
				return nil, err
			}
			if result, err = agent.workItemRevision(ctx, p.recordID, authzsql.NotDeleted); err != nil {
				return nil, err
			}
			if after.Revision == before.Revision {
				return nil, nil
			}
			evidence := &agentbiz.ToolEvidence{Tool: agentbiz.ToolPatchRecord, Summary: "修改了工作项的字段", FieldIDs: slices.Sorted(maps.Keys(input.Values))}
			if len(input.Values) == 0 {
				evidence.Summary = "修改了工作项的标题"
			}
			return evidence, nil
		})
	}
	err := write(true)
	if errors.Is(err, errFieldsRequireExclusiveProject) {
		err = write(false)
	}
	if err != nil {
		return "", err
	}
	return result, nil
}

// requireAgentFields rejects files. An upload belongs to the member who made it.
func (access recordAccess) requireAgentFields(ctx context.Context, record workitembiz.Record, configRevision int64, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, configRevision)
	if err != nil {
		return err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return err
	}
	fields := projectTypeFields(definition, kind)
	for _, id := range ids {
		if fields[id].Kind == attachmentFieldKind {
			return atFields(invalid("agent_field_unsupported", "智能体不能修改附件字段"), id)
		}
	}
	return nil
}
