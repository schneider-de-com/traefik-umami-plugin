"""Exercise the plugin in a real Traefik (Yaegi), using small HTTP test servers."""
import base64
import hashlib
import http.client
import socket
import secrets
import json
import pathlib
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

calls = []
received_events = []
tracker_script = b'window.umami={track:function(){}};'

class Backend(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def reply(self, body, content_type, status=200):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        calls.append((self.path, self.headers.get("Accept-Encoding")))
        if self.path == "/script.js":
            self.reply(tracker_script, "application/javascript")
        elif self.path == "/ws":
            key = self.headers["Sec-WebSocket-Key"]
            accept = base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
            self.send_response(101)
            self.send_header("Upgrade", "websocket")
            self.send_header("Connection", "Upgrade")
            self.send_header("Sec-WebSocket-Accept", accept)
            self.end_headers()
            self.wfile.write(b"\x81\x02ok")
            self.wfile.flush()
            self.close_connection = True
        elif self.path == "/stream":
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()
            self.wfile.write(b"9\r\ndata: x\n\n\r\n0\r\n\r\n")
            self.wfile.flush()
        elif self.path == "/api":
            self.reply(b"{}", "application/json")
        else:
            self.reply(b"<html><body>ok</body></html>", "text/html; charset=utf-8")

    def do_POST(self):
        calls.append((self.path, self.headers.get("Authorization")))
        data = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        if self.path == "/api/send":
            received_events.append(json.loads(data))
        self.reply(b"{}", "application/json")


server = ThreadingHTTPServer(("127.0.0.1", 18081), Backend)
threading.Thread(target=server.serve_forever, daemon=True).start()
root = pathlib.Path.cwd()
container = "traefik-umami-ci"
config = root / "tests" / "traefik-dynamic.yml"
source_dir = tempfile.TemporaryDirectory()
source_path = pathlib.Path(source_dir.name)
(source_path / "host").write_text("http://127.0.0.1:18081\n")
(source_path / "website").write_text("ci\n")
digest = hashlib.sha256(tracker_script).hexdigest()
(source_path / "digest").write_text(digest + "\n")
args = ["docker", "run", "--rm", "-d", "--name", container, "--network", "host",
        "-v", f"{root}:/plugins-local/src/github.com/schneider-de-com/traefik-umami-plugin:ro",
        "-v", f"{config}:/dynamic.yml:ro",
        "-v", f"{source_path}:/run/secrets/umami-ci:ro",
        "-e", "UMAMI_CI_HOST=http://127.0.0.1:18081",
        "-e", "UMAMI_CI_WEBSITE=ci-env",
        "-e", f"UMAMI_CI_DIGEST={digest}",
        "traefik:v3.8.3@sha256:06107e29a84b949f5c194b49407c5d09370ebc7e43d4fb1ae2b4652231cf7fb7", "--entrypoints.web.address=:18080",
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
    integrity = b"integrity='sha256-" + base64.b64encode(bytes.fromhex(digest)) + b"'"
    assert integrity in body, body
    assert b"data-website-id='ci'" in body, body
    assert b"/run/secrets" not in body and b"UMAMI_CI_" not in body, body
    assert b"127.0.0.1:18081" not in body, body
    status, _, alternate_body = request("GET", "/env-website", {"Accept": "text/html"})
    assert status == 200 and b"data-website-id='ci-env'" in alternate_body and integrity in alternate_body, alternate_body
    status, _, missing_body = request("GET", "/missing-source", {"Accept": "text/html"})
    assert status == 200 and missing_body == b"<html><body>ok</body></html>", missing_body
    assert ("/", "identity") in calls, calls
    assert request("GET", "/api", {"Accept": "application/json"})[2] == b"{}"
    assert request("POST", "/form", {"Accept": "text/html"}, b"test")[2] == b"{}"
    assert sum(path == "/form" for path, _ in calls) == 1, calls
    assert request("GET", "/_umami/client.js")[0] == 200
    assert request("GET", "/_umami/script.js")[0] == 200
    tracker_script = b"/* changed tracker */"
    assert request("GET", "/_umami/script.js")[0] == 502
    assert request("GET", "/", {"Accept": "text/html"})[0] == 200
    tracker_script = b'window.umami={track:function(){}};'
    event = json.dumps({"type": "event", "payload": {"website": "ci", "url": "/test?token=private-test-value", "hostname": "forged.test", "name": "dashboard_view", "data": {"dashboard": "forged", "viewport_width": 800, "viewport_height": 600, "navigation_type": "initial"}}})
    assert request("POST", "/_umami/api/send", {"Authorization": "Bearer do-not-forward", "Content-Type": "application/json"}, event)[0] == 200
    assert ("/api/send", None) in calls, calls
    assert received_events[-1]["payload"]["data"].get("dashboard_path") == "/test", received_events
    assert received_events[-1]["payload"]["data"].get("viewport") == "800x600", received_events
    assert received_events[-1]["payload"]["data"].get("breakpoint") == "medium", received_events
    assert received_events[-1]["payload"].get("hostname") == "127.0.0.1", received_events
    assert received_events[-1]["payload"].get("url") == "/test", received_events
    assert received_events[-1]["payload"]["data"].get("dashboard") == "test", received_events
    assert request("GET", "/stream", {"Accept": "text/event-stream"})[2] == b"data: x\n\n"
    with socket.create_connection(("127.0.0.1", 18080), timeout=5) as ws:
        key = base64.b64encode(secrets.token_bytes(16))
        ws.sendall(b"GET /ws HTTP/1.1\r\nHost: localhost:18080\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + b"\r\n\r\n")
        data = b""
        while b"\r\n\r\n" not in data:
            part = ws.recv(4096)
            if not part:
                raise AssertionError("WebSocket connection closed before headers")
            data += part
        header, frame = data.split(b"\r\n\r\n", 1)
        assert b"101 " in header, header
        expected_accept = base64.b64encode(hashlib.sha1(key + b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest())
        assert expected_accept in header, header
        while len(frame) < 4:
            part = ws.recv(4096)
            if not part:
                break
            frame += part
        assert frame == b"\x81\x02ok", frame
    print("Traefik runtime smoke test passed (env/file sources, missing-source pass-through, HTML/API/POST/analytics/SRI/tampered tracker/SSE/WebSocket)")
finally:
    subprocess.run(["docker", "logs", "--tail", "100", container], check=False)
    subprocess.run(["docker", "rm", "-f", container], check=False)
    server.shutdown()
    source_dir.cleanup()
