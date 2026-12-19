![Traefik with Umami traefik-umami-plugin](.assets/traefik-x-umami.png)

# traefik-umami-plugin

Use [Umami Analytics](https://umami.is) with the [Traefik Reverse Proxy](https://traefik.io/traefik/).

This plugin enables you to build a [middleware](https://doc.traefik.io/traefik/middlewares/overview/) to provide umami anytics to any web servive.

Pros:
- No need to modify the web service
- Harder to block by adblockers
- No need for JavaScript Fetching
- No need for JavaScript

# Features
- [X] Script Tag Injection - Inject the `script.js` as a script tag
- [X] Script Source Injection - Inject the `script.js` as raw JS code
- [X] Request Forwarding - Forward requests behind `forwardingPath` to th unami server
- [X] Server Side Tracking - Trigger tracking event from the plugin, No JS needed.
- [X] Request uncompressed HTML upstream; unexpected compressed responses pass through unchanged

# Installation
To [add this plugin to traefik](https://plugins.traefik.io/install) reference this repository as a plugin in the static config.
The version references an actual published git tag of this fork. Until a release exists, test with Traefik local plugins (see the demo and CI smoke test).

```yaml
experimental:
  plugins:
    traefik-umami-plugin:
      moduleName: "github.com/schneider-de-com/traefik-umami-plugin"
      version: "<released-tag>" 
```
```toml
[experimental.plugins.traefik-umami-plugin]
  moduleName = "github.com/schneider-de-com/traefik-umami-plugin"
  version = "<released-tag>"
```
With the plugin installed, you can configure a middleware in a dynamic configuration such as a `config.yml` or docker labels.
Inside `traefik-umami-plugin` the plugin can be configured.

Only `umamiHost` and `websiteId` are required for manual configuration (each may also be supplied through an external source, see below). Alternatively, use automatic website discovery or creation via an API key.
The middleware can then be used in a [router](https://doc.traefik.io/traefik/routing/routers/#middlewares_1). Remember to reference the correct [provider namespace](https://doc.traefik.io/traefik/providers/overview/#provider-namespace).


```yaml
http:
  middlewares:
    my-umami-middleware:
      plugin:
        traefik-umami-plugin:
          umamiHost: "https://umami.example"
          websiteId: "d4617504-241c-4797-8eab-5939b367b3ad"
          forwardPath: "umami"
          scriptInjection: true
          scriptInjectionMode: "tag"
          autoTrack: true
          doNotTrack: true
          cache: false
          domains:
            - "example.com"
          evadeGoogleTagManager: false
          serverSideTracking: false
          serverSideTrackingMode: "all"
```
```toml
[http.middlewares]
  [http.middlewares.umami.plugin.traefik-umami-plugin]
    umamiHost = "https://umami.example"
    websiteId = "d4617504-241c-4797-8eab-5939b367b3ad"
    forwardPath = "umami"
    scriptInjection = true
    scriptInjectionMode = "tag"
    autoTrack = true
    doNotTrack = true
    cache = false
    domains = ["example.com"]
    evadeGoogleTagManager = false
    serverSideTracking = false
```

# Configuration
## Umami Server

| key         | default | type     | description                                                                    |
| ----------- | ------- | -------- | ------------------------------------------------------------------------------ |
| `umamiHost` | -       | `string` | Umami server host, reachable from within traefik (container). e.g. `https://umami.example` |
| `websiteId` | -       | `string` | Website ID as configured in umami.                                             |


## External configuration values

The three deployment-specific string options can be set directly (as before), read from an environment variable, or read from a mounted file. This keeps values out of the dynamic Traefik configuration and Docker labels. Only one source per option may be configured; the options are independent and can be mixed.

| Direct value | Environment variable **name** | Absolute file path |
| --- | --- | --- |
| `umamiHost` | `umamiHostEnv` | `umamiHostFile` |
| `websiteId` | `websiteIdEnv` | `websiteIdFile` |
| `scriptSHA256` | `scriptSHA256Env` | `scriptSHA256File` |

Example dynamic middleware configuration using environment variables from the **Traefik process** (not the proxied service):

```yaml
http:
  middlewares:
    my-umami-middleware:
      plugin:
        traefik-umami-plugin:
          umamiHostEnv: UMAMI_HOST
          websiteIdEnv: UMAMI_WEBSITE_ID
          scriptSHA256Env: UMAMI_SCRIPT_SHA256
```

Pass these variables to the Traefik container explicitly, for example via a Compose service's `env_file` or `environment`. The `Env` properties contain variable names, not values or `${...}` expressions. Omit `scriptSHA256Env` if script pinning is not configured.

Alternatively, reference mounted Docker secrets or other protected, read-only files:

```yaml
http:
  middlewares:
    my-umami-middleware:
      plugin:
        traefik-umami-plugin:
          umamiHost: "https://umami.example"
          websiteIdFile: /run/secrets/umami_website_id
          scriptSHA256File: /run/secrets/umami_script_sha256
```

Example Compose fragment for an existing Traefik service (the files are created and managed outside Git):

```yaml
services:
  traefik:
    secrets:
      - umami_website_id
      - umami_script_sha256
secrets:
  umami_website_id:
    file: ./secrets/umami_website_id
  umami_script_sha256:
    file: ./secrets/umami_script_sha256
```

Each file must contain only one value, be readable by the Traefik process and be a regular file, at most 4 KiB. Operator-managed symlinks are supported. Surrounding whitespace (including a final newline) is trimmed from both external sources. Empty, missing, oversized, unreadable, malformed or conflicting sources disable tracking for that middleware, without interrupting the application; there is no fallback to another source or to an unpinned tracker. Resolved values, environment variable names and file paths are not printed by the plugin's error logger. Configure the files and their parent directories so that untrusted users cannot modify them. Values are resolved once when the middleware is created; recreate/restart Traefik after changing external values, particularly if its environment or a mounted file changes. If a Yaegi v2 mount restriction is configured, allow read access to the secret directory in the plugin settings.

**Security boundary:** The Umami website ID and tracker integrity digest are public browser configuration, not authentication secrets, and still appear in the generated HTML when used for injection. External sources keep them out of checked-in deployment configuration, not out of the browser. The internal Umami host is not injected. The plugin does not accept Umami passwords or upstream URL credentials. An API key is accepted only through the dedicated external sources for automatic website resolution below; never use the website ID field for credentials. Only trusted deployment administrators may write these plugin settings (including dynamic configuration providers and Docker labels): a writer could otherwise reference arbitrary variables or files accessible to Traefik and expose their contents through the browser-facing fields. Restrict access to configuration providers and mounts; do not make real credentials available to untrusted configuration authors. For actual secrets, file mounts are preferred to environment variables where possible, because container environment variables may be visible through inspection or diagnostics. See [Docker Compose secrets](https://docs.docker.com/compose/how-tos/use-secrets/).

## Automatic website discovery and creation

Instead of configuring a website ID, configure the domain explicitly and use a dedicated Umami API key. The plugin starts website discovery in the background when Traefik initializes the middleware; if the website is missing, creation is optional. This uses the Umami v3 management API (tested against v3.5.1); the normal tracker and collection requests do not use the key.

```yaml
http:
  middlewares:
    umami:
      plugin:
        traefik-umami-plugin:
          umamiHost: https://umami.example
          websiteDomain: ha.example.com
          websiteName: Home Assistant
          umamiApiKeyFile: /run/secrets/umami_api_key
          createNewWebsites: true
          trackViewport: true
```

| Key | Default | Description |
| --- | --- | --- |
| `websiteDomain` | empty | Exact hostname, without scheme, port or path. One website per middleware. |
| `websiteName` | domain | Name for a new website only. Existing names are not changed. |
| `umamiTeamId` | empty | Optional Umami team UUID. Otherwise use the API-key owner's personal websites. |
| `umamiApiKeyEnv` | empty | Name of an environment variable containing the Umami API key. |
| `umamiApiKeyFile` | empty | Absolute path to a mounted secret file containing the API key. |
| `createNewWebsites` | false | Create a website only if no exact match exists; otherwise lookup only. |

Use exactly one API key source; for an environment variable, replace the file property with `umamiApiKeyEnv: UMAMI_API_KEY` and supply the variable to Traefik. Create the key in Umami under the account's API Keys settings, using a dedicated account with the necessary website or team permissions rather than an administrator key. Mount files read-only, preferably as container secrets. Do not configure `websiteId`, `websiteIdEnv` or `websiteIdFile` alongside automatic resolution.

The management connection always requires HTTPS with a trusted certificate, even if `allowInsecureHTTP` is set. The Umami endpoint may be served by the same Traefik instance. Do not attach this analytics middleware to the Umami management/collection router itself. The API key must be accepted by the Umami endpoint without an interactive login or redirection. The key goes only in the Authorization header of the management requests; redirects are not followed. No administrative API is forwarded to the browser. The existing `scriptSHA256` option remains independent and optional.

The plugin matches the configured domain within the chosen personal/team scope, rejects ambiguous matches, and uses a stable website UUID on creation to avoid duplicates between replicas. Website creation is never triggered by an incoming Host header or browser request. If `domains` is omitted, tracking is restricted to the configured website domain; set `domains` explicitly if you intend to track aliases. No existing website is renamed or deleted. While lookup or creation is pending, the application is served unchanged. A single worker per middleware retries from 2 seconds up to a 1-minute interval until successful, or stops when Traefik replaces its router configuration. Management calls are bounded to 15 seconds per attempt. Once the website is resolved, tracking resumes for newly loaded pages; pages already loaded before resolution need a refresh, and untracked events are not replayed. A restart is not necessary after a temporary Umami outage during initialization. Recreate Traefik when changing its environment or the source configuration. For a fixed website that does not need discovery, the manual ID mode needs no API key or management access.

## Request Forwarding

Request forwarding allows for the analytics related requests to be hosted on the same domain as the web service. This makes it harder to block by adblockers.
Request forwarding is always enabled.

| key           | default | type     | description                                               |
| ------------- | ------- | -------- | --------------------------------------------------------- |
| `forwardPath` | `_umami` | `string` | Forwards requests with this URL prefix to the `umamiHost` |

Requests with a matching URL are forwarded to the `umamiHost`. The path is preserved.

- `https://mywebsite.example/<forwardPath>/script.js` -> `<umamiHost>/script.js`
- `https://mywebsite.example/<forwardPath>/api/send` -> `<umamiHost>/api/send`

## Script Injection

If script injection is enabled, the plugin modifies only successful, uncompressed HTML document GET responses (Accept: text/html). Streaming (including HTML responses flushed by the upstream proxy), upgrades, non-GET requests, attachments, range requests and responses exceeding 2 MiB pass through unchanged. No injection is attempted when the backend ignores identity encoding. Upstream is called only once.

The [`data-website-id`](https://umami.is/docs/tracker-configuration#data-domains) will be set to the `websiteId`.

| key                     | default | type       | description                                                                                          |
| ----------------------- | ------- | ---------- | ---------------------------------------------------------------------------------------------------- |
| `scriptInjection`       | `true`  | `bool`     | Injects the Umami script tag into the response                                                       |
| `scriptInjectionMode`   | `tag`   | `string`   | `tag` or `source`. See below                                                                         |
| `autoTrack`             | `true`  | `bool`     | See original docs [data-auto-track](https://umami.is/docs/tracker-configuration#data-host-url)       |
| `doNotTrack`            | `true` | `bool`     | See original docs [data-do-not-track](https://umami.is/docs/tracker-configuration#data-do-not-track) |
| `cache`                 | `false` | `bool`     | See original docs [data-cache](https://umami.is/docs/tracker-configuration#data-cache)               |
| `domains`               | `[]`    | `[]string` | See original docs [data-domains](https://umami.is/docs/tracker-configuration#data-domains)           |
| `evadeGoogleTagManager` | `false` | `bool`     | See original docs [Google Tag Manager](https://umami.is/docs/tracker-configuration)                  |

There are two modes for script injection:
- `tag`: Injects the script tag with `src="/<forwardPath>/script.js"` into the response
- `source`: Downloads & injects the script source into the response

## Server Side Tracking

The plugin can be configured to send tracking events to the Umami server as requests come in. This removes the need for JavaScript on the client side.
It also allows to track pages that are not `text/html` or are not rendered by a browser.

However, it is not possible to track `title` or `display` values, as they are not available on the server side.

SST can be combined with script injection, but it is recommended to turn of `autoTrack` to avoid double tracking.

Tracked events have the name `traefik`.

The `domains` configuration is considered for SST as well. If domains is empty, all hosts are tracked, otherwise the host must be in the list. The port of the host is ignored.

| key                      | default | type     | description                       |
| ------------------------ | ------- | -------- | --------------------------------- |
| `serverSideTracking`     | `false` | `bool`   | Enables server side tracking      |
| `serverSideTrackingMode` | `all`   | `string` | `all` or `notinjected`. See below |

The mode `notinjected` is useful if you want to use SST and script injection at the same time, but want to avoid double tracking. Perfect for full analytics coverage of your web service.
There are two modes for server side tracking:
- `all`: Tracks all requests
- `notinjected`: Tracks all requests that have not been injected (always if `scriptInjection` is disabled)

## Optional viewport and SPA event tracking

Use the standard Umami client with a small, same-origin adapter. No application changes or new analytics backend are required. The adapter sends one named view event per visited pathname (and BFCache restore), distinguishes initial, route, reload, back_forward and restore navigation, and sends separate viewport_change and visible_duration events. It captures the CSS viewport, CSS screen size, device pixel ratio, orientation, responsive breakpoint, dashboard (first path segment), view (remaining segments), and canonical dashboard_path. Resize events are debounced (250 ms); visible duration is measured only while the document is visible and emitted on navigation, hide, resize or a one-minute checkpoint. Sum visible_ms on visible_duration events; count only the configured view event for visits. Visible time is not proof of human activity and final events can be lost when a browser is closed. It disables automatic pageviews and server-side tracking in this mode to avoid double counting.

Example middleware options (adapt path prefixes to the actual applications):

```yaml
umamiHost: "https://umami.example"
websiteId: "YOUR-UMAMI-WEBSITE-ID"
scriptInjection: true
scriptInjectionMode: "tag"
trackViewport: true
trackDeviceId: true
trackingEvent: "dashboard_view"
doNotTrack: true
trackPaths:
  - /dashboard-home
  - /dashboard-family
  - /dashboard-technical
excludePaths:
  - /api
  - /auth
excludeUserAgents:
  - HeadlessChrome
serverSideTracking: false
```

| Option | Default | Description |
| --- | --- | --- |
| trackViewport | false | Enable named page/viewport events using the external adapter. Requires tag mode. |
| trackDeviceId | false | Optional random browser-profile ID stored in localStorage for 90 days. Clear site storage to reset. Not a physical hardware ID. |
| trackingEvent | page_view | Event name (1–50 ASCII letters, numbers, underscores or hyphens; cannot start with a hyphen or use the reserved viewport_change/visible_duration names). |
| trackPaths | [] | Allowlist of path prefixes for adapter and server-side events (empty means all); matches complete path segments. |
| excludePaths | [] | Paths excluded from injection, server tracking and adapter events. |
| excludeUserAgents | [] | Case-insensitive request User-Agent substrings to exclude, e.g. synthetic renderers. |
| trustForwardedFor | false | Trust X-Forwarded-For only from an explicitly trusted proxy peer; requires trustedProxyCIDRs. |

The initial app shell must receive the injection even if the user later navigates to an allowed path without a full reload. Use a single canonical hostname; separate origins and browser profiles intentionally have separate pseudonymous IDs. Private browsing, clearing storage, ad blockers, cached app shells, direct backend access and disabled JavaScript can prevent or change measurements. Browser IDs are optional and pseudonymous.

### Analytics fields and reports

The viewport event schema is validated server-side; dashboard_path, dashboard, view, orientation, viewport and breakpoint are derived from the allowed route/dimensions. Breakpoints in CSS pixels: small (<600), medium (600–1023), large (1024–1439), extra_large (1440+). Count the configured view event, group by dashboard_path/device_id/viewport, and use navigation_type to separate reloads. Count viewport_change separately; sum visible_ms from visible_duration. These are custom Umami events, not native pageviews. No device aliases, fingerprinting, idle detection or IP anonymization are implemented.

## Security and operations

**Migration:** HTTPS is required by default (including hosts specified without a scheme). For an isolated, trusted internal HTTP-only upstream set `allowInsecureHTTP: true` explicitly. Invalid configuration disables tracking without taking the application offline. `doNotTrack` now defaults to true. If `trustForwardedFor` is enabled, configure explicit `trustedProxyCIDRs` and Traefik entryPoint trustedIPs; never trust public client headers. Device identifiers rotate on the next event after 90 days; clearing site storage resets them on the next event. Old raw IDs are replaced.

| Option | Default | Description |
| --- | --- | --- |
| allowInsecureHTTP | false | Explicitly permit an HTTP Umami upstream on a trusted isolated network. |
| scriptSHA256 | empty | Optional pinned SHA-256 digest (64 hex characters) of the exact approved tracker response. Both injection modes verify it; tag mode also emits SRI. Update deliberately when Umami changes its tracker. |
| trustedProxyCIDRs | [] | Direct proxy networks; forwarded IPs are traversed right-to-left to the first untrusted hop. |

For a pinned tracker, obtain and inspect the script from your trusted HTTPS Umami instance, then calculate its digest with `sha256sum script.js`. An unexpected digest returns 502 for the tracker, not the application. No CSP weakening is needed.

Apply Traefik's native RateLimit and InFlightReq on the exact ingestion path before the plugin, not indiscriminately to all Home Assistant routes. The local demo config demonstrates this with a higher-priority ingestion router. Match the same Host and authentication middleware as the application, if applicable. Set the EntryPoint's respondingTimeouts.readTimeout appropriately for the application's uploads. Concurrency and size limits alone do not rate-limit sustained abuse. This endpoint remains telemetry, not authenticated proof of use.

Each active middleware instance logs aggregated accepted, rejected, failed, dropped, injection_skipped and script_failed counters at most once per five minutes of traffic. No raw payload, ID, or path is logged; a summary requires subsequent activity. Requests dropped by native Traefik middleware before the plugin are visible in Traefik access logs/metrics, not these counters. The HTML injection uses conservative tag/context checks rather than a full HTML parser and intentionally skips ambiguous documents.

The demo binds only to loopback, uses the file provider instead of the Docker socket, and initializes a non-superuser Umami database role. Copy demo/.env.example to demo/.env, fill each variable with an independent `openssl rand -hex 32` value, then run `docker compose up -d` from demo. Create the website matching the demo website ID before expecting results; change Umami's initial admin password. The demo is for local testing, not production. Demo images use explicit version tags and registry-verified manifest digests; update the pins after reviewing upstream releases and vulnerability reports. The scans report known image vulnerabilities even when the pinned upstream versions are current.


- Exact forwarding paths only: GET script.js / client.js, POST api/send. The endpoint is not a generic proxy. Generic mode accepts Umami event and identify payloads; viewport mode accepts only its specific view, resize and duration events with allowed paths and typed fields; client payload website IDs must match the middleware configuration. Client-supplied IP, userAgent, browser, OS, device and timestamp overrides are removed; the request hostname replaces the payload hostname.
- No application cookies, Authorization, custom credential headers or raw request referrers are forwarded. URL query strings and fragments are removed from analytics payload URLs and referrers. Upstream cookies and redirects are not returned.
- Upstream HTTP(S) URL is operator-configured; credentials or query/fragment in it are rejected. Redirects are not followed. Analytics requests have a five-second timeout; request/response sizes, concurrent forwarding, HTML buffering, and asynchronous server tracking are bounded per middleware instance. Invalid config and unavailable source-mode script fail open for normal app traffic.
- Do not weaken the application's CSP. Use tag mode and same-origin assets; strict CSP or unsupported clients may prevent tracking. Configure only the intended site routers and protect against excessive requests with native Traefik rate limiting. Umami ingestion is not an authentication mechanism.
- Use maintained, patched Traefik and Umami releases; this plugin cannot patch their own vulnerabilities. Server-side tracking is optional, defaults off, and cannot measure viewport or SPA navigation.
- For HA, preserve existing authentication and API/WebSocket/MCP/OAuth routers; avoid injecting on sensitive endpoints. Exclude synthetic clients using actual configured User-Agent or routing rules, not a guessed physical identity.
- No third-party Go runtime dependencies. CI runs Go unit/race tests, go vet, govulncheck, gosec, fuzz tests, secret scanning, JS adapter tests, Traefik runtime smoke tests, actual browser/Umami/PostgreSQL integration and image vulnerability reports, including weekly runs. Container scans report upstream findings for operator review; they do not imply that every upstream image is vulnerability-free.

See upstream [issues #2](https://github.com/1cedsoda/traefik-umami-plugin/issues/2), [#7](https://github.com/1cedsoda/traefik-umami-plugin/issues/7), [#9](https://github.com/1cedsoda/traefik-umami-plugin/issues/9) and [PR #8](https://github.com/1cedsoda/traefik-umami-plugin/pull/8). The fixes also use the request-side identity encoding and response-buffer approach of [m-s-1-3](https://github.com/m-s-1-3/traefik-umami-plugin) and HTML/HTMX request filtering from [akash5474](https://github.com/akash5474/traefik-umami-plugin).
