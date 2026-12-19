"""Browser -> actual Traefik -> actual Umami -> PostgreSQL, isolated CI demo."""
import json
import os
import pathlib
import secrets
import subprocess
import time
import urllib.request

from playwright.sync_api import sync_playwright

root = pathlib.Path.cwd()
env = dict(os.environ)
for variable in ("POSTGRES_PASSWORD", "UMAMI_DB_PASSWORD", "UMAMI_APP_SECRET", "UMAMI_TWO_FACTOR_KEY"):
    env[variable] = secrets.token_hex(32)

compose = ["docker", "compose", "-p", "umami-browser-ci", "-f", str(root / "demo/docker-compose.yml")]
website_id = "798edb2f-b009-497b-bf5b-f3d7c6c8dc05"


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
    with urllib.request.urlopen("http://127.0.0.1:3000/api/heartbeat", timeout=3) as response:
        return response.status == 200


def sent(response, name):
    if not response.url.endswith("/umami/api/send"):
        return False
    return json.loads(response.request.post_data or "{}").get("payload", {}).get("name") == name


try:
    run("up", "-d")
    wait_until(heartbeat)
    # Seed only the disposable test database; no public share and no admin token.
    sql(f"INSERT INTO website (website_id, name, domain) VALUES ('{website_id}', 'Browser CI', '127.0.0.1')")
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        page = browser.new_page(viewport={"width": 390, "height": 844},
                                user_agent="Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36")
        with page.expect_response(lambda response: sent(response, "page_view"), timeout=30000) as initial:
            page.goto("http://127.0.0.1:8081/")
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
        statuses = page.evaluate("""async () => {
          const body = JSON.stringify({type:'event',payload:{
            website:'798edb2f-b009-497b-bf5b-f3d7c6c8dc05',name:'page_view',
            url:'/auth/private',data:{viewport_width:800,viewport_height:600,navigation_type:'initial'}
          }});
          const send = async () => (await fetch('/umami/api/send', {
            method:'POST',headers:{'Content-Type':'application/json'},body
          })).status;
          const first = await send();
          return [first, ...await Promise.all(Array.from({length:20}, send))];
        }""")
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
    print("Real browser, Traefik, Umami and database analytics verified.")
finally:
    # Do not log environment variables or database credentials.
    subprocess.run(compose + ["down", "-v", "--remove-orphans"], env=env, check=False)
