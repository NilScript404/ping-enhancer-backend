package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type Devices struct {
	ent.Schema
}

func (Devices) Fields() []ent.Field {
	return []ent.Field{
		field.Int("user_id").Optional(),
		field.String("hwid").Unique(),
		field.String("panel_username").Optional(),
		field.Int64("bytes_total").Default(524288000), // 500 MB
		field.Int64("bytes_used").Default(0),
	}
}

func (Devices) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("user", User.Type).
			Ref("device").
			Unique().
			Field("user_id"),
		edge.To("configs", Configs.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}
