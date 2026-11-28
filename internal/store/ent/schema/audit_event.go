package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
)

type AuditEvent struct{ ent.Schema }

func (AuditEvent) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "audit_events", Skip: true}}
}

func (AuditEvent) Fields() []ent.Field {
	return []ent.Field{
		field.Text("id"),
		field.Text("tenant_id").Immutable(),
		field.Text("project_id").Immutable(),
		field.Text("actor_member_id").Optional().Nillable().Immutable(),
		field.Text("actor_application_id").Optional().Nillable().Immutable(),
		field.Text("actor_installation_id").Optional().Nillable().Immutable(),
		field.Text("actor_automation_run_id").Optional().Nillable().Immutable(),
		field.Text("actor_cross_space_sync_job_id").Optional().Nillable().Immutable(),
		field.Text("caused_by_automation_project_id").Optional().Nillable().Immutable(),
		field.Text("caused_by_automation_run_id").Optional().Nillable().Immutable(),
		field.Text("request_id").Immutable(),
		field.Text("event_type").Immutable(),
		field.Text("resource_type").Immutable(),
		field.Text("resource_id").Immutable(),
		field.Int64("resource_revision").Positive().Optional().Nillable().Immutable(),
		field.JSON("details", json.RawMessage{}).Immutable(),
		field.Time("occurred_at").Default(time.Now).Immutable(),
		field.JSON("private_changes", json.RawMessage{}).Optional().Immutable(),
	}
}
