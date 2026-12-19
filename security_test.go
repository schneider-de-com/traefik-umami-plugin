package traefik_umami_plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScriptIntegrity(t *testing.T) {
	script := "window.umami={};"
	sum := sha256.Sum256([]byte(script))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, script)
	}))
	defer server.Close()
	config := testConfig()
	config.UmamiHost = server.URL
	config.ScriptSHA256 = hex.EncodeToString(sum[:])
	req := httptest.NewRequest("GET", "http://example.test/_umami/script.js", nil)
	for _, mismatch := range []bool{false, true} {
		if mismatch {
			config.ScriptSHA256 = strings.Repeat("0", 64)
		}
		handler := makeHandler(t, config, http.NotFoundHandler())
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if (!mismatch && rr.Code != 200) || (mismatch && rr.Code != 502) {
			t.Fatalf("unexpected digest result: %d", rr.Code)
		}
		_, err := downloadScript(config, context.Background())
		if (err != nil) != mismatch {
			t.Fatalf("inline digest: %v", err)
		}
	}
	config.AllowInsecureHTTP = false
	if validateConfig(config) == nil {
		t.Fatal("unapproved HTTP permitted")
	}
}

func viewportBody(name, route, extra string) []byte {
	return []byte(fmt.Sprintf(`{"type":"event","payload":{"website":"test-website","name":%q,"url":%q,"title":"sensitive","id":"spoof","data":{"viewport_width":800,"viewport_height":600%s}}}`, name, route, extra))
}

func TestViewportPayloadValidation(t *testing.T) {
	config := testConfig()
	config.TrackViewport = true
	config.TrackPaths = []string{"/dashboard"}
	config.ExcludePaths = []string{"/dashboard/private"}
	for _, tc := range []struct {
		name, path, extra string
		valid             bool
	}{
		{"page_view", "/dashboard/home", `,"navigation_type":"initial"`, true},
		{"page_view", "/dashboard-other", `,"navigation_type":"initial"`, false},
		{"page_view", "/dashboard/private", `,"navigation_type":"initial"`, false},
		{"page_view", "/dashboard/%2fprivate", `,"navigation_type":"initial"`, false},
		{"page_view", "/dashboard/../private", `,"navigation_type":"initial"`, false},
		{"page_view", "https://example.test/dashboard", `,"navigation_type":"initial"`, false},
		{"page_view", "/dashboard/home", `,"navigation_type":"initial","secret":"token"`, false},
		{"page_view", "/dashboard/home", `,"navigation_type":"initial","device_id":"spoof"`, false},
		{"viewport_change", "/dashboard/home", "", true},
		{"visible_duration", "/dashboard/home", `,"visible_ms":1000`, true},
		{"visible_duration", "/dashboard/home", `,"visible_ms":999999999`, false},
		{"arbitrary", "/dashboard/home", "", false},
	} {
		got, err := cleanTrackingBody(viewportBody(tc.name, tc.path, tc.extra), config, "example.test")
		if (err == nil) != tc.valid {
			t.Errorf("%s %s: %v", tc.name, tc.path, err)
		}
		if tc.valid && (!json.Valid(got) || strings.Contains(string(got), "sensitive") || strings.Contains(string(got), "spoof") ||
			!strings.Contains(string(got), `"breakpoint":"medium"`) || !strings.Contains(string(got), `"viewport":"800x600"`) || !strings.Contains(string(got), `"dashboard_path":"`)) {
			t.Errorf("wrong canonical payload: %s", got)
		}
	}
}

func TestAmbiguousHTML(t *testing.T) {
	for _, original := range []string{
		"<body><script>var x='</body>",
		"<body><!-- </body>",
		"<body><textarea></body>",
		"<body><input value='x></body>",
		"<body><script>var x='</scriptNotATag>';</body>",
		"<body>ok</body><!-- trailing comment -->",
	} {
		if got := regexReplaceSingle([]byte(original), insertBeforeRegex, "<script></script>"); string(got) != original {
			t.Errorf("ambiguous response modified: %s", got)
		}
	}
}

func TestTrustedProxyBoundary(t *testing.T) {
	config := testConfig()
	config.TrustForwardedFor = true
	config.TrustedProxyCIDRs = []string{"192.0.2.0/24"}
	req := httptest.NewRequest("GET", "http://example.test/", nil)
	req.RemoteAddr = "192.0.2.2:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.99, 198.51.100.10, 192.0.2.1")
	headers := make(http.Header)
	writeClientIP(headers, req, config)
	if headers.Get("X-Umami-Client-IP") != "198.51.100.10" {
		t.Fatal("trusted spoofed leftmost address")
	}
	req.RemoteAddr = "198.51.100.1:1234"
	writeClientIP(headers, req, config)
	if headers.Get("X-Umami-Client-IP") != "198.51.100.1" {
		t.Fatal("untrusted proxy accepted")
	}
}

func FuzzCleanTrackingBody(f *testing.F) {
	f.Add(string(viewportBody("page_view", "/dashboard/home", `,"navigation_type":"initial"`)))
	f.Add("{")
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > maxForwardBody {
			return
		}
		config := testConfig()
		config.TrackViewport = true
		config.TrackPaths = []string{"/dashboard"}
		out, err := cleanTrackingBody([]byte(input), config, "example.test")
		if err == nil && !json.Valid(out) {
			t.Fatal("invalid forwarded JSON")
		}
	})
}

func FuzzHTMLInjection(f *testing.F) {
	f.Add("<html><body></body></html>")
	f.Add("<body><!-- </body>")
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > maxHTMLSize {
			return
		}
		out := regexReplaceSingle([]byte(input), insertBeforeRegex, "marker")
		if len(out) != len(input) && len(out) != len(input)+6 {
			t.Fatal("unexpected response size")
		}
	})
}

func TestCanonicalPathAndMetadata(t *testing.T) {
	config := testConfig()
	config.TrackViewport = true
	config.TrackPaths = []string{"/dashboard"}
	config.ExcludePaths = []string{"/dashboard/%70rivate"}
	if err := validateConfig(config); err != nil {
		t.Fatal(err)
	}
	if _, err := cleanTrackingBody(viewportBody("page_view", "/dashboard/private", `,"navigation_type":"initial"`), config, "example.test"); err == nil {
		t.Fatal("encoded exclusion bypassed")
	}
	body := viewportBody("page_view", "/dashboard/home", `,"navigation_type":"initial","screen":"1920x1080"`)
	body = []byte(strings.Replace(string(body), `"title":"sensitive"`, `"language":"private string","screen":"old screen"`, 1))
	if _, err := cleanTrackingBody(body, config, "example.test"); err == nil {
		t.Fatal("arbitrary language accepted")
	}
	body = []byte(strings.Replace(string(body), "private string", "de-DE", 1))
	got, err := cleanTrackingBody(body, config, "example.test")
	if err != nil || strings.Contains(string(got), "old screen") || !strings.Contains(string(got), `"screen":"1920x1080"`) || !strings.Contains(string(got), `"dashboard_path":"/dashboard/home"`) {
		t.Fatalf("inconsistent screen metadata: %s (%v)", got, err)
	}
}

func TestServerTrackingRejectsOtherDestination(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected request to unconfigured destination")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	config := testConfig()
	req, err := http.NewRequest(http.MethodPost, target.URL+"/api/send", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sendTrackingRequest(req, config); err == nil || err.Error() != "invalid tracking destination" {
		t.Fatalf("unexpected result: %v", err)
	}
}
