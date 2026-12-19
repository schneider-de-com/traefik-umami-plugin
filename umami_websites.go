package traefik_umami_plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var hostnameLabelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var websiteUUIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
var umamiApiKeyPattern = regexp.MustCompile(`^umami_[A-Za-z0-9]+$`)

const websitePageSize = 100
const maxWebsitePages = 100
const websiteTimeout = 15 * time.Second
const initialWebsiteRetry = 2 * time.Second
const maxWebsiteRetry = time.Minute

// Separate the management client from unauthenticated collection.
var websiteClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Manual website IDs remain independent of the management API.
func validateWebsiteConfig(config *Config) error {
	automatic := config.WebsiteDomain != "" || config.WebsiteName != "" || config.UmamiTeamId != "" ||
		config.UmamiApiKeyEnv != "" || config.UmamiApiKeyFile != "" || config.CreateNewWebsites
	if !automatic {
		if config.WebsiteId == "" {
			return fmt.Errorf("missing websiteId or websiteDomain")
		}
		return nil
	}
	if config.WebsiteId != "" || config.WebsiteIdEnv != "" || config.WebsiteIdFile != "" {
		return fmt.Errorf("configure either websiteId or automatic website resolution")
	}
	if !strings.HasPrefix(config.UmamiHost, "https://") {
		return fmt.Errorf("automatic website resolution requires HTTPS even when allowInsecureHTTP is enabled")
	}
	if (config.UmamiApiKeyEnv == "") == (config.UmamiApiKeyFile == "") {
		return fmt.Errorf("configure exactly one umamiApiKeyEnv or umamiApiKeyFile")
	}
	config.WebsiteDomain = normalizeWebsiteDomain(config.WebsiteDomain)
	if len(config.WebsiteDomain) > 253 {
		return fmt.Errorf("invalid websiteDomain")
	}
	for _, label := range strings.Split(config.WebsiteDomain, ".") {
		if !hostnameLabelPattern.MatchString(label) {
			return fmt.Errorf("websiteDomain must be a hostname without scheme, port or path")
		}
	}
	if config.UmamiTeamId != "" && !websiteUUIDPattern.MatchString(config.UmamiTeamId) {
		return fmt.Errorf("invalid umamiTeamId")
	}
	config.UmamiTeamId = strings.ToLower(config.UmamiTeamId)
	config.WebsiteName = strings.TrimSpace(config.WebsiteName)
	if config.WebsiteName == "" {
		config.WebsiteName = config.WebsiteDomain
	}
	if len(config.WebsiteName) > 100 || strings.ContainsAny(config.WebsiteName, "\x00\r\n") {
		return fmt.Errorf("websiteName must be a single line of at most 100 bytes")
	}
	// Never implicitly track all hosts when provisioning one configured domain.
	if len(config.Domains) == 0 {
		config.Domains = []string{config.WebsiteDomain}
	}
	return nil
}

func normalizeWebsiteDomain(domain string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
}

type umamiWebsite struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Domain string `json:"domain"`
	TeamId string `json:"teamId,omitempty"`
}

type websitePage struct {
	Data     []umamiWebsite `json:"data"`
	Count    int            `json:"count"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
}

// Initialize independently of Traefik's router construction. A single worker
// per middleware retries with bounded backoff and stops on router replacement.
func (h *PluginHandler) initializeWebsite(ctx context.Context) {
	defer close(h.websiteInitDone)
	delay := initialWebsiteRetry
	lastError := ""
	for ctx.Err() == nil {
		websiteId, err := resolveWebsite(ctx, &h.config)
		if err == nil {
			config := h.config
			config.WebsiteId = websiteId
			var script string
			script, err = buildUmamiScript(ctx, &config)
			if err == nil {
				if ctx.Err() != nil {
					return
				}
				// Closing websiteInitDone publishes both fields to ServeHTTP.
				h.config.WebsiteId = websiteId
				h.scriptHtml = script
				h.log("Umami website resolved; tracking enabled")
				return
			}
			err = fmt.Errorf("could not load Umami script")
		}
		if ctx.Err() != nil {
			return
		}
		if message := err.Error(); message != lastError {
			h.log(message + "; tracking pending, will retry")
			lastError = message
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > maxWebsiteRetry {
			delay = maxWebsiteRetry
		}
	}
}

// While initialization is pending, or after cancellation without a website,
// requests go directly to the application. No request waits for Umami.
func (h *PluginHandler) trackingReady() bool {
	if !h.configIsValid {
		return false
	}
	if h.websiteInitDone == nil {
		return true
	}
	select {
	case <-h.websiteInitDone:
		return h.config.WebsiteId != ""
	default:
		return false
	}
}

// resolveWebsite is called only on initialization, before script generation.
// The key stays local to the management calls and is never part of Config.
func resolveWebsite(ctx context.Context, config *Config) (string, error) {
	key, err := resolveConfigValue("", config.UmamiApiKeyEnv, config.UmamiApiKeyFile)
	if err != nil {
		return "", fmt.Errorf("umamiApiKey: %w", err)
	}
	if !umamiApiKeyPattern.MatchString(key) {
		return "", fmt.Errorf("invalid Umami API key format")
	}
	ctx, cancel := context.WithTimeout(ctx, websiteTimeout)
	defer cancel()

	id, err := findWebsite(ctx, config, key)
	if err != nil || id != "" {
		return id, err
	}
	if !config.CreateNewWebsites {
		return "", fmt.Errorf("configured website does not exist; enable createNewWebsites to create it")
	}

	// Umami accepts a caller-supplied UUID. Derive a stable one from the
	// actual owner/team and domain, so concurrent instances cannot create
	// different IDs even when both observe a missing website.
	scope := "team:" + config.UmamiTeamId
	if config.UmamiTeamId == "" {
		var account struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		if err := websiteAPI(ctx, config, key, http.MethodGet, "/api/me", nil, nil, &account); err != nil {
			return "", err
		}
		if !websiteUUIDPattern.MatchString(account.User.ID) {
			return "", fmt.Errorf("invalid Umami account response")
		}
		scope = "user:" + strings.ToLower(account.User.ID)
	}
	candidate := umamiWebsite{
		ID: stableWebsiteId(scope, config.WebsiteDomain), Name: config.WebsiteName,
		Domain: config.WebsiteDomain, TeamId: config.UmamiTeamId,
	}
	var created umamiWebsite
	// On a conflict, timeout or unexpected response, reconcile once before
	// failing. Never retry a creation blindly or change/delete an existing site.
	creationErr := websiteAPI(ctx, config, key, http.MethodPost, "/api/websites", nil, candidate, &created)
	if creationErr == nil && strings.EqualFold(created.ID, candidate.ID) && matchesWebsite(created, config) {
		return strings.ToLower(created.ID), nil
	}
	id, err = findWebsite(ctx, config, key)
	if err == nil && id != "" {
		return id, nil
	}
	if creationErr != nil {
		return "", fmt.Errorf("website creation failed: %w", creationErr)
	}
	return "", fmt.Errorf("could not reconcile the created Umami website")
}

func stableWebsiteId(scope, domain string) string {
	sum := sha256.Sum256([]byte("traefik-umami-plugin/website/v1\x00" + scope + "\x00" + domain))
	// RFC 9562 custom UUID version 8, RFC variant.
	sum[6] = (sum[6] & 0x0f) | 0x80
	sum[8] = (sum[8] & 0x3f) | 0x80
	id := hex.EncodeToString(sum[:16])
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:32]
}

func matchesWebsite(site umamiWebsite, config *Config) bool {
	return normalizeWebsiteDomain(site.Domain) == config.WebsiteDomain && strings.EqualFold(site.TeamId, config.UmamiTeamId)
}

func findWebsite(ctx context.Context, config *Config, key string) (string, error) {
	endpoint := "/api/websites"
	if config.UmamiTeamId != "" {
		endpoint = "/api/teams/" + config.UmamiTeamId + "/websites"
	}
	var id string
	count, pageSize := -1, 0
	seen := make(map[string]bool)
	for page := 1; page <= maxWebsitePages; page++ {
		query := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(websitePageSize)},
			"search": {config.WebsiteDomain}, "orderBy": {"createdAt"}}
		result := websitePage{Count: -1}
		if err := websiteAPI(ctx, config, key, http.MethodGet, endpoint, query, nil, &result); err != nil {
			return "", err
		}
		if page == 1 {
			count, pageSize = result.Count, result.PageSize
		}
		if result.Data == nil || result.Page != page || result.Count != count || count < 0 ||
			result.PageSize != pageSize || pageSize < 1 || pageSize > websitePageSize || count > maxWebsitePages*pageSize {
			return "", fmt.Errorf("invalid or incomplete Umami website pagination")
		}
		remaining := count - (page-1)*pageSize
		expected := pageSize
		if remaining < expected {
			expected = remaining
		}
		if len(result.Data) != expected {
			return "", fmt.Errorf("incomplete Umami website list")
		}
		for _, site := range result.Data {
			siteId := strings.ToLower(site.ID)
			if !websiteUUIDPattern.MatchString(siteId) || seen[siteId] {
				return "", fmt.Errorf("invalid or duplicated Umami website ID in list")
			}
			seen[siteId] = true
			if !matchesWebsite(site, config) {
				continue
			}
			if id != "" {
				return "", fmt.Errorf("ambiguous or invalid existing Umami website; configure websiteId explicitly")
			}
			id = siteId
		}
		if remaining <= pageSize {
			return id, nil
		}
	}
	return "", fmt.Errorf("Umami website list exceeds the pagination limit")
}

// Only the documented management endpoints are reachable here. Never forward
// browser request headers, follow redirects or include response bodies in logs.
func websiteAPI(ctx context.Context, config *Config, key, method, endpoint string, query url.Values, body, result interface{}) error {
	teamEndpoint := "/api/teams/" + config.UmamiTeamId + "/websites"
	allowed := method == http.MethodGet && (endpoint == "/api/websites" || endpoint == "/api/me" ||
		(websiteUUIDPattern.MatchString(config.UmamiTeamId) && endpoint == teamEndpoint)) ||
		method == http.MethodPost && endpoint == "/api/websites"
	if !allowed || !strings.HasPrefix(config.UmamiHost, "https://") {
		return fmt.Errorf("invalid Umami management destination")
	}
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("could not encode Umami management request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, config.UmamiHost+endpoint, bytes.NewReader(data))
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Hostname() == "" || req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return fmt.Errorf("invalid Umami management destination")
	}
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := websiteClient.Do(req)
	if err != nil {
		return fmt.Errorf("Umami management request failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Umami management request failed with status %d", res.StatusCode)
	}
	data, err = io.ReadAll(io.LimitReader(res.Body, maxForwardResponse+1))
	if err != nil || len(data) > maxForwardResponse || json.Unmarshal(data, result) != nil {
		return fmt.Errorf("invalid Umami management response")
	}
	return nil
}
