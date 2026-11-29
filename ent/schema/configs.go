package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type Configs struct {
	ent.Schema
}

func (Configs) Fields() []ent.Field {
	return []ent.Field{
		field.Int("device_id").Optional(),
		field.Int("subscription_id").Optional(),
		field.String("name"),
		field.String("location"),
		field.String("route_type").Default("relay"),
		field.String("route_address"),
		field.String("value"),
	}
}

func (Configs) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("device", Devices.Type).
			Ref("configs").
			Unique().
			Field("device_id"),
		edge.From("subscription", Subscriptions.Type).
			Ref("configs").
			Unique().
			Field("subscription_id"),
	}
}
