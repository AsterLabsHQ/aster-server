package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
)

type policyKey struct {
	tenant, project, kind, fields string
}

type eventPolicy struct {
	kind  event.TypeFacts
	space string
}

var eventPolicies platformdb.TxCache[policyKey, eventPolicy]

// EventPoliciesTx loads all missing endpoint policies in one statement. Sort
// a copy for the key only. The snapshot preserves the producer's field order.
func EventPoliciesTx(ctx context.Context, tx *sql.Tx, tenant string, requests []definitiontx.EventPolicy) error {
	var keys []policyKey
	var projects, kinds, fields []string
	pending := make(map[policyKey][]int)
	for i, req := range requests {
		ids := slices.Clone(req.Fields)
		slices.Sort(ids)
		encoded, err := json.Marshal(slices.Compact(ids))
		if err != nil {
			return err
		}
		k := policyKey{tenant, req.ProjectID, req.TypeID, string(encoded)}
		if len(ids) == 0 {
			k.fields = "[]"
		}
		if p, ok := eventPolicies.Get(tx, k); ok {
			requests[i].Type, requests[i].SpaceID = p.kind, p.space
			continue
		}
		if _, ok := pending[k]; !ok {
			keys = append(keys, k)
			projects, kinds, fields = append(projects, k.project), append(kinds, k.kind), append(fields, k.fields)
		}
		pending[k] = append(pending[k], i)
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT wanted.ord,p.space_id,k.id,k.visibility,to_jsonb(k.read_group_ids),k.visibility_rules,
        (SELECT jsonb_object_agg(f.id,jsonb_build_object('roles',f.read_role_ids,'groups',f.read_group_ids))
         FROM field_defs f WHERE (f.tenant_id,f.project_id,f.type_id)=(k.tenant_id,k.project_id,k.id)
         AND f.id IN (SELECT jsonb_array_elements_text(wanted.ids::jsonb)))
        FROM unnest($2::text[],$3::text[],$4::text[]) WITH ORDINALITY AS wanted(project,kind,ids,ord)
        JOIN entity_types k ON (k.tenant_id,k.project_id,k.id)=($1,wanted.project,wanted.kind)
        JOIN projects p ON (p.tenant_id,p.id)=(k.tenant_id,k.project_id)`, tenant, projects, kinds, fields)
	if err != nil {
		return err
	}
	defer rows.Close()
	loaded := make([]eventPolicy, len(keys))
	for rows.Next() {
		var ord int
		var p eventPolicy
		var groups, rules, defs []byte
		if err := rows.Scan(&ord, &p.space, &p.kind.ID, &p.kind.Visibility, &groups, &rules, &defs); err != nil {
			return err
		}
		if err := json.Unmarshal(groups, &p.kind.ReadGroups); err != nil {
			return err
		}
		if err := json.Unmarshal(rules, &p.kind.Rules); err != nil {
			return err
		}
		if len(defs) > 0 {
			if err := json.Unmarshal(defs, &p.kind.Fields); err != nil {
				return err
			}
		}
		loaded[ord-1] = p
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, k := range keys {
		p := loaded[i]
		eventPolicies.Put(tx, k, p)
		for _, index := range pending[k] {
			requests[index].Type, requests[index].SpaceID = p.kind, p.space
		}
	}
	return nil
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
