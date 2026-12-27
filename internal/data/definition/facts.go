package definition

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// EventTypeTx supplies the definition facts for one endpoint. Only requested
// fields are loaded. The business rule decides whether each one is public.
func EventTypeTx(ctx context.Context, tx *sql.Tx, tenant, project, kind string, ids []string) (event.TypeFacts, string, error) {
	var t event.TypeFacts
	var space string
	var groups, rules, fields []byte
	err := tx.QueryRowContext(ctx, `SELECT p.space_id,k.id,k.visibility,to_jsonb(k.read_group_ids),k.visibility_rules,
        (SELECT jsonb_object_agg(f.id,jsonb_build_object('roles',f.read_role_ids,'groups',f.read_group_ids))
         FROM field_defs f WHERE (f.tenant_id,f.project_id,f.type_id)=(k.tenant_id,k.project_id,k.id)
         AND f.id=ANY($4::text[]))
        FROM entity_types k JOIN projects p ON (p.tenant_id,p.id)=(k.tenant_id,k.project_id)
        WHERE (k.tenant_id,k.project_id,k.id)=($1,$2,$3)`, tenant, project, kind, ids).
		Scan(&space, &t.ID, &t.Visibility, &groups, &rules, &fields)
	if err != nil {
		return event.TypeFacts{}, "", err
	}
	if err = json.Unmarshal(groups, &t.ReadGroups); err != nil {
		return event.TypeFacts{}, "", err
	}
	if err = json.Unmarshal(rules, &t.Rules); err != nil {
		return event.TypeFacts{}, "", err
	}
	if len(fields) > 0 {
		err = json.Unmarshal(fields, &t.Fields)
	}
	return t, space, err
}

func EventRelationTx(ctx context.Context, tx *sql.Tx, tenant, project, id string) (event.LinkFacts, error) {
	var d event.LinkFacts
	err := tx.QueryRowContext(ctx, `SELECT id,source_type_id,target_type_id,COALESCE(target_field_id,'')
        FROM relation_defs WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenant, project, id).
		Scan(&d.ID, &d.Source.TypeID, &d.Target.TypeID, &d.TargetFieldID)
	return d, err
}

func EventConfigTx(ctx context.Context, tx *sql.Tx, tenant, project string, revision int64) (int64, error) {
	var published int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM project_config_revisions
        WHERE (tenant_id,project_id,revision)=($1,$2,$3)`, tenant, project, revision).Scan(&published)
	return published, err
}

// EventNodesTx returns the nodes on both pinned flows for a review binding.
func EventNodesTx(ctx context.Context, tx *sql.Tx, tenant string, r event.RecordFacts, b *event.ReviewFacts) error {
	var origin, current []byte
	err := tx.QueryRowContext(ctx, `SELECT a.snapshot #> '{nodeFlow,nodes}', c.snapshot #> '{nodeFlow,nodes}'
        FROM project_record_flows a JOIN project_record_flows c
          ON (c.tenant_id,c.project_id,c.type_id)=(a.tenant_id,a.project_id,a.type_id)
        WHERE (a.tenant_id,a.project_id,a.type_id,a.flow_key,a.config_revision)=($1,$2,$3,$4,$5)
        AND (c.flow_key,c.config_revision)=($6,$7)`, tenant, r.ProjectID, r.TypeID, b.WorkflowID, b.OriginRevision,
		r.WorkflowID, r.FlowRevision).Scan(&origin, &current)
	if err != nil {
		return err
	}
	if len(origin) == 0 || len(current) == 0 {
		return sql.ErrNoRows
	}
	if err := json.Unmarshal(origin, &b.Origin); err != nil {
		return err
	}
	return json.Unmarshal(current, &b.Current)
}
