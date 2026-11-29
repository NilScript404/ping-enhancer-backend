package api

import (
	"log"
	"net/url"
	"strings"

	"Enhancer_Api/ent"
	"Enhancer_Api/ent/games"

	"github.com/gofiber/fiber/v3"
)

type GameDTO struct {
	Name        string `json:"name" example:"PUBG Mobile"`
	ProcessName string `json:"process_name" example:"com.tencent.ig"`
}

func RegisterGameRoutes(app *fiber.App, client *ent.Client) {
	gamesGroup := app.Group("/api/games")

	gamesGroup.Get("/", getGames(client))
	gamesGroup.Post("/", createGame(client))
	gamesGroup.Put("/:name", updateGame(client))
	gamesGroup.Delete("/:name", deleteGame(client))
}

// @Summary		List supported games
// @Description	Returns all games available for per-game split routing
// @Tags			Games
// @Produce		json
// @Success		200	{array}	GameDTO
// @Failure		500	"INTERNAL_ERROR"
// @Router			/api/games [get]
func getGames(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		rows, err := client.Games.Query().All(c.Context())
		if err != nil {
			log.Printf("getGames query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		resp := make([]GameDTO, len(rows))
		for i, g := range rows {
			resp[i] = GameDTO{
				Name:        g.Name,
				ProcessName: g.ProcessName,
			}
		}

		return c.Status(fiber.StatusOK).JSON(resp)
	}
}

// @Summary		Add a game
// @Description	Adds a new game and its Android package name
// @Tags			Games
// @Accept			json
// @Produce		json
// @Param			request	body		GameDTO	true	"Game details"
// @Success		201		{object}	GameDTO
// @Failure		400		"INVALID_BODY | MISSING_FIELDS"
// @Failure		500		"INTERNAL_ERROR"
// @Router			/api/games [post]
func createGame(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		var req GameDTO
		if err := c.Bind().Body(&req); err != nil {
			return sendError(c, fiber.StatusBadRequest, "INVALID_BODY", "Invalid JSON request body.")
		}

		req.Name = strings.TrimSpace(req.Name)
		req.ProcessName = strings.TrimSpace(req.ProcessName)
		if req.Name == "" || req.ProcessName == "" {
			return sendError(c, fiber.StatusBadRequest, "MISSING_FIELDS", "Both name and process_name are required.")
		}

		g, err := client.Games.Create().
			SetName(req.Name).
			SetProcessName(req.ProcessName).
			Save(c.Context())
		if err != nil {
			log.Printf("createGame error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusCreated).JSON(GameDTO{
			Name:        g.Name,
			ProcessName: g.ProcessName,
		})
	}
}

// @Summary		Update a game
// @Description	Updates a game's name and/or process_name by its current name
// @Tags			Games
// @Accept			json
// @Produce		json
// @Param			name	path		string	true	"Current game name"	default(PUBG Mobile)
// @Param			request	body		GameDTO	true	"Fields to update"
// @Success		200		{object}	GameDTO
// @Failure		400		"INVALID_PARAM | INVALID_BODY | MISSING_FIELDS"
// @Failure		404		"GAME_NOT_FOUND"
// @Failure		500		"INTERNAL_ERROR"
// @Router			/api/games/{name} [put]
func updateGame(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		targetName, err := url.PathUnescape(c.Params("name"))
		if err != nil || strings.TrimSpace(targetName) == "" {
			return sendError(c, fiber.StatusBadRequest, "INVALID_PARAM", "Invalid game name in URL.")
		}

		var req GameDTO
		if err := c.Bind().Body(&req); err != nil {
			return sendError(c, fiber.StatusBadRequest, "INVALID_BODY", "Invalid JSON request body.")
		}

		req.Name = strings.TrimSpace(req.Name)
		req.ProcessName = strings.TrimSpace(req.ProcessName)
		if req.Name == "" && req.ProcessName == "" {
			return sendError(c, fiber.StatusBadRequest, "MISSING_FIELDS", "Provide at least name or process_name to update.")
		}

		g, err := client.Games.Query().
			Where(games.NameEQ(targetName)).
			First(c.Context())
		if err != nil {
			if ent.IsNotFound(err) {
				return sendError(c, fiber.StatusNotFound, "GAME_NOT_FOUND", "Game not found.")
			}
			log.Printf("updateGame query error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		updater := client.Games.UpdateOne(g)
		if req.Name != "" {
			updater.SetName(req.Name)
		}
		if req.ProcessName != "" {
			updater.SetProcessName(req.ProcessName)
		}

		updated, err := updater.Save(c.Context())
		if err != nil {
			log.Printf("updateGame save error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}

		return c.Status(fiber.StatusOK).JSON(GameDTO{
			Name:        updated.Name,
			ProcessName: updated.ProcessName,
		})
	}
}

// @Summary		Delete a game
// @Description	Deletes a game by its name
// @Tags			Games
// @Produce		json
// @Param			name	path		string	true	"Game name"	default(PUBG Mobile)
// @Success		200		{object}	MessageDTO
// @Failure		400		"INVALID_PARAM"
// @Failure		404		"GAME_NOT_FOUND"
// @Failure		500		"INTERNAL_ERROR"
// @Router			/api/games/{name} [delete]
func deleteGame(client *ent.Client) fiber.Handler {
	return func(c fiber.Ctx) error {
		targetName, err := url.PathUnescape(c.Params("name"))
		if err != nil || strings.TrimSpace(targetName) == "" {
			return sendError(c, fiber.StatusBadRequest, "INVALID_PARAM", "Invalid game name in URL.")
		}

		affected, err := client.Games.Delete().Where(games.NameEQ(targetName)).Exec(c.Context())
		if err != nil {
			log.Printf("deleteGame error: %v", err)
			return sendError(c, fiber.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error.")
		}
		if affected == 0 {
			return sendError(c, fiber.StatusNotFound, "GAME_NOT_FOUND", "Game not found.")
		}

		return c.Status(fiber.StatusOK).JSON(MessageDTO{Message: "Game deleted successfully."})
	}
}
