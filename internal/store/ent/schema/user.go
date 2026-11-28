package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"github.com/google/uuid"
)

type User struct{ ent.Schema }

func (User) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "users", Skip: true}}
}

func (User) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Text("display_name").NotEmpty().MaxRuneLen(120),
		field.Text("given_name").Optional().Nillable().NotEmpty().MaxRuneLen(120),
		field.Text("family_name").Optional().Nillable().NotEmpty().MaxRuneLen(120),
		field.Enum("status").Values("active", "suspended", "closed").Default("active"),
		field.Int64("revision").Optional().Immutable().Positive(),
		field.Time("created_at").Optional().Nillable().Immutable(),
		field.Time("updated_at").Optional().Nillable().Immutable(),
		field.Time("last_login_at").Optional().Nillable().Immutable(),
		field.Time("suspended_at").Optional().Nillable(),
		field.Time("closed_at").Optional().Nillable(),
		field.Text("avatar_url").Optional().Nillable().NotEmpty().MaxLen(2048),
		field.Text("locale").Optional().Nillable().NotEmpty().MaxLen(35),
		field.Text("time_zone").Optional().Nillable().NotEmpty().MaxLen(128),
	}
}
