package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

// ProjectPolicy replaces the project's explicit write grants for one agent.
// A missing grant leaves read access and the underlying project role unchanged.
type ProjectPolicy struct {
	Revision    int64                  `json:"revision"`
	WriteGroups map[string][]string    `json:"writeGroups"`
	Edges       []workitemkit.ToolEdge `json:"edges"`
}

func policyAdmin(ctx context.Context, tx *sql.Tx, user authz.Subject, project, agent string, write bool) error {
	if user.Kind() != authz.Member || !validate.ConfigIdentifier(project) || !validate.ConfigIdentifier(agent) {
		return agentNotFound()
	}
	if _, err := authz.NewProjectContext(tx, user, user.TenantID(), project, "project.manage"); err != nil {
		return err
	}
	if write {
		t := runTarget{tenant: user.TenantID(), project: project}
		if err := t.lockMembers(ctx, tx, []string{user.MemberID(), agent}); err != nil {
			return err
		}
	}
	if _, err := authzread.RequireConfigAdmin(ctx, tx, user, project, write); err != nil {
		return err
	}
	var human bool
	err := tx.QueryRowContext(ctx, `SELECT kind='human' FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		user.TenantID(), user.MemberID()).Scan(&human)
	if err != nil {
		return err
	}
	if !human {
		return errs.Forbidden("project_admin_required", "仅人类项目管理员可管理智能体写权限")
	}
	return nil
}

// The direct grant stamp rotates even on a downgrade followed by restoration.
// Keep the old revision for optimistic concurrency but never expose stale grants
// as a template to save against a new membership.
func readProjectPolicy(ctx context.Context, tx *sql.Tx, tenant, project, agent string) (ProjectPolicy, string, string, error) {
	var p ProjectPolicy
	var stamp, role string
	var groups, edges []byte
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT m.node_intent_grant_stamp,m.role,COALESCE(p.revision,0),
		COALESCE(p.member_stamp=m.node_intent_grant_stamp,false),p.write_groups,p.edges
		FROM project_members m
		JOIN agents a ON (a.tenant_id,a.agent_id)=(m.tenant_id,m.member_id)
		LEFT JOIN agent_project_policies p ON (p.tenant_id,p.project_id,p.agent_id)=(m.tenant_id,m.project_id,m.member_id)
		WHERE (m.tenant_id,m.project_id,m.member_id)=($1,$2,$3)`, tenant, project, agent).
		Scan(&stamp, &role, &p.Revision, &current, &groups, &edges)
	if errors.Is(err, sql.ErrNoRows) {
		return p, "", "", agentNotFound()
	}
	if err != nil {
		return p, "", "", err
	}
	p.WriteGroups, p.Edges = map[string][]string{}, []workitemkit.ToolEdge{}
	if current {
		if err = json.Unmarshal(groups, &p.WriteGroups); err == nil {
			err = json.Unmarshal(edges, &p.Edges)
		}
	}
	return p, stamp, role, err
}

func (s *Service) ProjectPolicy(ctx context.Context, subject authz.Subject, project, agent string) (ProjectPolicy, error) {
	var out ProjectPolicy
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := policyAdmin(ctx, tx, subject, project, agent, false); err != nil {
			return err
		}
		var err error
		out, _, _, err = readProjectPolicy(ctx, tx, subject.TenantID(), project, agent)
		return err
	})
	return out, err
}

func (s *Service) SetProjectPolicy(ctx context.Context, cmd Command, project, agent string, in ProjectPolicy) (ProjectPolicy, error) {
	if !validate.ConfigIdentifier(cmd.RequestID) || configCredential.MatchString(cmd.RequestID) {
		return ProjectPolicy{}, errs.Invalid("invalid_request_id", "请求标识无效")
	}
	const op = "agent.project_policy"
	tenant, member := cmd.Subject.TenantID(), cmd.Subject.MemberID()
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// RequireConfigAdmin locks the project before we look up a receipt.
		if err := policyAdmin(ctx, tx, cmd.Subject, project, agent, true); err != nil {
			return err
		}
		old, stamp, _, err := readProjectPolicy(ctx, tx, tenant, project, agent)
		if err != nil {
			return err
		}
		request := struct {
			Policy ProjectPolicy
			Grant  string
		}{in, stamp}
		out, err := actionReceipt(ctx, tx, tenant, "member:"+member, sourceKey(project, agent), op, cmd.IdempotencyKey, request, func() (ActionResult, error) {
			if old.Revision != in.Revision {
				return ActionResult{}, revisionConflict()
			}
			if err := validateProjectPolicy(ctx, tx, tenant, project, in); err != nil {
				return ActionResult{}, err
			}
			groups, err := json.Marshal(in.WriteGroups)
			if err != nil {
				return ActionResult{}, err
			}
			edges, err := json.Marshal(in.Edges)
			if err != nil {
				return ActionResult{}, err
			}
			var result ActionResult
			err = tx.QueryRowContext(ctx, `INSERT INTO agent_project_policies
				(tenant_id,project_id,agent_id,revision,member_stamp,write_groups,edges)
				VALUES ($1,$2,$3,1,$4,$5,$6)
				ON CONFLICT (tenant_id,project_id,agent_id) DO UPDATE
				SET revision=agent_project_policies.revision+1, member_stamp=excluded.member_stamp,
					write_groups=excluded.write_groups, edges=excluded.edges
				RETURNING revision`, tenant, project, agent, stamp, groups, edges).Scan(&result.Revision)
			if err != nil {
				return ActionResult{}, err
			}
			auditID, err := id.NewString()
			if err != nil {
				return ActionResult{}, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO agent_audits(tenant_id,id,actor_id,operation,request_id,target)
				VALUES ($1,$2,$3,$4,$5,jsonb_build_object('projectId',$6::text,'agentId',$7::text,'revision',$8::bigint))`,
				tenant, auditID, member, op, cmd.RequestID, project, agent, result.Revision)
			return result, err
		})
		if err == nil {
			in.Revision = out.Revision
		}
		return err
	})
	if err != nil {
		return ProjectPolicy{}, err
	}
	return in, nil
}

func validateProjectPolicy(ctx context.Context, tx *sql.Tx, tenant, project string, p ProjectPolicy) error {
	invalid := errs.Invalid("invalid_agent_policy", "请检查写权限组和待审流转配置")
	if p.WriteGroups == nil || p.Edges == nil || len(p.Edges) > 64 {
		return invalid
	}
	for name, groups := range p.WriteGroups {
		if (name != "comment" && name != "fields" && name != "transition") || len(groups) == 0 || !validate.ValidDefinitionIDs(groups, 64) {
			return invalid
		}
		var count int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tenant_permission_groups g
			JOIN projects p ON (p.tenant_id,p.id)=(g.tenant_id,$2)
			WHERE g.tenant_id=$1 AND g.id=ANY($3::text[]) AND g.active
				AND (g.space_id IS NULL OR g.space_id=p.space_id)`, tenant, project, groups).Scan(&count)
		if err != nil {
			return err
		}
		if count != len(groups) {
			return invalid
		}
	}
	for i, edge := range p.Edges {
		if edge.FlowConfigRevision < 1 || edge.From == edge.To || slices.Contains(p.Edges[:i], edge) ||
			!validate.ConfigIdentifier(edge.TypeID) || (edge.FlowKey != "" && !validate.ConfigIdentifier(edge.FlowKey)) ||
			!validate.ConfigIdentifier(edge.From) || !validate.ConfigIdentifier(edge.To) {
			return invalid
		}
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT snapshot FROM project_record_flows
			WHERE (tenant_id,project_id,config_revision,type_id,flow_key)=($1,$2,$3,$4,$5)`,
			tenant, project, edge.FlowConfigRevision, edge.TypeID, edge.FlowKey).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid
		}
		if err != nil {
			return err
		}
		var flow workitemkit.RecordFlowSnapshot
		if err := json.Unmarshal(raw, &flow); err != nil {
			return err
		}
		if !workitemkit.ReviewEdge(flow, edge) {
			return invalid
		}
	}
	return nil
}

// Called only after the execution guard pins both identities, their direct
// project roles and the project. Policy updates take an exclusive project lock.
func authorizeToolWrite(ctx context.Context, tx *sql.Tx, subject authz.Subject, name string, hasForm bool) ([]workitemkit.ToolEdge, error) {
	denied := errs.Forbidden("agent_write_forbidden", "没有此智能体写操作所需的项目授权")
	if subject.Kind() != authz.AgentDelegated {
		return nil, denied
	}
	var required []string
	switch name {
	case "comment_add":
		required = []string{"comment"}
	case "record_patch":
		required = []string{"fields"}
	case "record_transition":
		required = []string{"transition"}
		if hasForm {
			required = append(required, "fields")
		}
	default:
		return nil, denied
	}
	tenant, project, agent := subject.TenantID(), subject.ProjectID(), subject.MemberID()
	p, _, role, err := readProjectPolicy(ctx, tx, tenant, project, agent)
	if errs.HasCode(err, "agent_not_found") {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	if role != "admin" && role != "editor" || name == "record_transition" && len(p.Edges) == 0 {
		return nil, denied
	}
	participant, err := authz.NewMemberSubject(tenant, agent)
	if err != nil {
		return nil, err
	}
	for _, group := range required {
		match, err := authzread.MatchesPermissionGroup(ctx, tx, participant, project, "", p.WriteGroups[group], true)
		if err != nil {
			return nil, err
		}
		if !match {
			return nil, denied
		}
	}
	return p.Edges, nil
}
