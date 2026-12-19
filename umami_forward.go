package traefik_umami_plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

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
		envelope.Payload["hostname"], _ = json.Marshal(parseDomainFromHost(hostname))
	}
	for _, name := range []string{"url", "referrer", "referer"} {
		if raw, ok := envelope.Payload[name]; ok {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, fmt.Errorf("invalid URL")
			}
			envelope.Payload[name], _ = json.Marshal(cleanURL(value))
		}
	}
	return json.Marshal(envelope)
}

func (h *PluginHandler) forwardToUmami(rw http.ResponseWriter, req *http.Request, pathAfter string) {
	if h.excluded(req) {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	method := http.MethodGet
	if pathAfter == "api/send" {
		method = http.MethodPost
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
	select {
	case h.forwardSlots <- struct{}{}:
		defer func() { <-h.forwardSlots }()
	default:
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	var body io.Reader
	if method == http.MethodPost {
		// Browser requests from other origins must not use this as a relay.
		if origin := req.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(u.Host, req.Host) ||
				(u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
		}
		if req.Header.Get("Sec-Fetch-Site") == "cross-site" {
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

	proxyReq, err := http.NewRequestWithContext(req.Context(), method, h.config.UmamiHost+"/"+pathAfter, body)
	if err != nil {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	copyAnalyticsHeaders(proxyReq.Header, req.Header)
	writeClientIP(proxyReq.Header, req, &h.config)
	if method == http.MethodPost {
		proxyReq.Header.Set("Content-Type", "application/json")
	}
	proxyRes, err := umamiClient.Do(proxyReq)
	if err != nil {
		h.log("Umami forwarding failed")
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
		if proxyRes.StatusCode != http.StatusOK || !isJavaScript(proxyRes.Header.Get("Content-Type")) {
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
	if proxyRes.StatusCode == http.StatusNoContent || proxyRes.StatusCode == http.StatusResetContent {
		rw.WriteHeader(proxyRes.StatusCode)
		return
	}
	rw.Header().Set("Content-Length", strconv.Itoa(len(data)))
	rw.WriteHeader(proxyRes.StatusCode)
	_, _ = rw.Write(data)
}
