package api

import (
	"context"
	"errors"
	"log"
	"math"
	"os"
	"strings"
	"time"

	"Enhancer_Api/ent"
	"Enhancer_Api/ent/devices"
	"Enhancer_Api/ent/subscriptions"
	"Enhancer_Api/ent/user"

	jwtware "github.com/gofiber/contrib/v3/jwt"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/extractors"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

// Shared error & message DTOs (reused across all api/*.go files)
type ErrorResponse struct {
	Code    string `json:"code" example:"ERROR_CODE"`
	Message string `json:"message" example:"Human-readable error description."`
}

type MessageDTO struct {
	Message string `json:"message" example:"Operation completed successfully."`
}

type RegisterDTO struct {
	Name     string `json:"name" example:"hamid"`
	Email    string `json:"email" format:"email" example:"hamid@example.com"`
	Password string `json:"password" example:"StrongPass123!"`
	Hwid     string `json:"hwid" example:"ANDR-9F4A-882C"`
}

type LoginDTO struct {
	Email    string `json:"email" format:"email" example:"hamid@example.com"`
	Password string `json:"password" example:"StrongPass123!"`
	Hwid     string `json:"hwid" example:"ANDR-9F4A-882C"`
}

type AuthResponseDTO struct {
	ID    int    `json:"id" example:"1"`
	Name  string `json:"name" example:"hamid"`
	Email string `json:"email" format:"email" example:"hamid@example.com"`
	Token string `json:"session_token" example:"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1c2VyX2lkIjoxLCJlbWFpbCI6ImhhbWlkQGV4YW1wbGUuY29tIiwiZXhwIjoxNzk2MTI4MDAwfQ.signature"`
}

type LoginResponseDTO struct {
	ID                    int         `json:"id" example:"1"`
	Name                  string      `json:"name" example:"hamid"`
	Email                 string      `json:"email" format:"email" example:"hamid@example.com"`
	Token                 string      `json:"session_token" example:"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1c2VyX2lkIjoxLCJlbWFpbCI6ImhhbWlkQGV4YW1wbGUuY29tIiwiZXhwIjoxNzk2MTI4MDAwfQ.signature"`
	HasActiveSubscription bool        `json:"has_active_subscription" example:"true"`
	Configs               []ConfigDTO `json:"configs"`
}

func sendError(c fiber.Ctx, status int, code, message string) error {
	return c.Status(status).JSON(ErrorResponse{
		Code:    code,
		Message: message,
	})
}

func RegisterLoginRoutes(app *fiber.App, client *ent.Client) {
	auth := app.Group("/api/auth")

	// Public
	auth.Post("/register", registerAccount(client))
	auth.Post("/login", loginAccount(client))
	auth.Get("/users", getUsers(client)) // TODO: admin only

	// Protected
	auth.Post("/logout", jwtMiddleware(), requireSession(client), logoutAccount(client))
	auth.Delete("/delete", jwtMiddleware(), requireSession(client), deleteAccount(client))
}

// --- Shared Auth Middleware & JWT Helpers ---

func jwtSecret() []byte {
	if s := os.Getenv("JWT_SECRET"); s != "" {
		return []byte(s)
	}
	return []byte("secret_key")
}

func jwtMiddleware() fiber.Handler {
	return jwtware.New(jwtware.Config{
		SigningKey: jwtware.SigningKey{Key: jwtSecret()},
		Extractor:  extractors.FromAuthHeader("Bearer"),
		ErrorHandler: func(c fiber.Ctx, err error) error {
			if errors.Is(err, extractors.ErrNotFound) {
				return sendError(c, fiber.StatusUnauthorized, "MISSING_TOKEN", "Authorization Bearer token is required.")
			}
			return sendError(c, fiber.StatusUnauthorized, "INVALID_TOKEN", "Invalid or expired JWT token.")
		},
	})
}

func requireSession(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		token := jwtware.FromContext(c)
		if token == nil {
			return sendError(c, fiber.StatusUnauthorized, "MISSING_TOKEN", "Authorization Bearer token is required.")
		}

		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			return sendError(c, fiber.StatusUnauthorized, "INVALID_TOKEN", "Invalid token claims.")
		}

		idFloat, ok := claims["user_id"].(float64)
		if !ok {
			return sendError(c, fiber.StatusUnauthorized, "INVALID_TOKEN", "Missing user_id in token claims.")
		}
		userID := int(idFloat)

		u, err := client.User.Get(c.Context(), userID)
		if err != nil || u.SessionToken == "" || u.SessionToken != token.Raw {
			return sendError(c, fiber.StatusUnauthorized, "SESSION_EXPIRED", "Session has expired or was logged out.")
		}

		c.Locals("user_id", u.ID)
		c.Locals("email", u.Email)
		return c.Next()
	}
}

func generateJWT(userID int, email string) (string, error) {
	claims := jwt.MapClaims{
		"user_id": userID,
		"email":   email,
		"exp":     time.Now().Add(48 * time.Hour).Unix(),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(jwtSecret())
}

// --- Handlers ---

// @Summary		Register a new account
// @Description	Validates HWID, creates a new user, links the device, and returns a JWT token
// @Tags			Auth
// @Accept			json
// @Produce		json
// @Param			request	body		RegisterDTO	true	"Register payload"
// @Success		201		{object}	AuthResponseDTO
// @Failure		400		"INVALID_BODY | MISSING_FIELDS | UNREGISTERED_HWID"
// @Failure		409		"EMAIL_EXISTS | DEVICE_ALREADY_LINKED"
// @Failure		500		"INTERNAL_ERROR"
// @Router			/api/auth/register [post]
func registerAccount(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		var req RegisterDTO
		if err := c.Bind().Body(&req); err != nil {
			return sendError(c, fiber.StatusBadRequest, "INVALID_BODY", "Invalid JSON request body.")
		}

		req.Name = strings.TrimSpace(req.Name)
		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
		req.Hwid = strings.TrimSpace(req.Hwid)

		if req.Name == "" || req.Email == "" || req.Password == "" || req.Hwid == "" {
			return sendError(c, fiber.StatusBadRequest, "MISSING_FIELDS", "Name, email, password, and hwid are required.")
		}

		// 1. Validate HWID exists in devices table
		dev, err := client.Devices.Query().
			Where(devices.HwidEQ(req.Hwid)).
			First(c.Context())
		if err != nil {
			if ent.IsNotFound(err) {
				return sendError(c, fiber.StatusBadRequest, "UNREGISTERED_HWID", "Device HWID is not registered. Call /api/devices/register first.")
			}
			log.Printf("registerAccount query device error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if dev.UserID != 0 {
			return sendError(c, fiber.StatusConflict, "DEVICE_ALREADY_LINKED", "This device is already linked to an account.")
		}

		// 2. Check email uniqueness
		_, err = client.User.Query().
			Where(user.EmailEQ(req.Email)).
			First(c.Context())
		if err == nil {
			return sendError(c, fiber.StatusConflict, "EMAIL_EXISTS", "An account with this email already exists.")
		}
		if !ent.IsNotFound(err) {
			log.Printf("registerAccount query email error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 3. Hash password and create user
		hashed, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			log.Printf("registerAccount bcrypt error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		u, err := client.User.Create().
			SetName(req.Name).
			SetEmail(req.Email).
			SetPassword(string(hashed)).
			Save(c.Context())
		if err != nil {
			log.Printf("registerAccount create user error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 4. Generate JWT, save session_token, and link device
		t, err := generateJWT(u.ID, u.Email)
		if err != nil {
			log.Printf("registerAccount jwt sign error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		if err := client.User.UpdateOne(u).SetSessionToken(t).Exec(c.Context()); err != nil {
			log.Printf("registerAccount save token error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if err := client.Devices.UpdateOne(dev).SetUserID(u.ID).Exec(c.Context()); err != nil {
			log.Printf("registerAccount link device error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusCreated).JSON(AuthResponseDTO{
			ID:    u.ID,
			Name:  u.Name,
			Email: u.Email,
			Token: t,
		})
	}
}

// @Summary		Login
// @Description	Authenticates credentials, binds HWID, rotates session token, and returns user + active configs
// @Tags			Auth
// @Accept			json
// @Produce		json
// @Param			request	body		LoginDTO	true	"Login credentials"
// @Success		200		{object}	LoginResponseDTO
// @Failure		400		"INVALID_BODY | MISSING_FIELDS | UNREGISTERED_HWID"
// @Failure		401		"INVALID_CREDENTIALS"
// @Failure		500		"INTERNAL_ERROR"
// @Router			/api/auth/login [post]
func loginAccount(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		var req LoginDTO
		if err := c.Bind().Body(&req); err != nil {
			return sendError(c, fiber.StatusBadRequest, "INVALID_BODY", "Invalid JSON request body.")
		}

		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
		req.Hwid = strings.TrimSpace(req.Hwid)

		if req.Email == "" || req.Password == "" || req.Hwid == "" {
			return sendError(c, fiber.StatusBadRequest, "MISSING_FIELDS", "Email, password, and hwid are required.")
		}

		// 1. Validate HWID exists
		dev, err := client.Devices.Query().
			Where(devices.HwidEQ(req.Hwid)).
			First(c.Context())
		if err != nil {
			if ent.IsNotFound(err) {
				return sendError(c, fiber.StatusBadRequest, "UNREGISTERED_HWID", "Device HWID is not registered. Call /api/devices/register first.")
			}
			log.Printf("loginAccount query device error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 2. Verify email + bcrypt password
		u, err := client.User.Query().
			Where(user.EmailEQ(req.Email)).
			First(c.Context())
		if err != nil {
			if ent.IsNotFound(err) {
				return sendError(c, fiber.StatusUnauthorized, "INVALID_CREDENTIALS", "Invalid email or password.")
			}
			log.Printf("loginAccount query user error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if err := bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(req.Password)); err != nil {
			return sendError(c, fiber.StatusUnauthorized, "INVALID_CREDENTIALS", "Invalid email or password.")
		}

		// 3. Rebind device (clear any previous device linked to this user first due to unique index)
		if err := client.Devices.Update().
			Where(devices.UserIDEQ(u.ID), devices.IDNEQ(dev.ID)).
			ClearUserID().
			Exec(c.Context()); err != nil {
			log.Printf("loginAccount clear old device error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if err := client.Devices.UpdateOne(dev).SetUserID(u.ID).Exec(c.Context()); err != nil {
			log.Printf("loginAccount bind device error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 4. Generate & store new JWT session token
		t, err := generateJWT(u.ID, u.Email)
		if err != nil {
			log.Printf("loginAccount jwt sign error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if err := client.User.UpdateOne(u).SetSessionToken(t).Exec(c.Context()); err != nil {
			log.Printf("loginAccount save token error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 5. Fetch active configs (subscription if active, else device free configs)
		hasSub, configs, err := loadUserOrDeviceConfigs(c.Context(), client, u.ID, dev)
		if err != nil {
			log.Printf("loginAccount load configs error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusOK).JSON(LoginResponseDTO{
			ID:                    u.ID,
			Name:                  u.Name,
			Email:                 u.Email,
			Token:                 t,
			HasActiveSubscription: hasSub,
			Configs:               configs,
		})
	}
}

// @Summary		Logout
// @Description	Invalidates the current JWT session token server-side and unlinks the user's device
// @Tags			Auth
// @Produce		json
// @Security		BearerAuth
// @Success		200	{object}	MessageDTO
// @Failure		401	"MISSING_TOKEN | INVALID_TOKEN | SESSION_EXPIRED"
// @Failure		500	"INTERNAL_ERROR"
// @Router			/api/auth/logout [post]
func logoutAccount(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		userID := c.Locals("user_id").(int)

		if err := client.User.UpdateOneID(userID).ClearSessionToken().Exec(c.Context()); err != nil {
			log.Printf("logoutAccount clear token error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if err := client.Devices.Update().Where(devices.UserIDEQ(userID)).ClearUserID().Exec(c.Context()); err != nil {
			log.Printf("logoutAccount unlink device error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusOK).JSON(MessageDTO{Message: "Logged out successfully."})
	}
}

// @Summary		Delete account
// @Description	Deletes the currently authenticated user's account
// @Tags			Auth
// @Produce		json
// @Security		BearerAuth
// @Success		200	{object}	MessageDTO
// @Failure		401	"MISSING_TOKEN | INVALID_TOKEN | SESSION_EXPIRED"
// @Failure		500	"INTERNAL_ERROR"
// @Router			/api/auth/delete [delete]
func deleteAccount(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		userID := c.Locals("user_id").(int)

		if err := client.User.DeleteOneID(userID).Exec(c.Context()); err != nil {
			log.Printf("deleteAccount delete user error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusOK).JSON(MessageDTO{Message: "Account deleted successfully."})
	}
}

// @Summary		List all users
// @Description	Returns all user records
// @Tags			Auth
// @Produce		json
// @Success		200	{array}	ent.User
// @Failure		500	"INTERNAL_ERROR"
// @Router			/api/auth/users [get]
func getUsers(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		users, err := client.User.Query().All(c.Context())
		if err != nil {
			log.Printf("getUsers query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusOK).JSON(users)
	}
}

// --- Helpers for mapping DB configs ---

func loadUserOrDeviceConfigs(ctx context.Context, client *ent.Client, userID int, dev *ent.Devices) (bool, []ConfigDTO, error) {
	sub, err := client.Subscriptions.Query().
		Where(
			subscriptions.UserIDEQ(userID),
			subscriptions.IsActiveEQ(true),
			subscriptions.EndDateGT(time.Now()),
		).
		Order(ent.Desc(subscriptions.FieldPurchaseDate)).
		First(ctx)

	if err == nil {
		rows, err := sub.QueryConfigs().All(ctx)
		if err != nil {
			return false, nil, err
		}
		return true, mapEntConfigs(rows, sub.BytesTotal, sub.BytesUsed, remainingDaysFromTime(sub.EndDate)), nil
	}
	if !ent.IsNotFound(err) {
		return false, nil, err
	}

	rows, err := dev.QueryConfigs().All(ctx)
	if err != nil {
		return false, nil, err
	}
	return false, mapEntConfigs(rows, dev.BytesTotal, dev.BytesUsed, 0), nil
}

func mapEntConfigs(rows []*ent.Configs, bytesTotal, bytesUsed int64, remDays int) []ConfigDTO {
	out := make([]ConfigDTO, len(rows))
	for i, cfg := range rows {
		out[i] = ConfigDTO{
			ID:            cfg.ID,
			Name:          cfg.Name,
			Location:      cfg.Location,
			RouteType:     cfg.RouteType,
			RouteAddress:  cfg.RouteAddress,
			BytesTotal:    bytesTotal,
			BytesUsed:     bytesUsed,
			RemainingDays: remDays,
			Value:         cfg.Value,
		}
	}
	return out
}

func remainingDaysFromTime(end time.Time) int {
	diff := time.Until(end).Hours() / 24
	if diff <= 0 {
		return 0
	}
	return int(math.Ceil(diff))
}
