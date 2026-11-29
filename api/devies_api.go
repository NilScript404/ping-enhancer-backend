package api

import (
	"context"
	"fmt"
	"log"
	"strings"

	"Enhancer_Api/ent"
	"Enhancer_Api/ent/devices"

	"github.com/gofiber/fiber/v3"
)

type DeviceRegisterDTO struct {
	Hwid string `json:"hwid" example:"ANDR-9F4A-882C"`
}

type DeviceResponseDTO struct {
	ID         int    `json:"id" example:"1"`
	Hwid       string `json:"hwid" example:"ANDR-9F4A-882C"`
	BytesTotal int64  `json:"bytes_total" example:"524288000"`
	BytesUsed  int64  `json:"bytes_used" example:"52428800"`
	IsLinked   bool   `json:"is_linked" example:"false"`
}

func RegisterDeviceRoutes(app *fiber.App, client *ent.Client) {
	devGroup := app.Group("/api/devices")

	devGroup.Post("/register", registerDevice(client))
	devGroup.Get("/configs", getDeviceConfigs(client))
}

// @Summary		Register device (HWID)
// @Description	Idempotently registers a device HWID with 500 MB free quota and provisions its WireGuard configs
// @Tags			Devices
// @Accept			json
// @Produce		json
// @Param			request	body		DeviceRegisterDTO	true	"Device HWID"
// @Success		200		{object}	DeviceResponseDTO
// @Success		201		{object}	DeviceResponseDTO
// @Failure		400		"INVALID_BODY | MISSING_HWID"
// @Failure		500		"INTERNAL_ERROR"
// @Failure		502		"PROVIDER_ERROR"
// @Router			/api/devices/register [post]
func registerDevice(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		var req DeviceRegisterDTO
		if err := c.Bind().Body(&req); err != nil {
			return sendError(c, fiber.StatusBadRequest, "INVALID_BODY", "Invalid JSON request body.")
		}

		hwid := strings.TrimSpace(req.Hwid)
		if hwid == "" {
			return sendError(c, fiber.StatusBadRequest, "MISSING_HWID", "Device HWID is required.")
		}

		// 1. Check if device already exists (upsert behavior)
		dev, err := client.Devices.Query().
			Where(devices.HwidEQ(hwid)).
			WithConfigs().
			First(c.Context())
		if err == nil {
			syncDeviceUsage(c.Context(), client, dev)
			if len(dev.Edges.Configs) == 0 && dev.PanelUsername != "" {
				if _, err := provisionDeviceConfigs(c.Context(), client, dev); err != nil {
					log.Printf("registerDevice re-provision configs error (%s): %v", dev.PanelUsername, err)
					return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch WireGuard configs from provider.")
				}
			}
			return c.Status(fiber.StatusOK).JSON(toDeviceDTO(dev))
		}
		if !ent.IsNotFound(err) {
			log.Printf("registerDevice query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 2. Create new device row (bytes_total defaults to 500 MB in Ent schema)
		dev, err = client.Devices.Create().
			SetHwid(hwid).
			Save(c.Context())
		if err != nil {
			log.Printf("registerDevice create error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 3. Provision 500 MB WireGuard user on the panel
		panelUser := fmt.Sprintf("dev_%d", dev.ID)
		freeLimit := dev.BytesTotal
		if err := createWireguardUser(panelUser, &freeLimit, nil, 1); err != nil {
			log.Printf("registerDevice create panel user error (%s): %v", panelUser, err)
			_ = client.Devices.DeleteOne(dev).Exec(c.Context())
			return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to provision device on WireGuard provider.")
		}

		dev, err = client.Devices.UpdateOne(dev).
			SetPanelUsername(panelUser).
			Save(c.Context())
		if err != nil {
			log.Printf("registerDevice save panel_username error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		// 4. Fetch & store the device's free WireGuard configs in Postgres
		if _, err := provisionDeviceConfigs(c.Context(), client, dev); err != nil {
			log.Printf("registerDevice provision configs error (%s): %v", panelUser, err)
			return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch WireGuard configs from provider.")
		}

		return c.Status(fiber.StatusCreated).JSON(toDeviceDTO(dev))
	}
}

// @Summary		Get free device configs
// @Description	Returns the WireGuard configs bound to the device HWID (500 MB free tier)
// @Tags			Devices
// @Produce		json
// @Param			X-Device-HWID	header	string	true	"Device hardware ID"	default(ANDR-9F4A-882C)
// @Success		200				{array}	ConfigDTO
// @Failure		400				"MISSING_HWID"
// @Failure		404				"DEVICE_NOT_FOUND"
// @Failure		500				"INTERNAL_ERROR"
// @Failure		502				"PROVIDER_ERROR"
// @Router			/api/devices/configs [get]
func getDeviceConfigs(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		hwid := strings.TrimSpace(c.Get("X-Device-HWID"))
		if hwid == "" {
			return sendError(c, fiber.StatusBadRequest, "MISSING_HWID", "Missing X-Device-HWID header.")
		}

		dev, err := client.Devices.Query().
			Where(devices.HwidEQ(hwid)).
			WithConfigs().
			First(c.Context())
		if err != nil {
			if ent.IsNotFound(err) {
				return sendError(c, fiber.StatusNotFound, "DEVICE_NOT_FOUND", "Device HWID is not registered.")
			}
			log.Printf("getDeviceConfigs query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		syncDeviceUsage(c.Context(), client, dev)

		rows := dev.Edges.Configs
		if len(rows) == 0 && dev.PanelUsername != "" {
			rows, err = provisionDeviceConfigs(c.Context(), client, dev)
			if err != nil {
				log.Printf("getDeviceConfigs provision error (%s): %v", dev.PanelUsername, err)
				return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch WireGuard configs from provider.")
			}
		}

		return c.Status(fiber.StatusOK).JSON(mapEntConfigs(rows, dev.BytesTotal, dev.BytesUsed, 0))
	}
}

// --- Helpers ---

func provisionDeviceConfigs(ctx context.Context, client *ent.Client, dev *ent.Devices) ([]*ent.Configs, error) {
	fetched, err := fetchWireguardConfigs(dev.PanelUsername)
	if err != nil {
		return nil, err
	}

	builders := make([]*ent.ConfigsCreate, 0, len(fetched))
	for _, cfg := range fetched {
		if cfg.Value == "" {
			continue
		}
		builders = append(builders, client.Configs.Create().
			SetDeviceID(dev.ID).
			SetName(cfg.Name).
			SetLocation(cfg.Location).
			SetRouteType(cfg.RouteType).
			SetRouteAddress(cfg.RouteAddress).
			SetValue(cfg.Value),
		)
	}

	if len(builders) == 0 {
		return nil, fmt.Errorf("panel returned no valid configs for %s", dev.PanelUsername)
	}

	return client.Configs.CreateBulk(builders...).Save(ctx)
}

func syncDeviceUsage(ctx context.Context, client *ent.Client, dev *ent.Devices) {
	if dev.PanelUsername == "" {
		return
	}
	info, err := fetchWireguardUser(dev.PanelUsername)
	if err != nil {
		return // fail-soft to cached DB value
	}
	if info.UsedTraffic != dev.BytesUsed {
		if err := client.Devices.UpdateOne(dev).SetBytesUsed(info.UsedTraffic).Exec(ctx); err == nil {
			dev.BytesUsed = info.UsedTraffic
		}
	}
}

func toDeviceDTO(dev *ent.Devices) DeviceResponseDTO {
	return DeviceResponseDTO{
		ID:         dev.ID,
		Hwid:       dev.Hwid,
		BytesTotal: dev.BytesTotal,
		BytesUsed:  dev.BytesUsed,
		IsLinked:   dev.UserID != 0,
	}
}
