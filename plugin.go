// Package plugindemo a demo plugin.
package traefik_umami_plugin

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"mime"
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
	UmamiHost              string   `json:"umamiHost"`
	WebsiteId              string   `json:"websiteId"`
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
		DoNotTrack:             false,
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
	next           http.Handler
	name           string
	config         Config
	configIsValid  bool
	scriptHtml     string
	LogHandler     *log.Logger
	trackingSlots  chan struct{}
	forwardSlots   chan struct{}
	injectionSlots chan struct{}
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
	h.forwardSlots = make(chan struct{}, 32)
	h.injectionSlots = make(chan struct{}, 32)
	if err := validateConfig(&h.config); err != nil {
		h.log(err.Error())
		h.configIsValid = false
		return h, nil
	}

	var err error
	h.scriptHtml, err = buildUmamiScript(&h.config)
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
var eventPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,50}$`)

func validateConfig(config *Config) error {
	config.ForwardPath = strings.Trim(config.ForwardPath, "/")
	if !forwardPathPattern.MatchString(config.ForwardPath) || config.WebsiteId == "" {
		return fmt.Errorf("invalid forwardPath or missing websiteId")
	}
	if !strings.Contains(config.UmamiHost, "://") {
		config.UmamiHost = "http://" + config.UmamiHost
	}
	u, err := url.Parse(config.UmamiHost)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("umamiHost must be an HTTP(S) URL without credentials, query or fragment")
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
	if !eventPattern.MatchString(config.TrackingEvent) {
		return fmt.Errorf("invalid trackingEvent")
	}
	if config.TrackViewport && (config.ScriptInjectionMode != SIModeTag || config.EvadeGoogleTagManager) {
		return fmt.Errorf("trackViewport requires tag injection without evadeGoogleTagManager")
	}
	return nil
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
	if !h.configIsValid {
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
	} else {
		h.next.ServeHTTP(rw, req)
	}

	if shouldServerSideTrack(req, &h.config, injected, h) {
		// Limit outstanding jobs so an unreachable analytics server cannot exhaust resources.
		select {
		case h.trackingSlots <- struct{}{}:
			trackingReq, err := buildTrackingRequest(req, &h.config)
			if err != nil {
				<-h.trackingSlots
				h.log("could not build server-side tracking request")
				return
			}
			go func() {
				defer func() { <-h.trackingSlots }()
				if err := sendTrackingRequest(trackingReq); err != nil {
					h.log("server-side tracking failed")
				}
			}()
		default:
			// Drop analytics rather than block the application.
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
	contentType, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
	encoding := w.Header().Get("Content-Encoding")
	// Attachments, partial responses, streams and already compressed data are untouched.
	if statusCode != http.StatusOK || contentType != "text/html" ||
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
