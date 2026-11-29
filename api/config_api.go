package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
)

type ConfigDTO struct {
	ID            int    `json:"id" example:"2"`
	Name          string `json:"name" example:"Turkey 01"`
	Location      string `json:"location" example:"TR"`
	RouteType     string `json:"route_type" enums:"relay,direct" example:"relay"`
	RouteAddress  string `json:"route_address" example:"wiretrk.asan-ps.ir"`
	BytesTotal    int64  `json:"bytes_total" example:"524288000"`
	BytesUsed     int64  `json:"bytes_used" example:"104857600"`
	RemainingDays int    `json:"remaining_days" example:"30"`
	Value         string `json:"value" example:"[Interface]\nPrivateKey = +IsWXszXuXFVy+Cbp3c9OQYWwMmb1BlBpZpv6/rWVmc=\nAddress = 10.66.2.155/32\nDNS = 8.8.8.8\nMTU = 1300\n\n[Peer]\nPublicKey = uznTDJ/dvA05a/Ybx7MRUsaFHCBEddicMBn5kY/wcRg=\nEndpoint = wiretrk.asan-ps.ir:51821\nAllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 11\n"`
}

type wireguardCreateUserReq struct {
	Username               string         `json:"username"`
	Status                 string         `json:"status"`
	Expire                 *int64         `json:"expire"`     // nil -> JSON null (no expiry)
	DataLimit              *int64         `json:"data_limit"` // nil -> JSON null (unlimited)
	DataLimitResetStrategy string         `json:"data_limit_reset_strategy"`
	DeviceLimit            int            `json:"device_limit"`
	Proxies                map[string]any `json:"proxies"`
	Inbounds               map[string]any `json:"inbounds"`
}

type wireguardConfigsDTO struct {
	Endpoints []wireguardEndpointDTO `json:"endpoints"`
}

type wireguardEndpointDTO struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Address   string `json:"address"`
	Port      int    `json:"port"`
	ConfigURL string `json:"config_url"`
}

type wireguardUserDTO struct {
	Status      string `json:"status"`
	DataLimit   int64  `json:"data_limit"`
	UsedTraffic int64  `json:"used_traffic"`
	Expire      *int64 `json:"expire"`
}

var (
	cachedToken string
	tokenMu     sync.Mutex
	httpClient  = &http.Client{Timeout: 15 * time.Second}

	countryNames = map[string]string{
		"DE": "Germany",
		"SE": "Sweden",
		"NL": "Netherlands",
		"TR": "Turkey",
		"AM": "Armenia",
		"US": "USA",
	}
)

func RegisterConfigRoutes(app *fiber.App) {
	app.Get("/api/configs", getConfigs())
}

// @Summary		Get server configs (dev/test endpoint)
// @Description	Returns WireGuard server configs for the test panel account
// @Tags			Configs
// @Produce		json
// @Success		200	{array}	ConfigDTO
// @Failure		502	"PROVIDER_ERROR"
// @Router			/api/configs [get]
func getConfigs() fiber.Handler {
	return func(c fiber.Ctx) error {
		configs, err := fetchWireguardConfigs(testSubUser)
		if err != nil {
			log.Printf("getConfigs fetch configs error: %v", err)
			return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch WireGuard configs from provider.")
		}

		userInfo, err := fetchWireguardUser(testSubUser)
		if err != nil {
			log.Printf("getConfigs fetch user error: %v", err)
			return sendError(c, fiber.StatusBadGateway, "PROVIDER_ERROR", "Failed to fetch account info from provider.")
		}

		remDays := calcRemainingDays(userInfo.Expire)
		for i := range configs {
			configs[i].BytesTotal = userInfo.DataLimit
			configs[i].BytesUsed = userInfo.UsedTraffic
			configs[i].RemainingDays = remDays
		}

		return c.Status(fiber.StatusOK).JSON(configs)
	}
}

// --- Reusable Panel Client Methods (used by device_api.go & subscription_api.go) ---

func createWireguardUser(username string, dataLimit *int64, expireUnix *int64, deviceLimit int) error {
	payload := wireguardCreateUserReq{
		Username:               username,
		Status:                 "active",
		Expire:                 expireUnix,
		DataLimit:              dataLimit,
		DataLimitResetStrategy: "no_reset",
		DeviceLimit:            deviceLimit,
		Proxies:                map[string]any{"vless": map[string]any{}}, // required by panel even for WG
		Inbounds:               map[string]any{},
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	status, body, err := doWireguardRequest(http.MethodPost, "/api/user", raw)
	if err != nil {
		return err
	}
	if status == http.StatusOK || status == http.StatusCreated || status == http.StatusConflict {
		return nil
	}
	return fmt.Errorf("panel create user failed (%d): %s", status, string(body))
}

func fetchWireguardConfigs(username string) ([]ConfigDTO, error) {
	endpoints, err := fetchWireguardEndpoints(username)
	if err != nil {
		return nil, err
	}

	resp := make([]ConfigDTO, len(endpoints))
	counts := make(map[string]int)

	for i, ep := range endpoints {
		iso := extractFlagISO(ep.Name)
		counts[iso]++

		country := countryNames[iso]
		if country == "" {
			country = iso
		}

		resp[i] = ConfigDTO{
			ID:           ep.ID,
			Name:         fmt.Sprintf("%s %02d", country, counts[iso]),
			Location:     iso,
			RouteType:    "relay",
			RouteAddress: ep.Address,
		}
	}

	var wg sync.WaitGroup
	for i, ep := range endpoints {
		wg.Add(1)
		go func(idx int, configURL string) {
			defer wg.Done()
			status, body, err := doWireguardRequest(http.MethodGet, configURL, nil)
			if err != nil || status != http.StatusOK {
				return
			}
			confText := string(body)
			if start := strings.Index(confText, "[Interface]"); start != -1 {
				confText = confText[start:]
			}
			resp[idx].Value = confText
		}(i, ep.ConfigURL)
	}
	wg.Wait()

	return resp, nil
}

func fetchWireguardEndpoints(username string) ([]wireguardEndpointDTO, error) {
	path := "/api/wg/user/" + username + "/configs"
	delays := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

	for attempt := 0; ; attempt++ {
		status, body, err := doWireguardRequest(http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		if status == http.StatusOK {
			var parsed wireguardConfigsDTO
			if err := json.Unmarshal(body, &parsed); err != nil {
				return nil, err
			}
			return parsed.Endpoints, nil
		}
		if status == http.StatusServiceUnavailable && attempt < len(delays) {
			time.Sleep(delays[attempt])
			continue
		}
		return nil, fmt.Errorf("panel endpoints failed (%d): %s", status, string(body))
	}
}

func fetchWireguardUser(username string) (*wireguardUserDTO, error) {
	status, body, err := doWireguardRequest(http.MethodGet, "/api/user/"+username, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("panel get user failed (%d): %s", status, string(body))
	}

	var parsed wireguardUserDTO
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func deleteWireguardUser(username string) error {
	status, body, err := doWireguardRequest(http.MethodDelete, "/api/user/"+username, nil)
	if err != nil {
		return err
	}
	if status == http.StatusOK || status == http.StatusNoContent || status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("panel delete user failed (%d): %s", status, string(body))
}

// --- Low-level HTTP & Helpers ---

func doWireguardRequest(method, path string, payload []byte) (int, []byte, error) {
	send := func(token string) (int, []byte, error) {
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequest(method, wireguardBaseURL+path, bodyReader)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()

		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, b, err
	}

	token, err := getWireguardToken(false)
	if err != nil {
		return 0, nil, err
	}

	status, body, err := send(token)
	if err != nil || status != http.StatusUnauthorized {
		return status, body, err
	}

	// Token expired: refresh once and retry
	token, err = getWireguardToken(true)
	if err != nil {
		return 0, nil, err
	}
	return send(token)
}

func getWireguardToken(forceRefresh bool) (string, error) {
	tokenMu.Lock()
	defer tokenMu.Unlock()

	if cachedToken != "" && !forceRefresh {
		return cachedToken, nil
	}

	form := url.Values{}
	form.Set("username", wireguardUser)
	form.Set("password", wireguardPass)

	resp, err := httpClient.PostForm(wireguardBaseURL+"/api/admin/token", form)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("panel auth failed (%d): %s", resp.StatusCode, string(b))
	}

	var data struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", err
	}

	cachedToken = data.AccessToken
	return cachedToken, nil
}

func calcRemainingDays(expireUnix *int64) int {
	if expireUnix == nil || *expireUnix == 0 {
		return 30
	}
	diff := time.Until(time.Unix(*expireUnix, 0)).Hours() / 24
	if diff <= 0 {
		return 0
	}
	return int(math.Ceil(diff))
}

func extractFlagISO(rawName string) string {
	runes := []rune(strings.TrimSpace(rawName))
	if len(runes) >= 2 &&
		runes[0] >= 0x1F1E6 && runes[0] <= 0x1F1FF &&
		runes[1] >= 0x1F1E6 && runes[1] <= 0x1F1FF {
		c1 := 'A' + (runes[0] - 0x1F1E6)
		c2 := 'A' + (runes[1] - 0x1F1E6)
		return string([]rune{c1, c2})
	}
	return "UN"
}
