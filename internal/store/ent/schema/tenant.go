package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
)

type Tenant struct{ ent.Schema }

func (Tenant) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "tenants", Skip: true}}
}

func (Tenant) Fields() []ent.Field {
	return []ent.Field{
		field.Text("id"),
		field.Text("name"),
		field.String("slug").Optional().Nillable().Unique(),
		field.Time("created_at").Optional().Nillable().Immutable(),
		field.Time("updated_at").Optional().Nillable().Immutable(),
	}
}
