"""Browser -> actual Traefik -> actual Umami -> PostgreSQL, isolated CI demo."""
import json
import os
import pathlib
import secrets
import re
import ssl
import tempfile
import subprocess
import time
import urllib.request
import uuid

from playwright.sync_api import sync_playwright

root = pathlib.Path.cwd()
env = dict(os.environ)
for variable in ("POSTGRES_PASSWORD", "UMAMI_DB_PASSWORD", "UMAMI_APP_SECRET", "UMAMI_TWO_FACTOR_KEY"):
    env[variable] = secrets.token_hex(32)

compose = ["docker", "compose", "-p", "umami-browser-ci", "-f", str(root / "demo/docker-compose.yml")]
temp = tempfile.TemporaryDirectory()
scratch = pathlib.Path(temp.name)
cert, private_key = scratch / "cert.pem", scratch / "key.pem"
subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-sha256", "-nodes", "-days", "1",
                "-subj", "/CN=umami-tls", "-addext", "subjectAltName=DNS:umami-tls,IP:127.0.0.1",
                "-keyout", str(private_key), "-out", str(cert)], check=True,
               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
tls_context = ssl.create_default_context(cafile=str(cert))

# Use the same pinned Traefik image for a TLS endpoint for the disposable Umami.
# Public tracking requests must not carry the administrative Authorization header.
tls_config = scratch / "tls.yml"
tls_config.write_text(json.dumps({
    "http": {
        "routers": {
            "umami": {"rule": "PathPrefix(`/`)", "entryPoints": ["secure"], "service": "umami", "tls": {}},
            "reject-auth-tracking": {
                "rule": "HeaderRegexp(`Authorization`, `.+`) && (Path(`/script.js`) || Path(`/api/send`))",
                "priority": 100, "entryPoints": ["secure"], "service": "noop@internal", "tls": {}
            }
        },
        "services": {"umami": {"loadBalancer": {"servers": [{"url": "http://umami:3000"}]}}}
    },
    "tls": {"certificates": [{"certFile": "/cert.pem", "keyFile": "/key.pem"}],
            "stores": {"default": {"defaultCertificate": {"certFile": "/cert.pem", "keyFile": "/key.pem"}}}}
}))
demo = (root / "demo/docker-compose.yml").read_text()
image = re.search(r"image: (traefik:\S+)", demo).group(1)
config = scratch / "config.yml"
original = (root / "demo/config.yml").read_text()
config.write_text(original.replace(
    'umamiHost: http://umami:3000\n          allowInsecureHTTP: true # local demo network only\n          websiteId: "798edb2f-b009-497b-bf5b-f3d7c6c8dc05"',
    "umamiHost: https://umami-tls:8443\n          websiteDomain: localhost\n          websiteName: Browser CI\n"
    "          umamiApiKeyFile: /run/secrets/umami-api-key\n          createNewWebsites: true"
))
assert config.read_text() != original
key_file = scratch / "api-key"
override = scratch / "compose.json"
override.write_text(json.dumps({"services": {
    "traefik": {
        "volumes": [f"{config}:/config/config.yml:ro", f"{cert}:/run/secrets/umami-ca.pem:ro",
                    f"{key_file}:/run/secrets/umami-api-key:ro"],
        "environment": {"SSL_CERT_FILE": "/run/secrets/umami-ca.pem"}
    },
    "umami-tls": {
        "image": image, "command": ["--entrypoints.secure.address=:8443", "--providers.file.filename=/tls.yml", "--log.level=ERROR"],
        "volumes": [f"{tls_config}:/tls.yml:ro", f"{cert}:/cert.pem:ro", f"{private_key}:/key.pem:ro"],
        "ports": ["127.0.0.1:18443:8443"], "networks": ["frontend"]
    }
}}))
compose += ["-f", str(override)]


def run(*args, **kwargs):
    return subprocess.run(compose + list(args), env=env, check=True, **kwargs)


def sql(query):
    return run("exec", "-T", "postgres", "psql", "-U", "postgres", "-d", "umami",
               "-v", "ON_ERROR_STOP=1", "-At", "-c", query, capture_output=True, text=True).stdout.strip()


def wait_until(fn, timeout=120):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            result = fn()
            if result:
                return result
        except (OSError, subprocess.CalledProcessError):
            pass
        time.sleep(1)
    raise AssertionError("timed out waiting for service or persisted analytics")


def heartbeat():
    with urllib.request.urlopen("https://127.0.0.1:18443/api/heartbeat", context=tls_context, timeout=3) as response:
        return response.status == 200


def api(path, body, token=None):
    headers = {"Content-Type": "application/json", "Accept": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request("https://127.0.0.1:18443" + path, json.dumps(body).encode(), headers)
    with urllib.request.urlopen(req, context=tls_context, timeout=10) as response:
        return json.load(response)


def injected_website():
    req = urllib.request.Request("http://localhost:8081/", headers={"Accept": "text/html"})
    with urllib.request.urlopen(req, timeout=5) as response:
        html = response.read()
        assert key.encode() not in html, "API key in served HTML"
        match = re.search(rb"data-website-id=['\"]([a-f0-9-]+)['\"]", html)
        return match.group(1).decode() if match else None


def sent(response, name):
    if not response.url.endswith("/umami/api/send"):
        return False
    return json.loads(response.request.post_data or "{}").get("payload", {}).get("name") == name


try:
    run("up", "-d", "postgres", "umami", "example", "umami-tls")
    try:
        wait_until(heartbeat, 60)
    except AssertionError:
        # Surface the TLS/HTTP failure, not credentials or application dumps.
        run("logs", "--tail", "30", "umami-tls")
        heartbeat()
        raise
    # Create a genuine API key, in an isolated and short-lived Umami instance.
    token = api("/api/auth/login", {"username": "admin", "password": "umami"})["token"]
    token = api("/api/me/password", {"currentPassword": "umami", "newPassword": secrets.token_hex(24)}, token)["token"]
    key = api("/api/me/api-keys", {"name": "Browser CI"}, token)["key"]
    key_file.touch(mode=0o600)
    key_file.write_text(key + "\n")
    run("up", "-d", "traefik")
    try:
        website_id = wait_until(injected_website)
    except AssertionError:
        run("logs", "--tail", "60", "traefik")
        raise
    assert sql("SELECT website_id FROM website WHERE domain='localhost'") == website_id
    run("restart", "traefik")
    assert wait_until(injected_website) == website_id
    assert sql("SELECT website_id FROM website WHERE domain='localhost'") == website_id

    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        page = browser.new_page(viewport={"width": 390, "height": 844},
                                user_agent="Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36")
        with page.expect_response(lambda response: sent(response, "page_view"), timeout=30000) as initial:
            page.goto("http://localhost:8081/")
        assert initial.value.ok, initial.value.status
        with page.expect_response(lambda response: sent(response, "page_view")) as route:
            page.evaluate("history.pushState({}, '', '/dashboard/next?token=private-test-value')")
        assert route.value.ok, route.value.status
        with page.expect_response(lambda response: sent(response, "viewport_change")) as resize:
            page.set_viewport_size({"width": 1100, "height": 700})
        assert resize.value.ok, resize.value.status
        with page.expect_response(lambda response: sent(response, "visible_duration")) as duration:
            page.evaluate("history.pushState({}, '', '/dashboard/another')")
        assert duration.value.ok, duration.value.status
        page.wait_for_timeout(500)
        # Rejected route and native rate limiter, with no custom attack tooling.
        page.wait_for_timeout(2200)
        statuses = page.evaluate("""async (websiteId) => {
          const body = JSON.stringify({type:'event',payload:{
            website:websiteId,name:'page_view',
            url:'/auth/private',data:{viewport_width:800,viewport_height:600,navigation_type:'initial'}
          }});
          const send = async () => (await fetch('/umami/api/send', {
            method:'POST',headers:{'Content-Type':'application/json'},body
          })).status;
          const first = await send();
          return [first, ...await Promise.all(Array.from({length:20}, send))];
        }""", website_id)
        assert statuses[0] == 400, statuses
        assert 429 in statuses, statuses
        assert set(statuses) <= {400, 429}, statuses
        browser.close()

    wait_until(lambda: int(sql("SELECT count(*) FROM website_event WHERE event_name='page_view'")) >= 3, 30)
    assert int(sql("SELECT count(*) FROM website_event WHERE event_name='page_view'")) == 3
    assert int(sql("SELECT count(*) FROM website_event WHERE event_type=1")) == 0
    assert int(sql("SELECT count(*) FROM website_event WHERE event_name='viewport_change'")) == 1
    assert int(sql("SELECT count(*) FROM website_event WHERE event_name='visible_duration'")) >= 1
    assert int(sql("SELECT count(*) FROM event_data WHERE data_key='breakpoint' AND string_value='large'")) >= 1
    assert int(sql("SELECT count(*) FROM event_data WHERE data_key='navigation_type' AND string_value='route'")) >= 1
    assert int(sql("SELECT count(*) FROM event_data WHERE data_key='device_id' AND string_value IS NOT NULL")) >= 1
    assert int(sql("SELECT count(*) FROM event_data WHERE data_key='dashboard_path' AND string_value='/dashboard/next'")) >= 1, sql(
        "SELECT w.event_name,w.url_path,d.data_key,d.string_value FROM event_data d JOIN website_event w ON w.event_id=d.website_event_id WHERE d.data_key IN ('dashboard','view','dashboard_path') ORDER BY w.created_at"
    )
    assert int(sql("SELECT count(*) FROM event_data WHERE data_key='visible_ms' AND number_value>0")) >= 1
    assert int(sql("SELECT count(*) FROM website_event WHERE url_query LIKE '%private-test-value%'")) == 0
    assert sql("SELECT rolsuper FROM pg_roles WHERE rolname='umami'") == "f"
    # The same domain can exist in a separate team without tracking the wrong site.
    team_id = str(uuid.UUID(api("/api/teams", {"name": "Browser CI Team"}, token)[0]["id"]))
    config.write_text(config.read_text().replace("websiteDomain: localhost", f"websiteDomain: localhost\n          umamiTeamId: {team_id}"))
    run("restart", "traefik")
    team_query = f"SELECT website_id FROM website WHERE domain='localhost' AND team_id='{team_id}'"
    team_website = str(uuid.UUID(wait_until(lambda: sql(team_query))))
    assert team_website != website_id
    wait_until(lambda: injected_website() == team_website)
    config.write_text(config.read_text().replace("createNewWebsites: true", "createNewWebsites: false"))
    run("restart", "traefik")
    wait_until(lambda: injected_website() == team_website)
    assert sql(team_query) == team_website
    assert sql("SELECT count(*) FROM website WHERE domain='localhost'") == "2"
    print("Real Umami API-key provisioning, personal/team restart and reuse, browser and database analytics verified.")
finally:
    # Do not log environment variables or database credentials.
    subprocess.run(compose + ["down", "-v", "--remove-orphans"], env=env, check=False)
    temp.cleanup()
