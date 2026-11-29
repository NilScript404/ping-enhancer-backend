package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"Enhancer_Api/ent"
	"Enhancer_Api/ent/subscriptions"

	"github.com/gofiber/fiber/v3"
)

type PlanDTO struct {
	Tier            string  `json:"tier" enums:"Pulse,Vortex,Apex" example:"Vortex"`
	Months          int     `json:"months" example:"3"`
	DurationDays    int     `json:"duration_days" example:"90"`
	PriceCents      int     `json:"price_cents" example:"1199"`
	PriceUSD        float64 `json:"price_usd" example:"11.99"`
	DiscountPercent int     `json:"discount_percent" example:"20"`
}

var subscriptionCatalog = []PlanDTO{
	{Tier: "Pulse", Months: 1, DurationDays: 30, PriceCents: 499, PriceUSD: 4.99, DiscountPercent: 0},
	{Tier: "Vortex", Months: 3, DurationDays: 90, PriceCents: 1199, PriceUSD: 11.99, DiscountPercent: 20},
	{Tier: "Apex", Months: 6, DurationDays: 180, PriceCents: 1999, PriceUSD: 19.99, DiscountPercent: 33},
}

type SubscriptionRegisterDTO struct {
	Tier string `json:"tier" enums:"Pulse,Vortex,Apex" example:"Vortex"`
}

type SubscriptionResponseDTO struct {
	ID            int       `json:"id" example:"1"`
	IsActive      bool      `json:"is_active" example:"true"`
	Tier          string    `json:"tier" enums:"Pulse,Vortex,Apex" example:"Vortex"`
	Price         int       `json:"price" example:"1199"`
	BytesTotal    int64     `json:"bytes_total" example:"0"`
	BytesUsed     int64     `json:"bytes_used" example:"104857600"`
	RemainingDays int       `json:"remaining_days" example:"90"`
	StartDate     time.Time `json:"start_date" format:"date-time" example:"2026-11-29T16:00:00Z"`
	EndDate       time.Time `json:"end_date" format:"date-time" example:"2027-02-27T16:00:00Z"`
	PurchaseDate  time.Time `json:"purchase_date" format:"date-time" example:"2026-11-29T16:00:00Z"`
}

func RegisterSubscriptionRoutes(app *fiber.App, client *ent.Client) {
	subGroup := app.Group("/api/subscriptions")

	// Public catalog (registered before JWT middleware)
	subGroup.Get("/plans", getSubscriptionPlans())

	// Protected routes
	subGroup.Use(jwtMiddleware(), requireSession(client))
	subGroup.Post("/register", registerSubscription(client))
	subGroup.Get("/configs", getSubscriptionConfigs(client))
	subGroup.Get("/history", getSubscriptionHistory(client))
}

// @Summary		List available subscription plans
// @Description	Returns the 3 fixed unlimited-bandwidth subscription plans
// @Tags			Subscriptions
// @Produce		json
// @Success		200	{array}	PlanDTO
// @Router			/api/subscriptions/plans [get]
func getSubscriptionPlans() fiber.Handler {
	return func(c fiber.Ctx) error {
		return c.Status(fiber.StatusOK).JSON(subscriptionCatalog)
	}
}

// @Summary		Register a subscription
// @Description	Purchases one of the 3 allowed plans (Pulse, Vortex, Apex) for the authenticated user and provisions WireGuard configs
// @Tags			Subscriptions
// @Accept			json
// @Produce		json
// @Security		BearerAuth
// @Param			request	body		SubscriptionRegisterDTO	true	"Plan tier name (Pulse, Vortex, or Apex)"
// @Success		201		{object}	SubscriptionResponseDTO
// @Failure		400		"INVALID_BODY | INVALID_TIER"
// @Failure		401		"MISSING_TOKEN | INVALID_TOKEN | SESSION_EXPIRED"
// @Failure		500		"INTERNAL_ERROR"
// @Failure		502		"PROVIDER_ERROR"
// @Router			/api/subscriptions/register [post]
func registerSubscription(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		userID := c.Locals("user_id").(int)

		var req SubscriptionRegisterDTO
		if err := c.Bind().Body(&req); err != nil {
			return sendError(c, fiber.StatusBadRequest, "INVALID_BODY", "Invalid JSON request body.")
		}

		plan, ok := findPlan(req.Tier)
		if !ok {
			return sendError(c, fiber.StatusBadRequest, "INVALID_TIER", "Invalid plan tier. Allowed plans: Pulse, Vortex, Apex.")
		}

		now := time.Now()
		endDate := now.Add(time.Duration(plan.DurationDays) * 24 * time.Hour)

		// 1. Create subscription row using server-enforced plan values (bytes_total = 0 -> unlimited)
		sub, err := client.Subscriptions.Create().
			SetUserID(userID).
			SetIsActive(true).
			SetTier(plan.Tier).
			SetPrice(plan.PriceCents).
			SetBytesTotal(0).
			SetBytesUsed(0).
			SetStartDate(now).
			SetEndDate(endDate).
			SetPurchaseDate(now).
			Save(c.Context())
		if err != nil {
			log.Printf("registerSubscription create error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 2. Provision unlimited WireGuard user on the panel with end_date expiry
		panelUser := fmt.Sprintf("sub_%d", sub.ID)
		expireUnix := endDate.Unix()
		if err := createWireguardUser(panelUser, nil, &expireUnix, 1); err != nil {
			log.Printf("registerSubscription create panel user error (%s): %v", panelUser, err)
			_ = client.Subscriptions.DeleteOne(sub).Exec(c.Context()) // rollback; existing active sub stays intact
			return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to provision subscription on WireGuard provider.")
		}

		sub, err = client.Subscriptions.UpdateOne(sub).
			SetPanelUsername(panelUser).
			Save(c.Context())
		if err != nil {
			log.Printf("registerSubscription save panel_username error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 3. Deactivate any older active subscriptions for this user
		if err := client.Subscriptions.Update().
			Where(
				subscriptions.UserIDEQ(userID),
				subscriptions.IsActiveEQ(true),
				subscriptions.IDNEQ(sub.ID),
			).
			SetIsActive(false).
			Exec(c.Context()); err != nil {
			log.Printf("registerSubscription deactivate old subs error (user %d): %v", userID, err)
		}

		// 4. Fetch & store the subscription's WireGuard configs (linked only to subscription_id)
		if _, err := provisionSubscriptionConfigs(c.Context(), client, sub); err != nil {
			log.Printf("registerSubscription provision configs error (%s): %v", panelUser, err)
			return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch WireGuard configs from provider.")
		}

		return c.Status(fiber.StatusCreated).JSON(toSubscriptionDTO(sub))
	}
}

// @Summary		Get active subscription configs
// @Description	Returns WireGuard configs for the authenticated user's active subscription (bytes_total = 0 means unlimited)
// @Tags			Subscriptions
// @Produce		json
// @Security		BearerAuth
// @Success		200	{array}	ConfigDTO
// @Failure		401	"MISSING_TOKEN | INVALID_TOKEN | SESSION_EXPIRED"
// @Failure		404	"NO_ACTIVE_SUBSCRIPTION"
// @Failure		500	"INTERNAL_ERROR"
// @Failure		502	"PROVIDER_ERROR"
// @Router			/api/subscriptions/configs [get]
func getSubscriptionConfigs(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		userID := c.Locals("user_id").(int)

		sub, err := client.Subscriptions.Query().
			Where(
				subscriptions.UserIDEQ(userID),
				subscriptions.IsActiveEQ(true),
				subscriptions.EndDateGT(time.Now()),
			).
			Order(ent.Desc(subscriptions.FieldPurchaseDate)).
			WithConfigs().
			First(c.Context())
		if err != nil {
			if ent.IsNotFound(err) {
				return sendError(c, fiber.StatusNotFound, "NO_ACTIVE_SUBSCRIPTION", "No active subscription found.")
			}
			log.Printf("getSubscriptionConfigs query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		syncSubscriptionUsage(c.Context(), client, sub)

		rows := sub.Edges.Configs
		if len(rows) == 0 && sub.PanelUsername != "" {
			rows, err = provisionSubscriptionConfigs(c.Context(), client, sub)
			if err != nil {
				log.Printf("getSubscriptionConfigs provision error (%s): %v", sub.PanelUsername, err)
				return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch WireGuard configs from provider.")
			}
		}

		return c.Status(fiber.StatusOK).JSON(mapEntConfigs(rows, sub.BytesTotal, sub.BytesUsed, remainingDaysFromTime(sub.EndDate)))
	}
}

// @Summary		Get subscription history
// @Description	Returns all subscriptions purchased by the authenticated user
// @Tags			Subscriptions
// @Produce		json
// @Security		BearerAuth
// @Success		200	{array}	SubscriptionResponseDTO
// @Failure		401	"MISSING_TOKEN | INVALID_TOKEN | SESSION_EXPIRED"
// @Failure		500	"INTERNAL_ERROR"
// @Router			/api/subscriptions/history [get]
func getSubscriptionHistory(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		userID := c.Locals("user_id").(int)

		subs, err := client.Subscriptions.Query().
			Where(subscriptions.UserIDEQ(userID)).
			Order(ent.Desc(subscriptions.FieldPurchaseDate)).
			All(c.Context())
		if err != nil {
			log.Printf("getSubscriptionHistory query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		resp := make([]SubscriptionResponseDTO, len(subs))
		for i, s := range subs {
			resp[i] = toSubscriptionDTO(s)
		}

		return c.Status(fiber.StatusOK).JSON(resp)
	}
}

// --- Helpers ---

func findPlan(tier string) (PlanDTO, bool) {
	t := strings.TrimSpace(tier)
	for _, p := range subscriptionCatalog {
		if strings.EqualFold(p.Tier, t) {
			return p, true
		}
	}
	return PlanDTO{}, false
}

func provisionSubscriptionConfigs(ctx context.Context, client *ent.Client, sub *ent.Subscriptions) ([]*ent.Configs, error) {
	fetched, err := fetchWireguardConfigs(sub.PanelUsername)
	if err != nil {
		return nil, err
	}

	builders := make([]*ent.ConfigsCreate, 0, len(fetched))
	for _, cfg := range fetched {
		if cfg.Value == "" {
			continue
		}
		builders = append(builders, client.Configs.Create().
			SetSubscriptionID(sub.ID).
			SetName(cfg.Name).
			SetLocation(cfg.Location).
			SetRouteType(cfg.RouteType).
			SetRouteAddress(cfg.RouteAddress).
			SetValue(cfg.Value),
		)
	}

	if len(builders) == 0 {
		return nil, fmt.Errorf("panel returned no valid configs for %s", sub.PanelUsername)
	}

	return client.Configs.CreateBulk(builders...).Save(ctx)
}

func syncSubscriptionUsage(ctx context.Context, client *ent.Client, sub *ent.Subscriptions) {
	if sub.PanelUsername == "" {
		return
	}
	info, err := fetchWireguardUser(sub.PanelUsername)
	if err != nil {
		return // fail-soft to cached DB value
	}
	if info.UsedTraffic != sub.BytesUsed {
		if err := client.Subscriptions.UpdateOne(sub).SetBytesUsed(info.UsedTraffic).Exec(ctx); err == nil {
			sub.BytesUsed = info.UsedTraffic
		}
	}
}

func toSubscriptionDTO(s *ent.Subscriptions) SubscriptionResponseDTO {
	return SubscriptionResponseDTO{
		ID:            s.ID,
		IsActive:      s.IsActive,
		Tier:          s.Tier,
		Price:         s.Price,
		BytesTotal:    s.BytesTotal,
		BytesUsed:     s.BytesUsed,
		RemainingDays: remainingDaysFromTime(s.EndDate),
		StartDate:     s.StartDate,
		EndDate:       s.EndDate,
		PurchaseDate:  s.PurchaseDate,
	}
}
