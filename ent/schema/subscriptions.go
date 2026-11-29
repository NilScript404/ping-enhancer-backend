package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type Subscriptions struct {
	ent.Schema
}

func (Subscriptions) Fields() []ent.Field {
	return []ent.Field{
		field.Int("user_id"),
		field.Bool("is_active").Default(true),
		field.String("tier"),
		field.Int("price").Default(0),
		field.String("panel_username").Optional(),
		field.Int64("bytes_total").Default(0), // 0 = unlimited
		field.Int64("bytes_used").Default(0),
		field.Time("start_date").Default(time.Now),
		field.Time("end_date"),
		field.Time("purchase_date").Default(time.Now),
	}
}

func (Subscriptions) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("user", User.Type).
			Ref("subscription").
			Unique().
			Required().
			Field("user_id"),
		edge.To("configs", Configs.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}
