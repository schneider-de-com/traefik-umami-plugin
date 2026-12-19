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

Only `umamiHost` and `websiteId` options are required to get started.
The middleware can then be used in a [router](https://doc.traefik.io/traefik/routing/routers/#middlewares_1). Remember to reference the correct [provider namespace](https://doc.traefik.io/traefik/providers/overview/#provider-namespace).


```yaml
http:
  middlewares:
    my-umami-middleware:
      plugin:
        traefik-umami-plugin:
          umamiHost: "umami:3000"
          websiteId: "d4617504-241c-4797-8eab-5939b367b3ad"
          forwardPath: "umami"
          scriptInjection: true
          scriptInjectionMode: "tag"
          autoTrack: true
          doNotTrack: false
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
    umamiHost = "umami:3000"
    websiteId = "d4617504-241c-4797-8eab-5939b367b3ad"
    forwardPath = "umami"
    scriptInjection = true
    scriptInjectionMode = "tag"
    autoTrack = true
    doNotTrack = false
    cache = false
    domains = ["example.com"]
    evadeGoogleTagManager = false
    serverSideTracking = false
```

# Configuration
## Umami Server

| key         | default | type     | description                                                                    |
| ----------- | ------- | -------- | ------------------------------------------------------------------------------ |
| `umamiHost` | -       | `string` | Umami server host, reachable from within traefik (container). eg. `umami:3000` |
| `websiteId` | -       | `string` | Website ID as configured in umami.                                             |


## Request Forwarding

Request forwarding allows for the analytics related requests to be hosted on the same domain as the web service. This makes it harder to block by adblockers.
Request forwarding is always enabled.

| key           | default | type     | description                                               |
| ------------- | ------- | -------- | --------------------------------------------------------- |
| `forwardPath` | `umami` | `string` | Forwards requests with this URL prefix to the `umamiHost` |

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
| `doNotTrack`            | `false` | `bool`     | See original docs [data-do-not-track](https://umami.is/docs/tracker-configuration#data-do-not-track) |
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

Use the standard Umami client with a small, same-origin adapter. No application changes or new analytics backend are required. The adapter sends one named event per visited pathname, not per resize, push/replaceState of the same pathname or API request. It captures the current CSS viewport, CSS screen size, device pixel ratio, orientation, dashboard (first path segment) and view (remaining segments). It disables automatic pageviews and server-side tracking in this mode to avoid double counting.

Example middleware options (adapt path prefixes to the actual applications):

```yaml
umamiHost: "http://umami:3000"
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
| trackDeviceId | false | Optional random browser-profile ID stored in localStorage. Not a physical hardware ID. |
| trackingEvent | page_view | Event name (1–50 ASCII letters, numbers, underscores or hyphens). |
| trackPaths | [] | Allowlist of path prefixes for adapter events (empty means all); matches complete path segments. |
| excludePaths | [] | Paths excluded from injection, server tracking and adapter events. |
| excludeUserAgents | [] | Case-insensitive request User-Agent substrings to exclude, e.g. synthetic renderers. |
| trustForwardedFor | false | Trust the first X-Forwarded-For address only with a secured, trusted proxy chain. |

The initial app shell must receive the injection even if the user later navigates to an allowed path without a full reload. Use a single canonical hostname or manually map separate browser IDs for internal/external origins. Private browsing, clearing storage, ad blockers, cached app shells, direct backend access and disabled JavaScript can prevent or change measurements. Browser IDs are optional and pseudonymous.

## Security and operations

- Exact forwarding paths only: GET script.js / client.js, POST api/send. The endpoint is not a generic proxy. Only Umami event and identify payloads are accepted; client payload website IDs must match the middleware configuration. Client-supplied IP, userAgent, browser, OS, device and timestamp overrides are removed; the request hostname replaces the payload hostname.
- No application cookies, Authorization, custom credential headers or raw request referrers are forwarded. URL query strings and fragments are removed from analytics payload URLs and referrers. Upstream cookies and redirects are not returned.
- Upstream HTTP(S) URL is operator-configured; credentials or query/fragment in it are rejected. Redirects are not followed. Analytics requests have a five-second timeout; request/response sizes, concurrent forwarding, HTML buffering, and asynchronous server tracking are bounded per middleware instance. Invalid config and unavailable source-mode script fail open for normal app traffic.
- Do not weaken the application's CSP. Use tag mode and same-origin assets; strict CSP or unsupported clients may prevent tracking. Configure only the intended site routers and protect against excessive requests with native Traefik rate limiting. Umami ingestion is not an authentication mechanism.
- Use maintained, patched Traefik and Umami releases; this plugin cannot patch their own vulnerabilities. Server-side tracking is optional, defaults off, and cannot measure viewport or SPA navigation.
- For HA, preserve existing authentication and API/WebSocket/MCP/OAuth routers; avoid injecting on sensitive endpoints. Exclude synthetic clients using actual configured User-Agent or routing rules, not a guessed physical identity.
- No third-party Go runtime dependencies. CI runs Go unit/race tests, go vet, govulncheck, JS adapter tests and a Traefik runtime smoke test.

See upstream [issues #2](https://github.com/1cedsoda/traefik-umami-plugin/issues/2), [#7](https://github.com/1cedsoda/traefik-umami-plugin/issues/7), [#9](https://github.com/1cedsoda/traefik-umami-plugin/issues/9) and [PR #8](https://github.com/1cedsoda/traefik-umami-plugin/pull/8). The fixes also use the request-side identity encoding and response-buffer approach of [m-s-1-3](https://github.com/m-s-1-3/traefik-umami-plugin) and HTML/HTMX request filtering from [akash5474](https://github.com/akash5474/traefik-umami-plugin).
