package traefik_umami_plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
)

var insertBeforeRegex = regexp.MustCompile(`(?i)</body\s*>`)

// Insert without modifying the original buffer (also used to detect changes).
func regexReplaceSingle(body []byte, match *regexp.Regexp, replace string) []byte {
	matches := match.FindAllIndex(body, -1)
	if len(matches) == 0 || replace == "" {
		return body
	}
	rx := matches[len(matches)-1]
	result := make([]byte, 0, len(body)+len(replace))
	result = append(result, body[:rx[0]]...)
	result = append(result, replace...)
	return append(result, body[rx[0]:]...)
}

func buildUmamiScript(config *Config) (string, error) {
	if !config.ScriptInjection {
		return "", nil
	}
	var scriptJs string
	if config.ScriptInjectionMode == SIModeSource {
		var err error
		scriptJs, err = downloadScript(config, context.Background())
		if err != nil {
			return "", err
		}
		// Raw inline JS must never break out of the script element.
		if strings.Contains(strings.ToLower(scriptJs), "</script") {
			return "", fmt.Errorf("unsafe inline script; use tag mode")
		}
	}
	src := "/" + config.ForwardPath + "/script.js"
	if config.EvadeGoogleTagManager {
		return buildUmamiScriptWithEvade(config, scriptJs, src), nil
	}
	return buildUmamiScriptWithoutEvade(config, scriptJs, src), nil
}

func jsString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func buildUmamiScriptWithEvade(config *Config, scriptJs, src string) string {
	// Preserve the existing optional mode; encode all configuration as JS data.
	code := "<script>(function () {var el = document.createElement('script');"
	code += "el.setAttribute('data-host-url'," + jsString("/"+config.ForwardPath) + ");"
	if config.ScriptInjectionMode == SIModeTag {
		code += "el.src=" + jsString(src) + ";"
	} else {
		code += "el.textContent=" + jsString(scriptJs) + ";"
	}
	code += "el.setAttribute('data-website-id'," + jsString(config.WebsiteId) + ");"
	code += fmt.Sprintf("el.setAttribute('data-auto-track','%t');", config.AutoTrack)
	code += fmt.Sprintf("el.setAttribute('data-do-not-track','%t');", config.DoNotTrack)
	code += fmt.Sprintf("el.setAttribute('data-cache','%t');", config.Cache)
	code += "el.setAttribute('data-exclude-search','true');el.setAttribute('data-exclude-hash','true');"
	if len(config.Domains) > 0 {
		code += "el.setAttribute('data-domains'," + jsString(strings.Join(config.Domains, ",")) + ");"
	}
	return code + "document.body.appendChild(el);})();</script>"
}

func buildUmamiScriptWithoutEvade(config *Config, scriptJs, src string) string {
	tag := "<script async data-traefik-umami-tracker"
	tag += fmt.Sprintf(" data-host-url='%s'", html.EscapeString("/"+config.ForwardPath))
	if config.ScriptInjectionMode == SIModeTag {
		tag += fmt.Sprintf(" src='%s'", html.EscapeString(src))
	}
	tag += fmt.Sprintf(" data-website-id='%s'", html.EscapeString(config.WebsiteId))
	tag += fmt.Sprintf(" data-auto-track='%t'", config.AutoTrack && !config.TrackViewport)
	tag += fmt.Sprintf(" data-do-not-track='%t' data-cache='%t'", config.DoNotTrack, config.Cache)
	tag += " data-exclude-search='true' data-exclude-hash='true'"
	if len(config.Domains) > 0 {
		tag += fmt.Sprintf(" data-domains='%s'", html.EscapeString(strings.Join(config.Domains, ",")))
	}
	tag += ">"
	if config.ScriptInjectionMode == SIModeSource {
		tag += scriptJs
	}
	tag += "</script>"
	if config.TrackViewport {
		paths, _ := json.Marshal(config.TrackPaths)
		excluded, _ := json.Marshal(config.ExcludePaths)
		tag += fmt.Sprintf("<script async src='/%s/client.js' data-paths='%s' data-excluded='%s' data-event='%s' data-device='%t' data-dnt='%t'></script>",
			html.EscapeString(config.ForwardPath), html.EscapeString(string(paths)), html.EscapeString(string(excluded)),
			html.EscapeString(config.TrackingEvent), config.TrackDeviceId, config.DoNotTrack)
	}
	return tag
}

func downloadScript(config *Config, ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, config.UmamiHost+"/script.js", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "traefik-umami-plugin")
	req.Header.Set("Accept", "application/javascript")
	res, err := umamiClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !isJavaScript(res.Header.Get("Content-Type")) {
		return "", fmt.Errorf("invalid Umami script response")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxForwardResponse+1))
	if err != nil || len(body) > maxForwardResponse {
		return "", fmt.Errorf("could not read Umami script")
	}
	return string(body), nil
}
