"""Exercise the plugin in a real Traefik (Yaegi), using small HTTP test servers."""
import http.client
import json
import pathlib
import subprocess
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

calls = []

class Backend(BaseHTTPRequestHandler):
    def reply(self, body, content_type, status=200):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        calls.append((self.path, self.headers.get("Accept-Encoding")))
        if self.path == "/script.js":
            self.reply(b"window.umami={track:function(){}};", "application/javascript")
        elif self.path == "/api":
            self.reply(b"{}", "application/json")
        else:
            self.reply(b"<html><body>ok</body></html>", "text/html; charset=utf-8")

    def do_POST(self):
        calls.append((self.path, self.headers.get("Authorization")))
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.reply(b"{}", "application/json")


server = ThreadingHTTPServer(("127.0.0.1", 18081), Backend)
threading.Thread(target=server.serve_forever, daemon=True).start()
root = pathlib.Path.cwd()
container = "traefik-umami-ci"
config = root / "tests" / "traefik-dynamic.yml"
args = ["docker", "run", "--rm", "-d", "--name", container, "--network", "host",
        "-v", f"{root}:/plugins-local/src/github.com/schneider-de-com/traefik-umami-plugin:ro",
        "-v", f"{config}:/dynamic.yml:ro",
        "traefik:v3.8.3", "--entrypoints.web.address=:18080",
        "--providers.file.filename=/dynamic.yml",
        "--experimental.localplugins.umami.modulename=github.com/schneider-de-com/traefik-umami-plugin",
        "--log.level=DEBUG"]

def request(method, path, headers=None, body=None):
    con = http.client.HTTPConnection("127.0.0.1", 18080, timeout=5)
    try:
        con.request(method, path, body=body, headers=headers or {})
        response = con.getresponse()
        return response.status, dict(response.getheaders()), response.read()
    finally:
        con.close()

try:
    subprocess.run(args, check=True)
    for _ in range(60):
        try:
            status, _, body = request("GET", "/", {"Accept": "text/html", "Accept-Encoding": "gzip"})
            if status == 200 and b"/_umami/script.js" in body:
                break
        except (OSError, http.client.HTTPException):
            pass
        time.sleep(1)
    else:
        raise AssertionError("Traefik did not start or did not inject the script")
    assert b"/_umami/client.js" in body, body
    assert ("/", "identity") in calls, calls
    assert request("GET", "/api", {"Accept": "application/json"})[2] == b"{}"
    assert request("POST", "/form", {"Accept": "text/html"}, b"test")[2] == b"{}"
    assert sum(path == "/form" for path, _ in calls) == 1, calls
    assert request("GET", "/_umami/client.js")[0] == 200
    assert request("GET", "/_umami/script.js")[0] == 200
    event = json.dumps({"type": "event", "payload": {"website": "ci", "url": "/test", "name": "dashboard_view"}})
    assert request("POST", "/_umami/api/send", {"Authorization": "Bearer do-not-forward"}, event)[0] == 200
    assert ("/api/send", None) in calls, calls
    print("Traefik runtime smoke test passed")
finally:
    subprocess.run(["docker", "logs", "--tail", "100", container], check=False)
    subprocess.run(["docker", "rm", "-f", container], check=False)
    server.shutdown()
