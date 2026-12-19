// Package plugindemo a demo plugin.
package traefik_umami_plugin

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config the plugin configuration.
type Config struct {
	ForwardPath            string   `json:"forwardPath"`
	AllowInsecureHTTP      bool     `json:"allowInsecureHTTP"`
	ScriptSHA256           string   `json:"scriptSHA256"`
	ScriptSHA256Env        string   `json:"scriptSHA256Env"`
	ScriptSHA256File       string   `json:"scriptSHA256File"`
	TrustedProxyCIDRs      []string `json:"trustedProxyCIDRs"`
	UmamiHost              string   `json:"umamiHost"`
	UmamiHostEnv           string   `json:"umamiHostEnv"`
	UmamiHostFile          string   `json:"umamiHostFile"`
	WebsiteId              string   `json:"websiteId"`
	WebsiteIdEnv           string   `json:"websiteIdEnv"`
	WebsiteIdFile          string   `json:"websiteIdFile"`
	WebsiteDomain          string   `json:"websiteDomain"`
	WebsiteName            string   `json:"websiteName"`
	UmamiTeamId            string   `json:"umamiTeamId"`
	UmamiApiKeyEnv         string   `json:"umamiApiKeyEnv"`
	UmamiApiKeyFile        string   `json:"umamiApiKeyFile"`
	CreateNewWebsites      bool     `json:"createNewWebsites"`
	AutoTrack              bool     `json:"autoTrack"`
	DoNotTrack             bool     `json:"doNotTrack"`
	Cache                  bool     `json:"cache"`
	Domains                []string `json:"domains"`
	EvadeGoogleTagManager  bool     `json:"evadeGoogleTagManager"`
	ScriptInjection        bool     `json:"scriptInjection"`
	ScriptInjectionMode    string   `json:"scriptInjectionMode"`
	ServerSideTracking     bool     `json:"serverSideTracking"`
	ServerSideTrackingMode string   `json:"serverSideTrackingMode"`
	TrackViewport          bool     `json:"trackViewport"`
	TrackDeviceId          bool     `json:"trackDeviceId"`
	TrackingEvent          string   `json:"trackingEvent"`
	TrackPaths             []string `json:"trackPaths"`
	ExcludePaths           []string `json:"excludePaths"`
	ExcludeUserAgents      []string `json:"excludeUserAgents"`
	TrustForwardedFor      bool     `json:"trustForwardedFor"`
}

// CreateConfig creates the default plugin configuration.
func CreateConfig() *Config {
	return &Config{
		ForwardPath:            "_umami",
		UmamiHost:              "",
		WebsiteId:              "",
		AutoTrack:              true,
		DoNotTrack:             true,
		Cache:                  false,
		Domains:                []string{},
		EvadeGoogleTagManager:  false,
		ScriptInjection:        true,
		ScriptInjectionMode:    SIModeTag,
		ServerSideTracking:     false,
		ServerSideTrackingMode: SSTModeAll,
		TrackingEvent:          "page_view",
	}
}

const (
	SIModeTag          string = "tag"
	SIModeSource       string = "source"
	SSTModeAll         string = "all"
	SSTModeNotinjected string = "notinjected"
)

// PluginHandler a PluginHandler plugin.
type PluginHandler struct {
	next            http.Handler
	name            string
	config          Config
	configIsValid   bool
	websiteInitDone chan struct{}
	scriptHtml      string
	LogHandler      *log.Logger
	trackingSlots   chan struct{}
	forwardSlots    chan struct{}
	sendSlots       chan struct{}
	injectionSlots  chan struct{}
	stats           analyticsStats
}

// New created a new Demo plugin.
func New(ctx context.Context, next http.Handler, config *Config, name string) (http.Handler, error) {
	// construct
	h := &PluginHandler{
		next:          next,
		name:          name,
		config:        *config,
		configIsValid: true,
		scriptHtml:    "",
		LogHandler:    log.New(os.Stdout, "", 0),
	}

	// Invalid configuration disables tracking without taking the service offline.
	// Bound concurrent analytics requests and buffered HTML per middleware instance.
	h.trackingSlots = make(chan struct{}, 16)
	h.forwardSlots = make(chan struct{}, 16)
	h.sendSlots = make(chan struct{}, 32)
	h.injectionSlots = make(chan struct{}, 32)
	if err := resolveConfigSources(&h.config); err != nil {
		h.log(err.Error())
		h.configIsValid = false
		return h, nil
	}
	if err := validateConfig(&h.config); err != nil {
		h.log(err.Error())
		h.configIsValid = false
		return h, nil
	}

	if h.config.WebsiteDomain != "" {
		// Traefik can itself be the route to Umami. Do not wait for that
		// route while Traefik is still constructing its router handlers.
		h.websiteInitDone = make(chan struct{})
		go h.initializeWebsite(ctx)
		return h, nil
	}

	var err error
	h.scriptHtml, err = buildUmamiScript(ctx, &h.config)
	if err != nil {
		h.log("could not load Umami script; tracking disabled")
		h.configIsValid = false
	}

	return h, nil
}

func (h *PluginHandler) log(message string) {
	level := "info" // default to info
	time := time.Now().Format("2006-01-02T15:04:05Z")

	if h.LogHandler != nil {
		h.LogHandler.Println(fmt.Sprintf("time=\"%s\" level=%s msg=\"[traefik-umami-plugin] %s\"", time, level, message))
	}
}

var forwardPathPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$`)
var eventPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]{0,49}$`)

func validateConfig(config *Config) error {
	config.ForwardPath = strings.Trim(config.ForwardPath, "/")
	if !forwardPathPattern.MatchString(config.ForwardPath) {
		return fmt.Errorf("invalid forwardPath")
	}
	if !strings.Contains(config.UmamiHost, "://") {
		config.UmamiHost = "https://" + config.UmamiHost
	}
	u, err := url.Parse(config.UmamiHost)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("umamiHost must be an HTTP(S) URL without credentials, query or fragment")
	}
	if u.Scheme == "http" && !config.AllowInsecureHTTP {
		return fmt.Errorf("HTTPS required; explicitly set allowInsecureHTTP for a trusted isolated network")
	}
	if config.ScriptSHA256 != "" {
		digest, err := hex.DecodeString(config.ScriptSHA256)
		if err != nil || len(digest) != 32 {
			return fmt.Errorf("scriptSHA256 must be a 64-character hexadecimal SHA-256 digest")
		}
		config.ScriptSHA256 = strings.ToLower(config.ScriptSHA256)
	}
	if config.TrustForwardedFor && len(config.TrustedProxyCIDRs) == 0 {
		return fmt.Errorf("trustForwardedFor requires trustedProxyCIDRs")
	}
	for _, cidr := range config.TrustedProxyCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("invalid trustedProxyCIDRs entry")
		}
	}
	for _, prefixes := range []*[]string{&config.TrackPaths, &config.ExcludePaths} {
		normalized := make([]string, len(*prefixes))
		for i, prefix := range *prefixes {
			p, err := trackingPath(prefix)
			if err != nil {
				return fmt.Errorf("invalid tracking path prefix")
			}
			normalized[i] = p
		}
		*prefixes = normalized
	}
	config.UmamiHost = strings.TrimRight(config.UmamiHost, "/")
	if config.ScriptInjectionMode != SIModeTag && config.ScriptInjectionMode != SIModeSource {
		return fmt.Errorf("invalid scriptInjectionMode")
	}
	if config.ServerSideTrackingMode != SSTModeAll && config.ServerSideTrackingMode != SSTModeNotinjected {
		return fmt.Errorf("invalid serverSideTrackingMode")
	}
	if config.TrackingEvent == "" {
		config.TrackingEvent = "page_view"
	}
	if !eventPattern.MatchString(config.TrackingEvent) || (config.TrackViewport && (config.TrackingEvent == "viewport_change" || config.TrackingEvent == "visible_duration")) {
		return fmt.Errorf("invalid trackingEvent")
	}
	if config.TrackViewport && (config.ScriptInjectionMode != SIModeTag || config.EvadeGoogleTagManager) {
		return fmt.Errorf("trackViewport requires tag injection without evadeGoogleTagManager")
	}
	return validateWebsiteConfig(config)
}

// pathMatches uses segment boundaries, not substring matching.
func pathMatches(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		prefix = strings.TrimRight(prefix, "/")
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func (h *PluginHandler) excluded(req *http.Request) bool {
	if !hostnameInDomains(req, h.config.Domains) || pathMatches(req.URL.Path, h.config.ExcludePaths) ||
		(h.config.DoNotTrack && (req.Header.Get("DNT") == "1" || req.Header.Get("Sec-GPC") == "1")) {
		return true
	}
	for _, agent := range h.config.ExcludeUserAgents {
		if agent != "" && strings.Contains(strings.ToLower(req.UserAgent()), strings.ToLower(agent)) {
			return true
		}
	}
	return false
}

func canInject(req *http.Request) bool {
	dest := req.Header.Get("Sec-Fetch-Dest")
	return req.Method == http.MethodGet && req.Header.Get("Upgrade") == "" &&
		!strings.Contains(strings.ToLower(req.Header.Get("Connection")), "upgrade") &&
		req.Header.Get("Range") == "" && req.Header.Get("HX-Request") != "true" &&
		(dest == "" || dest == "document" || dest == "iframe") &&
		strings.Contains(strings.ToLower(req.Header.Get("Accept")), "text/html")
}

func (h *PluginHandler) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	if !h.trackingReady() {
		h.next.ServeHTTP(rw, req)
		return
	}

	if ok, pathAfter := isUmamiForwardPath(req, &h.config); ok {
		h.forwardToUmami(rw, req, pathAfter)
		return
	}

	// Non-GET, upgrades and explicitly excluded requests are never buffered.
	if req.Method != http.MethodGet || req.Header.Get("Upgrade") != "" ||
		strings.Contains(strings.ToLower(req.Header.Get("Connection")), "upgrade") || h.excluded(req) {
		h.next.ServeHTTP(rw, req)
		return
	}

	injected := false
	if h.config.ScriptInjection && canInject(req) && h.acquireInjectionSlot() {
		defer func() { <-h.injectionSlots }()
		// Clone so that other middleware cannot see our upstream encoding change.
		upstream := req.Clone(req.Context())
		upstream.Header.Set("Accept-Encoding", "identity")
		// Request a fresh representation; a 304 cannot be injected.
		upstream.Header.Del("If-None-Match")
		upstream.Header.Del("If-Modified-Since")
		myrw := &responseWriter{ResponseWriter: rw, statusCode: http.StatusOK}
		h.next.ServeHTTP(myrw, upstream)
		injected = myrw.finish(h.scriptHtml)
		if !injected {
			h.record(injectionSkipped)
		}
	} else {
		if h.config.ScriptInjection && canInject(req) {
			h.record(injectionSkipped)
		}
		h.next.ServeHTTP(rw, req)
	}

	if shouldServerSideTrack(req, &h.config, injected, h) && (len(h.config.TrackPaths) == 0 || pathMatches(req.URL.Path, h.config.TrackPaths)) {
		// Limit outstanding jobs so an unreachable analytics server cannot exhaust resources.
		select {
		case h.trackingSlots <- struct{}{}:
			trackingReq, err := buildTrackingRequest(req, &h.config)
			if err != nil {
				<-h.trackingSlots
				h.record(eventFailed)
				return
			}
			go func() {
				defer func() { <-h.trackingSlots }()
				if err := sendTrackingRequest(trackingReq, &h.config); err != nil {
					h.record(eventFailed)
				} else {
					h.record(eventAccepted)
				}
			}()
		default:
			// Drop analytics rather than block the application.
			h.record(eventDropped)
		}
	}
}

func (h *PluginHandler) acquireInjectionSlot() bool {
	select {
	case h.injectionSlots <- struct{}{}:
		return true
	default:
		// Serve the application unchanged rather than queue or allocate more buffers.
		return false
	}
}

// A response is buffered only while it is a small, uncompressed HTML document.
// Everything else, including Flush and oversized responses, is passed through once.
const maxHTMLSize = 2 * 1024 * 1024

type responseWriter struct {
	http.ResponseWriter
	buffer      bytes.Buffer
	statusCode  int
	wroteHeader bool
	passthrough bool
}

func (w *responseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	if statusCode >= 100 && statusCode < 200 && statusCode != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(statusCode)
		return
	}
	w.statusCode = statusCode
	w.wroteHeader = true
	contentType, params, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
	charset := strings.ToLower(params["charset"])
	encoding := w.Header().Get("Content-Encoding")
	// Attachments, partial responses, streams and already compressed data are untouched.
	if statusCode != http.StatusOK || contentType != "text/html" ||
		(charset != "" && charset != "utf-8" && charset != "utf8" && charset != "us-ascii") ||
		(encoding != "" && !strings.EqualFold(encoding, "identity")) ||
		w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Range") != "" ||
		w.Header().Get("Trailer") != "" {
		w.passthrough = true
		w.ResponseWriter.WriteHeader(statusCode)
	}
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if !w.passthrough && len(p) > maxHTMLSize-w.buffer.Len() {
		if err := w.passThrough(); err != nil {
			return 0, err
		}
	}
	if w.passthrough {
		return w.ResponseWriter.Write(p)
	}
	return w.buffer.Write(p)
}

func (w *responseWriter) passThrough() error {
	if w.passthrough {
		return nil
	}
	w.passthrough = true
	w.ResponseWriter.WriteHeader(w.statusCode)
	_, err := w.ResponseWriter.Write(w.buffer.Bytes())
	w.buffer.Reset()
	return err
}

func (w *responseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	_ = w.passThrough()
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *responseWriter) finish(script string) bool {
	if w.passthrough {
		return false
	}
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
		if w.passthrough {
			return false
		}
	}
	original := w.buffer.Bytes()
	modified := original
	if !bytes.Contains(original, []byte("data-traefik-umami-tracker")) {
		modified = regexReplaceSingle(original, insertBeforeRegex, script)
	}
	injected := !bytes.Equal(original, modified)
	if injected {
		w.Header().Set("Content-Length", strconv.Itoa(len(modified)))
		for _, name := range []string{"ETag", "Last-Modified", "Content-MD5", "Digest", "Content-Digest", "Repr-Digest", "Accept-Ranges"} {
			w.Header().Del(name)
		}
		// Never let an injected document outlive its tracking configuration.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Del("Expires")
	}
	w.ResponseWriter.WriteHeader(w.statusCode)
	_, _ = w.ResponseWriter.Write(modified)
	return injected
}
