package traefik_umami_plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
)

type SendPayload struct {
	Website  string                 `json:"website"`
	Hostname string                 `json:"hostname"`
	Language string                 `json:"language"`
	Url      string                 `json:"url"`
	Referer  string                 `json:"referrer"`
	Name     string                 `json:"name"`
	Data     map[string]interface{} `json:"data"`
}

type SendBody struct {
	Payload SendPayload `json:"payload"`
	Type    string      `json:"type"`
}

func buildSendPayload(req *http.Request, websiteId string) SendPayload {
	return SendPayload{
		Website:  websiteId,
		Hostname: parseDomainFromHost(req.Host),
		Language: parseAcceptLanguage(req.Header.Get("Accept-Language")),
		Url:      req.URL.EscapedPath(),
		Referer:  cleanURL(req.Referer()),
		Name:     "traefik",
		Data:     map[string]interface{}{},
	}
}

const parseAcceptLanguagePattern = `([a-zA-Z\-]+)(?:;q=\d\.\d)?(?:,\s)?`

var parseAcceptLanguageRegexp = regexp.MustCompile(parseAcceptLanguagePattern)

func parseAcceptLanguage(acceptLanguage string) string {
	matches := parseAcceptLanguageRegexp.FindStringSubmatch(acceptLanguage)
	if len(matches) == 0 {
		return ""
	}
	return matches[1]
}

func buildTrackingRequest(clientReq *http.Request, config *Config) (*http.Request, error) {
	// build body
	sendBody := SendBody{
		Payload: buildSendPayload(clientReq, config.WebsiteId),
		Type:    "event",
	}
	bodyJson, err := json.Marshal(sendBody)
	if err != nil {
		return nil, err
	}
	bodyReader := bytes.NewReader(bodyJson)

	// build url
	url := fmt.Sprintf("%s/api/send", config.UmamiHost)

	// build request
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bodyReader)
	if err != nil {
		return nil, err
	}

	// set headers
	req.Header.Set("Content-Type", "application/json")
	copyAnalyticsHeaders(req.Header, clientReq.Header)
	writeClientIP(req.Header, clientReq, config)

	return req, nil
}

// send the tracking request to umami's /api/send.
func sendTrackingRequest(trackingReq *http.Request, config *Config) error {
	// Never send server-side telemetry to a destination supplied by a caller.
	// The operator's upstream was validated during middleware initialization.
	if trackingReq == nil || trackingReq.URL == nil || trackingReq.Method != http.MethodPost ||
		trackingReq.URL.String() != config.UmamiHost+"/api/send" || trackingReq.Host != trackingReq.URL.Host {
		return fmt.Errorf("invalid tracking destination")
	}
	trackingRes, err := umamiClient.Do(trackingReq) // #nosec G704 -- exact validated operator destination; redirects disabled.
	if err != nil {
		return err
	}

	defer trackingRes.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(trackingRes.Body, maxForwardResponse))
	status := trackingRes.StatusCode
	if status < 200 || status >= 300 {
		return fmt.Errorf("tracking request failed with status %d", status)
	}

	return nil
}

// opts the port from the host.
func parseDomainFromHost(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.Trim(host, "[]")
}

// check if the requested domain is in the list of domains
// if the list is empty, return true.
func hostnameInDomains(req *http.Request, domains []string) bool {
	if len(domains) == 0 {
		return true
	}
	hostname := parseDomainFromHost(req.Host)
	for _, domain := range domains {
		if strings.EqualFold(domain, hostname) {
			return true
		}
	}
	return false
}

// check if server side tracking should be done.
func shouldServerSideTrack(req *http.Request, config *Config, injected bool, h *PluginHandler) bool {
	if config.ServerSideTracking && !config.TrackViewport && hostnameInDomains(req, config.Domains) {
		if config.ServerSideTrackingMode == SSTModeNotinjected {
			return !injected
		}
		return true
	}
	return false
}

func buildAndSendTrackingRequest(req *http.Request, config *Config) error {
	// build tracking request
	trackingReq, err := buildTrackingRequest(req, config)
	if err != nil {
		return err
	}

	// send tracking request
	err = sendTrackingRequest(trackingReq, config)
	if err != nil {
		return err
	}

	return nil
}
