package traefik_umami_plugin

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// These settings are single-line values, not arbitrary configuration files.
const maxConfigSourceSize = 4096

// Resolve only explicitly supported fields, once, on the middleware's copy.
func resolveConfigSources(config *Config) error {
	for _, field := range []struct {
		name      string
		value     *string
		env, file string
	}{
		{"umamiHost", &config.UmamiHost, config.UmamiHostEnv, config.UmamiHostFile},
		{"websiteId", &config.WebsiteId, config.WebsiteIdEnv, config.WebsiteIdFile},
		{"scriptSHA256", &config.ScriptSHA256, config.ScriptSHA256Env, config.ScriptSHA256File},
	} {
		value, err := resolveConfigValue(*field.value, field.env, field.file)
		if err != nil {
			// Never log the resolved value, a variable name, path or OS error.
			return fmt.Errorf("%s: %w", field.name, err)
		}
		*field.value = value
	}
	return nil
}

func resolveConfigValue(value, env, file string) (string, error) {
	if (env != "" && file != "") || (value != "" && (env != "" || file != "")) {
		return "", fmt.Errorf("configure only one of direct value, Env or File")
	}
	if env == "" && file == "" {
		return value, nil
	}
	if env != "" {
		var ok bool
		value, ok = os.LookupEnv(env)
		if !ok {
			return "", fmt.Errorf("environment variable is not set")
		}
	} else {
		var err error
		value, err = readConfigFile(file)
		if err != nil {
			return "", err
		}
	}
	if len(value) > maxConfigSourceSize {
		return "", fmt.Errorf("external value exceeds size limit")
	}
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\x00\r\n") {
		return "", fmt.Errorf("external value must be nonempty and single-line")
	}
	return value, nil
}

func readConfigFile(filename string) (string, error) {
	if !filepath.IsAbs(filename) {
		return "", fmt.Errorf("file must have an absolute path")
	}
	// Follow operator-managed symlinks (e.g. Kubernetes projected secrets),
	// but reject directories, devices and named pipes before opening.
	info, err := os.Stat(filename)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigSourceSize {
		return "", fmt.Errorf("file must be a readable regular file within the size limit")
	}
	f, err := os.Open(filename)
	if err != nil {
		return "", fmt.Errorf("could not open configuration file")
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigSourceSize {
		return "", fmt.Errorf("file must be a readable regular file within the size limit")
	}
	// Check the limit while reading too, in case the file has grown.
	data, err := io.ReadAll(io.LimitReader(f, maxConfigSourceSize+1))
	if err != nil || len(data) > maxConfigSourceSize {
		return "", fmt.Errorf("could not read configuration file within the size limit")
	}
	return string(data), nil
}
