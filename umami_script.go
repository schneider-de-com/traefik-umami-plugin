package traefik_umami_plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
)

var insertBeforeRegex = regexp.MustCompile(`(?i)</body\s*>[[:space:]]*(</html\s*>)?[[:space:]]*$`)

// Insert without modifying the original buffer (also used to detect changes).
func regexReplaceSingle(body []byte, match *regexp.Regexp, replace string) []byte {
	rx := match.FindIndex(body)
	if rx == nil || replace == "" {
		return body
	}
	// Be conservative: never inject into an unclosed raw-text element,
	// comment or template. Unusual documents are passed through unchanged.
	prefix := bytes.ToLower(body[:rx[0]])
	// A closing body token inside an unfinished tag/attribute is not markup.
	if start := bytes.LastIndexByte(prefix, '<'); start >= 0 {
		var quote byte
		closed := false
		for _, c := range prefix[start+1:] {
			if quote != 0 {
				if c == quote {
					quote = 0
				}
			} else if c == '\'' || c == '"' {
				quote = c
			} else if c == '>' {
				closed = true
				break
			}
		}
		if !closed {
			return body
		}
	}
	if bytes.LastIndex(prefix, []byte("<!--")) > bytes.LastIndex(prefix, []byte("-->")) {
		return body
	}
	for _, tag := range []string{"script", "style", "textarea", "title", "xmp", "iframe", "noembed", "noframes", "noscript", "plaintext", "template", "svg", "math"} {
		if lastHTMLTag(prefix, "<"+tag) > lastHTMLTag(prefix, "</"+tag) || (tag == "plaintext" && lastHTMLTag(prefix, "<"+tag) >= 0) {
			return body
		}
	}
	result := make([]byte, 0, len(body)+len(replace))
	result = append(result, body[:rx[0]]...)
	result = append(result, replace...)
	return append(result, body[rx[0]:]...)
}

// A raw-text closing tag must have a tag-name boundary.
func lastHTMLTag(body []byte, tag string) int {
	for {
		i := bytes.LastIndex(body, []byte(tag))
		if i < 0 {
			return -1
		}
		end := i + len(tag)
		if end == len(body) || strings.ContainsRune(" \t\r\n\f/>", rune(body[end])) {
			return i
		}
		body = body[:i]
	}
}

func buildUmamiScript(ctx context.Context, config *Config) (string, error) {
	if !config.ScriptInjection {
		return "", nil
	}
	var scriptJs string
	if config.ScriptInjectionMode == SIModeSource {
		var err error
		scriptJs, err = downloadScript(config, ctx)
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
		if config.ScriptSHA256 != "" {
			code += "el.integrity=" + jsString(scriptIntegrity(config)) + ";"
		}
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
		if config.ScriptSHA256 != "" {
			tag += fmt.Sprintf(" integrity='%s'", scriptIntegrity(config))
		}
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
	if !validScriptDigest(body, config) {
		return "", fmt.Errorf("Umami script integrity check failed")
	}
	return string(body), nil
}

// Optional operator-pinned digest protects both tag and inline modes.
func validScriptDigest(body []byte, config *Config) bool {
	if config.ScriptSHA256 == "" {
		return true
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]) == config.ScriptSHA256
}

func scriptIntegrity(config *Config) string {
	digest, _ := hex.DecodeString(config.ScriptSHA256)
	return "sha256-" + base64.StdEncoding.EncodeToString(digest)
}
