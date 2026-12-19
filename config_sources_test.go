package traefik_umami_plugin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func configSourceFile(t *testing.T, value string) string {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(filename, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestConfigSources(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, source := range []string{"direct", "env", "file"} {
		t.Run(source, func(t *testing.T) {
			config := CreateConfig()
			switch source {
			case "direct":
				config.UmamiHost = "analytics.example"
				config.WebsiteId = "test-website"
				config.ScriptSHA256 = digest
			case "env":
				t.Setenv("TEST_UMAMI_HOST", "analytics.example")
				t.Setenv("TEST_UMAMI_WEBSITE", "test-website")
				t.Setenv("TEST_UMAMI_DIGEST", digest)
				config.UmamiHostEnv = "TEST_UMAMI_HOST"
				config.WebsiteIdEnv = "TEST_UMAMI_WEBSITE"
				config.ScriptSHA256Env = "TEST_UMAMI_DIGEST"
			case "file":
				config.UmamiHostFile = configSourceFile(t, "analytics.example\n")
				config.WebsiteIdFile = configSourceFile(t, "test-website\r\n")
				config.ScriptSHA256File = configSourceFile(t, digest+"\n")
			}
			h := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<body>ok</body>")
			})).(*PluginHandler)
			if !h.configIsValid || h.config.UmamiHost != "https://analytics.example" || h.config.WebsiteId != "test-website" || h.config.ScriptSHA256 != digest {
				t.Fatal("resolved settings did not pass validation")
			}
			if source != "direct" && (config.UmamiHost != "" || config.WebsiteId != "" || config.ScriptSHA256 != "") {
				t.Fatal("caller configuration was mutated")
			}
			// No runtime lookup: the middleware uses the resolved snapshot.
			if source == "env" {
				t.Setenv("TEST_UMAMI_WEBSITE", "changed")
			}
			if source == "file" {
				if err := os.WriteFile(config.WebsiteIdFile, []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest("GET", "http://example.test/", nil)
			req.Header.Set("Accept", "text/html")
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if !strings.Contains(rr.Body.String(), "data-website-id='test-website'") || !strings.Contains(rr.Body.String(), "integrity='sha256-") {
				t.Fatal("resolved website or digest was not used for injection")
			}
			if strings.Contains(rr.Body.String(), "analytics.example") || strings.Contains(rr.Body.String(), "TEST_UMAMI_") || strings.Contains(rr.Body.String(), "/value") {
				t.Fatal("internal host or source reference leaked to HTML")
			}
		})
	}
}

func TestInvalidConfigSourcesFailOpen(t *testing.T) {
	t.Setenv("TEST_UMAMI_SOURCE_EMPTY", " \t\n")
	t.Setenv("TEST_UMAMI_SOURCE_VALUE", "test-website")
	t.Setenv("TEST_UMAMI_SOURCE_BAD_HOST", "https://user:private@example.test")
	t.Setenv("TEST_UMAMI_SOURCE_BAD_DIGEST", "invalid")
	t.Setenv("TEST_UMAMI_SOURCE_HTTP", "http://analytics.example")
	t.Setenv("TEST_UMAMI_SOURCE_MULTILINE", "first\nsecond")
	t.Setenv("TEST_UMAMI_SOURCE_TOO_LARGE", strings.Repeat("x", maxConfigSourceSize+1))
	tests := []struct {
		name string
		edit func(*Config)
	}{
		{"missing env", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdEnv = "TEST_UMAMI_SOURCE_UNSET_6F29" }},
		{"empty env", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdEnv = "TEST_UMAMI_SOURCE_EMPTY" }},
		{"direct and env", func(c *Config) { c.WebsiteIdEnv = "TEST_UMAMI_SOURCE_VALUE" }},
		{"direct and file", func(c *Config) { c.WebsiteIdFile = configSourceFile(t, "test") }},
		{"env and file", func(c *Config) {
			c.WebsiteId = ""
			c.WebsiteIdEnv = "TEST_UMAMI_SOURCE_VALUE"
			c.WebsiteIdFile = configSourceFile(t, "test")
		}},
		{"missing file", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdFile = filepath.Join(t.TempDir(), "missing") }},
		{"relative file", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdFile = "relative.txt" }},
		{"directory", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdFile = t.TempDir() }},
		{"empty file", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdFile = configSourceFile(t, "\n") }},
		{"large file", func(c *Config) {
			c.WebsiteId = ""
			c.WebsiteIdFile = configSourceFile(t, strings.Repeat("x", maxConfigSourceSize+1))
		}},
		{"large env", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdEnv = "TEST_UMAMI_SOURCE_TOO_LARGE" }},
		{"multiline env", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdEnv = "TEST_UMAMI_SOURCE_MULTILINE" }},
		{"multiline file", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdFile = configSourceFile(t, "first\nsecond") }},
		{"NUL in file", func(c *Config) { c.WebsiteId = ""; c.WebsiteIdFile = configSourceFile(t, "first\x00second") }},
		{"credentialed URL", func(c *Config) { c.UmamiHost = ""; c.UmamiHostEnv = "TEST_UMAMI_SOURCE_BAD_HOST" }},
		{"insecure URL", func(c *Config) {
			c.AllowInsecureHTTP = false
			c.UmamiHost = ""
			c.UmamiHostEnv = "TEST_UMAMI_SOURCE_HTTP"
		}},
		{"invalid digest", func(c *Config) { c.ScriptSHA256Env = "TEST_UMAMI_SOURCE_BAD_DIGEST" }},
		{"missing optional digest file", func(c *Config) { c.ScriptSHA256File = filepath.Join(t.TempDir(), "missing") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := testConfig()
			tc.edit(config)
			h := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<body>ok</body>")
			})).(*PluginHandler)
			if h.configIsValid {
				t.Fatal("invalid source enabled tracking")
			}
			for _, path := range []string{"/", "/_umami/script.js", "/_umami/api/send"} {
				req := httptest.NewRequest("GET", "http://example.test"+path, nil)
				req.Header.Set("Accept", "text/html")
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, req)
				if rr.Code != 200 || rr.Body.String() != "<body>ok</body>" {
					t.Fatal("invalid config did not pass application traffic through")
				}
			}
		})
	}
}

func TestConfigFileSymlink(t *testing.T) {
	filename := configSourceFile(t, "test-website\n")
	link := filepath.Join(t.TempDir(), "mounted-secret")
	if err := os.Symlink(filename, link); err != nil {
		t.Skip("symbolic links are not available")
	}
	value, err := resolveConfigValue("", "", link)
	if err != nil || value != "test-website" {
		t.Fatal("operator-managed file symlink was not resolved")
	}
}

func TestConfigSourceErrorsAreRedacted(t *testing.T) {
	config := CreateConfig()
	config.UmamiHostEnv = "TEST_UNSET_PRIVATE_REFERENCE_6F29"
	if err := resolveConfigSources(config); err == nil || strings.Contains(err.Error(), config.UmamiHostEnv) {
		t.Fatal("environment reference leaked in configuration error")
	}
	config.UmamiHostEnv = ""
	config.WebsiteIdFile = filepath.Join(t.TempDir(), "private-reference")
	if err := resolveConfigSources(config); err == nil || strings.Contains(err.Error(), "private-reference") {
		t.Fatal("file path leaked in configuration error")
	}
}
