package traefik_umami_plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testConfig() *Config {
	config := CreateConfig()
	config.UmamiHost = "http://localhost:3000"
	config.AllowInsecureHTTP = true
	config.WebsiteId = "test-website"
	return config
}

func makeHandler(t *testing.T, config *Config, next http.Handler) http.Handler {
	t.Helper()
	handler, err := New(context.Background(), next, config, "test")
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestInjectionAndPassThrough(t *testing.T) {
	tests := []struct {
		name, method, accept, contentType, encoding, body string
		status                                            int
		upgrade, flush, inject                            bool
	}{
		{"html", "GET", "text/html", "text/html; charset=UTF-8", "", "<body>ok</BODY>", 200, false, false, true},
		{"no closing tag", "GET", "text/html", "text/html", "", "<body>ok", 200, false, false, false},
		{"json response", "GET", "text/html", "application/json", "", "{}", 200, false, false, false},
		{"redirect", "GET", "text/html", "text/html", "", "<body>ok</body>", 302, false, false, false},
		{"error", "GET", "text/html", "text/html", "", "<body>ok</body>", 500, false, false, false},
		{"compressed", "GET", "text/html", "text/html", "gzip", "<body>ok</body>", 200, false, false, false},
		{"POST", "POST", "text/html", "text/html", "", "<body>ok</body>", 200, false, false, false},
		{"websocket", "GET", "text/html", "text/html", "", "<body>ok</body>", 200, true, false, false},
		{"stream", "GET", "text/html", "text/html", "", "<body>ok</body>", 200, false, true, false},
		{"API request", "GET", "application/json", "text/html", "", "<body>ok</body>", 200, false, false, false},
		{"oversize", "GET", "text/html", "text/html", "", strings.Repeat("x", maxHTMLSize+1) + "</body>", 200, false, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			handler := makeHandler(t, testConfig(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if tc.inject && r.Header.Get("Accept-Encoding") != "identity" {
					t.Error("upstream encoding not disabled")
				}
				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("Content-Length", fmt.Sprint(len(tc.body)))
				w.Header().Set("ETag", "original")
				w.Header().Add("Set-Cookie", "a=1")
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.WriteHeader(tc.status)
				if tc.flush {
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			req := httptest.NewRequest(tc.method, "http://example.test/", nil)
			req.Header.Set("Accept", tc.accept)
			req.Header.Set("Accept-Encoding", "gzip")
			if tc.upgrade {
				req.Header.Set("Upgrade", "websocket")
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if calls != 1 || rr.Code != tc.status {
				t.Fatalf("calls=%d status=%d", calls, rr.Code)
			}
			if req.Header.Get("Accept-Encoding") != "gzip" {
				t.Error("original request was modified")
			}
			if len(rr.Header().Values("Set-Cookie")) != 1 {
				t.Error("duplicate response header")
			}
			if tc.inject {
				if !strings.Contains(rr.Body.String(), "/_umami/script.js") ||
					rr.Header().Get("Content-Length") != fmt.Sprint(rr.Body.Len()) ||
					rr.Header().Get("ETag") != "" {
					t.Error("injection or response headers incorrect")
				}
			} else if rr.Body.String() != tc.body {
				t.Error("pass-through body changed")
			}
		})
	}
}

func TestInvalidConfigFailsOpen(t *testing.T) {
	config := testConfig()
	config.ForwardPath = "x["
	handler := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest("GET", "http://example.test/", nil))
	if rr.Body.String() != "ok" {
		t.Fatal("application unavailable")
	}
}

func TestForwardingSecurity(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		for _, name := range []string{"Cookie", "Authorization", "Referer", "X-Forwarded-Uri", "X-Api-Key"} {
			if r.Header.Get(name) != "" {
				t.Errorf("forwarded %s", name)
			}
		}
		if r.Header.Get("X-Umami-Client-IP") == "203.0.113.99" {
			t.Error("accepted spoofed IP")
		}
		if r.URL.Path != "/api/send" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "secret") {
			t.Error("URL query leaked")
		}
		if strings.Contains(string(body), "spoofed") || strings.Contains(string(body), "203.0.113.99") {
			t.Error("client visitor override accepted")
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("content type")
		}
		w.Header().Set("Set-Cookie", "injected=1")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	config := testConfig()
	config.UmamiHost = server.URL
	handler := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "application")
	}))
	payload := `{"type":"event","payload":{"website":"test-website","url":"/view?token=secret#secret","referrer":"https://example.test/?secret","name":"dashboard_view","ip":"203.0.113.99","userAgent":"spoofed","data":{"viewport":"800x600"}}}`
	for _, tc := range []struct {
		method, path, body, origin string
		status                     int
	}{
		{"POST", "/_umami/api/send", payload, "http://example.test", 200},
		{"GET", "/_umami/api/send", "", "", 405},
		{"POST", "/_umami/script.js", "", "", 405},
		{"POST", "/_umami/api/send", payload, "https://other.test", 403},
		{"POST", "/_umami/api/send", strings.Repeat("x", maxForwardBody+1), "", 413},
		{"POST", "/_umami/api/send", strings.Replace(payload, "test-website", "other", 1), "", 400},
		{"GET", "/prefix/_umami/script.js", "", "", 200},
		{"GET", "/_umami/script.js/extra", "", "", 200},
	} {
		req := httptest.NewRequest(tc.method, "http://example.test"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Cookie", "secret")
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Referer", "https://example.test/?secret")
		req.Header.Set("X-Forwarded-Uri", "/secret")
		req.Header.Set("X-Api-Key", "secret")
		req.Header.Set("X-Umami-Client-IP", "203.0.113.99")
		req.Header.Set("X-Forwarded-For", "203.0.113.99")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != tc.status {
			t.Errorf("%s %s: %d != %d", tc.method, tc.path, rr.Code, tc.status)
		}
		if rr.Header().Get("Set-Cookie") != "" {
			t.Error("analytics cookie leaked")
		}
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("unexpected analytics requests: %d", atomic.LoadInt32(&calls))
	}
}

func TestScriptAndPrivacy(t *testing.T) {
	config := testConfig()
	config.WebsiteId = "'><img src=x>"
	config.TrackViewport = true
	config.TrackPaths = []string{"/dashboard"}
	s, err := buildUmamiScript(context.Background(), config)
	if err != nil || strings.Contains(s, "<img") ||
		!strings.Contains(s, "client.js") || !strings.Contains(s, "data-auto-track='false'") {
		t.Fatal("unsafe or incomplete script tag", err)
	}
	data, err := cleanTrackingBody([]byte(`{"type":"event","payload":{"website":"test-website","url":"/a?secret=x","name":"page_view","data":{"a":1}}}`), testConfig(), "example.test")
	if err != nil || bytes.Contains(data, []byte("secret")) || !json.Valid(data) {
		t.Fatal("invalid sanitized body", err)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var called int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.StoreInt32(&called, 1) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, 302)
	}))
	defer server.Close()
	config := testConfig()
	config.UmamiHost = server.URL
	handler := makeHandler(t, config, http.NotFoundHandler())
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest("GET", "http://example.test/_umami/script.js", nil))
	if atomic.LoadInt32(&called) != 0 || rr.Code != 502 {
		t.Fatal("redirect escaped configured upstream")
	}
}

func TestDocumentAndPrivacy(t *testing.T) {
	config := testConfig()
	config.DoNotTrack = true
	config.TrackViewport = true
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><script>var x='</body>';</script></body></html>")
	})
	handler := makeHandler(t, config, next)
	req := httptest.NewRequest("GET", "http://example.test/", nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !strings.Contains(rr.Body.String(), "var x='</body>';</script>") ||
		!strings.Contains(rr.Body.String(), "client.js") {
		t.Fatal("injection damaged original script")
	}
	req.Header.Set("DNT", "1")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if strings.Contains(rr.Body.String(), "client.js") {
		t.Fatal("DNT ignored")
	}
}

func TestServerSideTracking(t *testing.T) {
	received := make(chan map[string]interface{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("server tracking forwarded credentials")
		}
		var payload SendBody
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Payload.Url != "/page" || payload.Payload.Referer != "https://ref.test/" {
			t.Errorf("unexpected payload: %+v", payload)
		}
		raw, _ := json.Marshal(payload)
		var data map[string]interface{}
		_ = json.Unmarshal(raw, &data)
		received <- data
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	config := testConfig()
	config.UmamiHost = server.URL
	config.ScriptInjection = false
	config.ServerSideTracking = true
	config.DoNotTrack = true
	handler := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	req := httptest.NewRequest("GET", "http://example.test/page?token=secret", nil)
	req.Header.Set("Referer", "https://ref.test/?secret=1")
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Cookie", "session=secret")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	select {
	case data := <-received:
		payload := data["payload"].(map[string]interface{})
		if _, ok := payload["referrer"]; !ok {
			t.Error("wrong referrer JSON field")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event was not sent")
	}
	req.Header.Set("DNT", "1")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	select {
	case <-received:
		t.Fatal("DNT ignored by server tracking")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestSourceModeAndFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, "window.umami={};")
	}))
	defer server.Close()
	config := testConfig()
	config.ScriptInjectionMode = SIModeSource
	config.UmamiHost = server.URL
	script, err := buildUmamiScript(context.Background(), config)
	if err != nil || !strings.Contains(script, "window.umami={};") {
		t.Fatal("source mode not working", err)
	}
	config.EvadeGoogleTagManager = true
	script, err = buildUmamiScript(context.Background(), config)
	if err != nil || !strings.Contains(script, "el.textContent") {
		t.Fatal("source mode compatibility", err)
	}
	config.UmamiHost = "http://127.0.0.1:1"
	handler := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "application")
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest("GET", "http://example.test/", nil))
	if rr.Body.String() != "application" {
		t.Fatal("source failure broke application")
	}
}

func TestForwardIPAndCapacity(t *testing.T) {
	config := testConfig()
	req := httptest.NewRequest("GET", "http://example.test/", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.1, 192.0.2.1")
	headers := make(http.Header)
	writeClientIP(headers, req, config)
	if headers.Get("X-Umami-Client-IP") != "192.0.2.1" {
		t.Fatal("untrusted address accepted")
	}
	config.TrustForwardedFor = true
	config.TrustedProxyCIDRs = []string{"192.0.2.0/24"}
	writeClientIP(headers, req, config)
	if headers.Get("X-Umami-Client-IP") != "203.0.113.1" {
		t.Fatal("trusted address not used")
	}
	handler := makeHandler(t, config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<body>app</body>")
	})).(*PluginHandler)
	for i := 0; i < cap(handler.forwardSlots); i++ {
		handler.forwardSlots <- struct{}{}
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest("GET", "http://example.test/_umami/script.js", nil))
	if rr.Code != 503 {
		t.Fatal("unbounded forwarding")
	}
	for i := 0; i < cap(handler.injectionSlots); i++ {
		handler.injectionSlots <- struct{}{}
	}
	rr = httptest.NewRecorder()
	req.Header.Set("Accept", "text/html")
	handler.ServeHTTP(rr, req)
	if rr.Body.String() != "<body>app</body>" {
		t.Fatal("application unavailable at injection capacity")
	}
}

func TestForwardResponseLimits(t *testing.T) {
	for _, tc := range []struct {
		status            int
		contentType, body string
		expected          int
	}{
		{200, "text/html", "<body>not JS</body>", 502},
		{200, "application/javascript", strings.Repeat("x", maxForwardResponse+1), 502},
		{500, "application/javascript", "bad", 502},
		{200, "text/javascript", "window.umami={};", 200},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.contentType)
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		config := testConfig()
		config.UmamiHost = server.URL
		rr := httptest.NewRecorder()
		makeHandler(t, config, http.NotFoundHandler()).ServeHTTP(rr, httptest.NewRequest("GET", "http://example.test/_umami/script.js", nil))
		server.Close()
		if rr.Code != tc.expected {
			t.Errorf("status: %d != %d", rr.Code, tc.expected)
		}
	}
}
