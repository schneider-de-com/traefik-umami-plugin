package traefik_umami_plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var languagePattern = regexp.MustCompile(`^[A-Za-z]{1,8}(-[A-Za-z0-9]{1,8}){0,7}$`)
var displayPattern = regexp.MustCompile(`^[1-9][0-9]{0,4}x[1-9][0-9]{0,4}$`)
var deviceIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

const maxForwardBody = 64 * 1024
const maxForwardResponse = 2 * 1024 * 1024

// Shared bounded client: never follow redirects to other destinations.
var umamiClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func isUmamiForwardPath(req *http.Request, config *Config) (bool, string) {
	prefix := "/" + config.ForwardPath + "/"
	switch req.URL.EscapedPath() {
	case prefix + "script.js":
		return true, "script.js"
	case prefix + "api/send":
		return true, "api/send"
	case prefix + "client.js":
		if config.TrackViewport {
			return true, "client.js"
		}
	}
	return false, ""
}

func isJavaScript(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	return mediaType == "application/javascript" || mediaType == "text/javascript" ||
		mediaType == "application/x-javascript"
}

func cleanURL(value string) string {
	u, err := url.Parse(value)
	if err != nil {
		return ""
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	u.User = nil
	return u.String()
}

// Assign marshaled values separately for compatibility with the Traefik interpreter.
func jsonField(value interface{}) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

// Validate the payload against this middleware's website and drop URL secrets.
// Preserve Umami's other documented payload fields, including custom event data.
func cleanTrackingBody(body []byte, config *Config, hostname string) ([]byte, error) {
	var envelope struct {
		Type    string                     `json:"type"`
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Payload == nil {
		return nil, fmt.Errorf("invalid tracking payload")
	}
	if envelope.Type != "event" && envelope.Type != "identify" {
		return nil, fmt.Errorf("invalid tracking type")
	}
	var website string
	if err := json.Unmarshal(envelope.Payload["website"], &website); err != nil || website != config.WebsiteId {
		return nil, fmt.Errorf("invalid website")
	}
	// Do not accept client-supplied overrides of server-derived visitor information.
	for _, name := range []string{"ip", "userAgent", "browser", "os", "device", "timestamp"} {
		delete(envelope.Payload, name)
	}
	if hostname != "" {
		envelope.Payload["hostname"] = jsonField(parseDomainFromHost(hostname))
	}
	for _, name := range []string{"url", "referrer", "referer"} {
		if raw, ok := envelope.Payload[name]; ok {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, fmt.Errorf("invalid URL")
			}
			envelope.Payload[name] = jsonField(cleanURL(value))
		}
	}
	if config.TrackViewport {
		if err := cleanViewportPayload(envelope.Type, envelope.Payload, config); err != nil {
			return nil, err
		}
	}
	return json.Marshal(envelope)
}

func (h *PluginHandler) forwardToUmami(rw http.ResponseWriter, req *http.Request, pathAfter string) {
	if h.excluded(req) {
		if pathAfter == "api/send" {
			h.record(eventDropped)
		}
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	method := http.MethodGet
	if pathAfter == "api/send" {
		method = http.MethodPost
	}
	outcome := eventRejected
	if pathAfter == "api/send" {
		defer func() { h.record(outcome) }()
	} else if pathAfter == "script.js" {
		defer func() {
			if outcome != eventAccepted {
				h.record(scriptFailed)
			}
		}()
	}
	if req.Method != method {
		rw.Header().Set("Allow", method)
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if pathAfter == "client.js" {
		rw.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(rw, viewportScript)
		return
	}
	// Bound simultaneous analytics requests independently of application traffic.
	slots := h.forwardSlots
	if method == http.MethodPost {
		slots = h.sendSlots
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		outcome = eventDropped
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	var body io.Reader
	if method == http.MethodPost {
		if h.config.TrackViewport {
			contentType, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
			if contentType != "application/json" {
				rw.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
		}
		// Browser requests from other origins must not use this as a relay.
		if origin := req.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(u.Host, req.Host) ||
				(u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
		}
		if req.Header.Get("Sec-Fetch-Site") == "cross-site" || req.Header.Get("Sec-Fetch-Site") == "same-site" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		if req.ContentLength > maxForwardBody {
			rw.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if req.Body == nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		defer req.Body.Close()
		data, err := io.ReadAll(io.LimitReader(req.Body, maxForwardBody+1))
		if len(data) > maxForwardBody {
			rw.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		data, err = cleanTrackingBody(data, &h.config, req.Host)
		if err != nil {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		body = bytes.NewReader(data)
	}

	outcome = eventFailed
	proxyReq, err := http.NewRequestWithContext(req.Context(), method, h.config.UmamiHost+"/"+pathAfter, body)
	if err != nil {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	copyAnalyticsHeaders(proxyReq.Header, req.Header)
	if h.config.TrackViewport {
		proxyReq.Header.Del("X-Umami-Cache")
	}
	writeClientIP(proxyReq.Header, req, &h.config)
	if method == http.MethodPost {
		proxyReq.Header.Set("Content-Type", "application/json")
	}
	proxyRes, err := umamiClient.Do(proxyReq)
	if err != nil {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	defer proxyRes.Body.Close()
	if proxyRes.StatusCode < 200 || (proxyRes.StatusCode >= 300 && proxyRes.StatusCode < 400) {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	// Bound the response before committing headers; never forward cookies or
	// redirects from the analytics service onto the application origin.
	data, err := io.ReadAll(io.LimitReader(proxyRes.Body, maxForwardResponse+1))
	if err != nil || len(data) > maxForwardResponse {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	if pathAfter == "script.js" {
		if proxyRes.StatusCode != http.StatusOK || !isJavaScript(proxyRes.Header.Get("Content-Type")) || !validScriptDigest(data, &h.config) {
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		rw.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	} else {
		// Never serve active HTML from an upstream error on the app origin.
		mediaType, _, _ := mime.ParseMediaType(proxyRes.Header.Get("Content-Type"))
		if mediaType == "application/json" {
			rw.Header().Set("Content-Type", "application/json")
		} else {
			rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
	}
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	rw.Header().Set("Cache-Control", "no-store")
	if proxyRes.StatusCode >= 200 && proxyRes.StatusCode < 300 {
		outcome = eventAccepted
	}
	if proxyRes.StatusCode == http.StatusNoContent || proxyRes.StatusCode == http.StatusResetContent {
		rw.WriteHeader(proxyRes.StatusCode)
		return
	}
	rw.Header().Set("Content-Length", strconv.Itoa(len(data)))
	rw.WriteHeader(proxyRes.StatusCode)
	_, _ = rw.Write(data)
}

// Require a canonical application path; no absolute URLs or hidden path separators.
func trackingPath(value string) (string, error) {
	u, err := url.ParseRequestURI(value)
	if err != nil || u.IsAbs() || !strings.HasPrefix(value, "/") || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || strings.ContainsAny(u.Path, "\\?#") || len(value) > 500 ||
		strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") ||
		strings.Contains(u.Path, "//") || (u.Path != "/" && path.Clean(u.Path) != strings.TrimRight(u.Path, "/")) {
		return "", fmt.Errorf("invalid tracking path")
	}
	return path.Clean(u.Path), nil
}

// The viewport adapter has a deliberately small, documented event schema.
// Generic Umami mode retains its documented custom-event compatibility.
func cleanViewportPayload(kind string, payload map[string]json.RawMessage, config *Config) error {
	var name, rawPath string
	if kind != "event" || json.Unmarshal(payload["name"], &name) != nil || (name != config.TrackingEvent && name != "viewport_change" && name != "visible_duration") ||
		json.Unmarshal(payload["url"], &rawPath) != nil {
		return fmt.Errorf("invalid viewport event")
	}
	p, err := trackingPath(rawPath)
	if err != nil || (len(config.TrackPaths) > 0 && !pathMatches(p, config.TrackPaths)) || pathMatches(p, config.ExcludePaths) {
		return fmt.Errorf("excluded or invalid tracking path")
	}
	allowed := map[string]bool{"website": true, "hostname": true, "url": true, "name": true, "language": true, "screen": true, "data": true, "id": true}
	for key := range payload {
		if !allowed[key] {
			delete(payload, key)
		}
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(payload["data"], &data) != nil || data == nil {
		return fmt.Errorf("invalid event data")
	}
	for key, raw := range data {
		switch key {
		case "dashboard_path", "dashboard", "view", "viewport", "screen", "orientation", "device_id", "breakpoint", "navigation_type":
			var value string
			if json.Unmarshal(raw, &value) != nil || len(value) > 500 {
				return fmt.Errorf("invalid event data")
			}
			if (key == "viewport" || key == "screen") && !displayPattern.MatchString(value) {
				return fmt.Errorf("invalid display size")
			}
			if key == "orientation" && value != "portrait" && value != "landscape" {
				return fmt.Errorf("invalid orientation")
			}
			if key == "breakpoint" && value != "small" && value != "medium" && value != "large" && value != "extra_large" {
				return fmt.Errorf("invalid breakpoint")
			}
			if key == "navigation_type" && (name != config.TrackingEvent || (value != "initial" && value != "route" && value != "reload" && value != "back_forward" && value != "restore")) {
				return fmt.Errorf("invalid navigation type")
			}
			if key == "device_id" && (!config.TrackDeviceId || !deviceIDPattern.MatchString(value)) {
				return fmt.Errorf("invalid device ID")
			}
		case "viewport_width", "viewport_height", "pixel_ratio", "visible_ms":
			var value float64
			if json.Unmarshal(raw, &value) != nil || value <= 0 || value > 300000 {
				return fmt.Errorf("invalid event dimensions")
			}
			if key == "visible_ms" && name != "visible_duration" {
				return fmt.Errorf("invalid duration event")
			}
			if key != "visible_ms" && value > 32768 {
				return fmt.Errorf("invalid display dimensions")
			}
			if key == "pixel_ratio" && value > 16 {
				return fmt.Errorf("invalid pixel ratio")
			}
		default:
			return fmt.Errorf("unknown viewport property")
		}
	}
	if name == "visible_duration" && data["visible_ms"] == nil {
		return fmt.Errorf("missing duration")
	}
	if name == config.TrackingEvent && data["navigation_type"] == nil {
		return fmt.Errorf("missing navigation type")
	}
	// Derive route labels server-side instead of trusting arbitrary labels.
	segments := strings.Split(strings.Trim(p, "/"), "/")
	dashboard, view := segments[0], strings.Join(segments[1:], "/")
	if dashboard == "" {
		dashboard = "/"
	}
	if view == "" {
		view = "default"
	}
	data["dashboard"] = jsonField(dashboard)
	data["view"] = jsonField(view)
	data["dashboard_path"] = jsonField(p)
	// Recalculate display group from dimensions to keep reports consistent.
	var width, height int
	if json.Unmarshal(data["viewport_width"], &width) != nil || json.Unmarshal(data["viewport_height"], &height) != nil || width < 1 || height < 1 {
		return fmt.Errorf("missing viewport dimensions")
	}
	breakpoint := "extra_large"
	switch {
	case width < 600:
		breakpoint = "small"
	case width < 1024:
		breakpoint = "medium"
	case width < 1440:
		breakpoint = "large"
	}
	orientation := "portrait"
	if width >= height {
		orientation = "landscape"
	}
	data["viewport"] = jsonField(fmt.Sprintf("%dx%d", width, height))
	data["breakpoint"] = jsonField(breakpoint)
	data["orientation"] = jsonField(orientation)
	if config.TrackDeviceId {
		if id, ok := data["device_id"]; ok {
			payload["id"] = id
		} else {
			delete(payload, "id")
		}
	} else {
		delete(payload, "id")
	}
	// Derive the session screen from the same validated event property.
	delete(payload, "screen")
	if raw, ok := data["screen"]; ok {
		payload["screen"] = raw
	}
	if raw, ok := payload["language"]; ok {
		var value string
		if json.Unmarshal(raw, &value) != nil || len(value) > 64 || !languagePattern.MatchString(value) {
			return fmt.Errorf("invalid event language")
		}
	}
	payload["data"] = jsonField(data)
	return nil
}
