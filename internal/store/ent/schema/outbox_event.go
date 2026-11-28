package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
)

type OutboxEvent struct{ ent.Schema }

func (OutboxEvent) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "event_outbox", Skip: true}}
}

func (OutboxEvent) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").StorageKey("position"),
		field.Text("event_id").Unique().Immutable(),
		field.Text("tenant_id").Immutable(),
		field.Text("project_id").Immutable(),
		field.Text("event_type").Immutable(),
		field.Int("schema_version").SchemaType(map[string]string{dialect.Postgres: "integer"}).Positive().Immutable(),
		field.JSON("payload", json.RawMessage{}).Immutable(),
		field.Time("occurred_at").Default(time.Now).Immutable(),
		field.Bool("customer_visible").Default(true).Immutable(),
		field.JSON("customer_payload", json.RawMessage{}).Optional().Immutable(),
	}
}
