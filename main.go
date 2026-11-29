package main

import (
	"context"
	"log"
	"os"

	"Enhancer_Api/api"
	"Enhancer_Api/ent"
	"Enhancer_Api/ent/migrate"

	"github.com/gofiber/contrib/v3/swaggerui"
	"github.com/gofiber/fiber/v3"
	_ "github.com/lib/pq"
)

// @title						Ping Enhancer API
// @version					1.0
// @description				Backend API for Ping Enhancer.
// @description				- **Auth:** Click Authorize and enter `Bearer <session_token>` returned by `/api/auth/login` or `/api/auth/register`.
// @description				- **Free Tier:** Register HWID via `/api/devices/register` (500 MB = `524288000` bytes), fetch configs via `/api/devices/configs` with `X-Device-HWID`.
// @description				- **Paid Tier:** Register one of `Pulse` (30d), `Vortex` (90d), or `Apex` (180d) via `/api/subscriptions/register`. Unlimited bandwidth is represented as `bytes_total: 0`.
// @host						localhost:3000
// @securityDefinitions.apikey	BearerAuth
// @in							header
// @name						Authorization
func main() {
	dbConn := os.Getenv("DB_CONN")
	if dbConn == "" {
		dbConn = "host=localhost port=5432 user=postgres dbname=ping_enhancer password=123 sslmode=disable"
	}

	client, err := ent.Open("postgres", dbConn)
	if err != nil {
		log.Fatalf("failed connecting to postgres: %v", err)
	}
	defer client.Close()

	err = client.Schema.Create(
		context.Background(),
		migrate.WithDropColumn(true),
		migrate.WithDropIndex(true),
	)
	if err != nil {
		log.Fatalf("failed creating schema for: %v", err)
	}

	app := fiber.New()

	cfg := swaggerui.Config{
		BasePath: "/api",
		FilePath: "./docs/swagger.json",
		Path:     "docs",
		Title:    "Swagger API Docs",
	}
	app.Use(swaggerui.New(cfg))

	// Register feature routes
	api.RegisterGameRoutes(app, client)
	api.RegisterConfigRoutes(app)
	api.RegisterLoginRoutes(app, client)
	api.RegisterDeviceRoutes(app, client)
	api.RegisterSubscriptionRoutes(app, client)

	log.Fatal(app.Listen(":3000"))
}
