package traefik_umami_plugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testOwnerId = "00000000-0000-4000-8000-000000000010"
const testTeamId = "00000000-0000-4000-8000-000000000020"

func testProvisionConfig(t *testing.T, handler http.HandlerFunc) (*Config, string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	originalClient := websiteClient
	client := *originalClient
	client.Transport = server.Client().Transport
	websiteClient = &client
	t.Cleanup(func() {
		websiteClient = originalClient
		server.Close()
	})
	var randomBytes [16]byte
	if _, err := rand.Read(randomBytes[:]); err != nil {
		t.Fatal(err)
	}
	key := "umami_" + hex.EncodeToString(randomBytes[:])
	t.Setenv("TEST_UMAMI_API_KEY", key)
	config := CreateConfig()
	config.UmamiHost = server.URL
	config.WebsiteDomain = "dashboard.example"
	config.WebsiteName = "Dashboards"
	config.UmamiApiKeyEnv = "TEST_UMAMI_API_KEY"
	return config, key
}

func replyJSON(w http.ResponseWriter, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func provisionApp(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	_, _ = io.WriteString(w, "<body>ok</body>")
}

func provisionHTML(handler http.Handler, host, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "http://"+host+path, nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func TestWebsiteProvisionAndReuse(t *testing.T) {
	var mu sync.Mutex
	var websites []umamiWebsite
	var created int
	var key string
	config, apiKey := testProvisionConfig(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Cookie") != "" {
			t.Error("management authentication incorrect")
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/api/websites" && r.Method == http.MethodGet:
			data := append([]umamiWebsite{}, websites...)
			replyJSON(w, websitePage{Data: data, Count: len(data), Page: 1, PageSize: websitePageSize})
		case r.URL.Path == "/api/me" && r.Method == http.MethodGet:
			replyJSON(w, map[string]interface{}{"user": map[string]string{"id": testOwnerId}})
		case r.URL.Path == "/api/websites" && r.Method == http.MethodPost:
			var site umamiWebsite
			if json.NewDecoder(r.Body).Decode(&site) != nil || site.Domain != "dashboard.example" || site.Name != "Dashboards" || site.TeamId != "" ||
				site.ID != stableWebsiteId("user:"+testOwnerId, site.Domain) {
				t.Error("invalid creation data")
				w.WriteHeader(400)
				return
			}
			if len(websites) != 0 {
				w.WriteHeader(409)
				return
			}
			created++
			websites = append(websites, site)
			replyJSON(w, site)
		default:
			t.Error("unexpected management endpoint")
			w.WriteHeader(404)
		}
	})
	mu.Lock()
	key = apiKey
	mu.Unlock()
	config.CreateNewWebsites = true
	config.WebsiteDomain = "Dashboard.Example."
	config.TrackViewport = true
	// Two routers or replicas may initialize concurrently with the same owner.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, err := New(context.Background(), http.HandlerFunc(provisionApp), config, "test")
			if err != nil || !h.(*PluginHandler).configIsValid {
				t.Error("automatic website could not be resolved")
				return
			}
			body := provisionHTML(h, "dashboard.example", "/").Body.String()
			if !strings.Contains(body, stableWebsiteId("user:"+testOwnerId, "dashboard.example")) || strings.Contains(body, key) {
				t.Error("wrong website ID or key leaked to HTML")
			}
			if provisionHTML(h, "unrelated.example", "/").Body.String() != "<body>ok</body>" {
				t.Error("unconfigured host tracked")
			}
		}()
	}
	wg.Wait()
	// Restart, now lookup-only; file-based key uses the same website.
	config.CreateNewWebsites = false
	config.UmamiApiKeyEnv = ""
	config.UmamiApiKeyFile = configSourceFile(t, key+"\n")
	h := makeHandler(t, config, http.HandlerFunc(provisionApp)).(*PluginHandler)
	mu.Lock()
	numCreated := created
	mu.Unlock()
	if !h.configIsValid || h.config.WebsiteId != stableWebsiteId("user:"+testOwnerId, "dashboard.example") || numCreated != 1 || config.WebsiteId != "" || len(config.Domains) != 0 {
		t.Fatal("website not reused, duplicate created or caller configuration mutated")
	}
	// A management endpoint is never forwarded through the public middleware.
	req := httptest.NewRequest(http.MethodPost, "http://dashboard.example/_umami/api/websites", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Body.String() != "<body>ok</body>" {
		t.Fatal("public management route was forwarded instead of reaching the application")
	}
}

func TestWebsiteTeamPagination(t *testing.T) {
	const wanted = "00000000-0000-4000-8000-000000000099"
	var mu sync.Mutex
	var pages []int
	config, _ := testProvisionConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/teams/"+testTeamId+"/websites" || r.URL.Query().Get("search") != "dashboard.example" {
			t.Error("unexpected team request")
			w.WriteHeader(400)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		mu.Lock()
		pages = append(pages, page)
		mu.Unlock()
		data := []umamiWebsite{{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", page), Domain: "other.example", TeamId: testTeamId}}
		if page == 3 {
			data[0] = umamiWebsite{ID: wanted, Domain: "dashboard.example", TeamId: testTeamId}
		}
		replyJSON(w, websitePage{Data: data, Count: 3, Page: page, PageSize: 1})
	})
	config.UmamiTeamId = testTeamId
	h := makeHandler(t, config, http.HandlerFunc(provisionApp)).(*PluginHandler)
	mu.Lock()
	numPages := len(pages)
	mu.Unlock()
	if !h.configIsValid || h.config.WebsiteId != wanted || numPages != 3 {
		t.Fatal("team website was not found on later page")
	}
}

func TestWebsiteProvisionFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		respond func(http.ResponseWriter, *http.Request)
	}{
		{"unauthorized", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }},
		{"missing lookup-only", func(w http.ResponseWriter, r *http.Request) {
			replyJSON(w, websitePage{Data: []umamiWebsite{}, Page: 1, PageSize: websitePageSize})
		}},
		{"malformed list", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"data":[],"page":1,"pageSize":100}`)
		}},
		{"incomplete list", func(w http.ResponseWriter, r *http.Request) {
			replyJSON(w, websitePage{Data: []umamiWebsite{}, Count: 1, Page: 1, PageSize: websitePageSize})
		}},
		{"duplicate domain", func(w http.ResponseWriter, r *http.Request) {
			replyJSON(w, websitePage{Data: []umamiWebsite{{ID: testTeamId, Domain: "dashboard.example"}, {ID: testOwnerId, Domain: "dashboard.example"}}, Count: 2, Page: 1, PageSize: websitePageSize})
		}},
		{"too large", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat("x", maxForwardResponse+1))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, _ := testProvisionConfig(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/websites" {
					t.Error("website creation attempted after failed lookup")
				}
				tc.respond(w, r)
			})
			config.CreateNewWebsites = tc.name != "missing lookup-only"
			h := makeHandler(t, config, http.HandlerFunc(provisionApp)).(*PluginHandler)
			if h.configIsValid || provisionHTML(h, "dashboard.example", "/").Body.String() != "<body>ok</body>" {
				t.Fatal("invalid provision did not fail open for app traffic")
			}
		})
	}
}

func TestWebsiteManagementRedirectNotFollowed(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirected API key to another server")
	}))
	defer target.Close()
	config, _ := testProvisionConfig(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	h := makeHandler(t, config, http.HandlerFunc(provisionApp)).(*PluginHandler)
	if h.configIsValid {
		t.Fatal("redirect accepted")
	}
}

func TestWebsiteConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Config)
	}{
		{"manual and auto", func(c *Config) { c.WebsiteId = testOwnerId }},
		{"missing key", func(c *Config) { c.UmamiApiKeyEnv = "" }},
		{"conflicting key sources", func(c *Config) { c.UmamiApiKeyFile = "/run/secrets/key" }},
		{"missing domain", func(c *Config) { c.WebsiteDomain = "" }},
		{"wildcard domain", func(c *Config) { c.WebsiteDomain = "*.example" }},
		{"non-host domain", func(c *Config) { c.WebsiteDomain = "https://example.test/a" }},
		{"invalid team", func(c *Config) { c.UmamiTeamId = "../websites" }},
		{"HTTP even with opt-in", func(c *Config) { c.UmamiHost = "http://analytics.example"; c.AllowInsecureHTTP = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := CreateConfig()
			config.UmamiHost = "https://analytics.example"
			config.WebsiteDomain = "dashboard.example"
			config.UmamiApiKeyEnv = "TEST_UMAMI_API_KEY"
			tc.edit(config)
			if validateConfig(config) == nil {
				t.Fatal("invalid provision config accepted")
			}
		})
	}
}
