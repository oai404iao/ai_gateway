#!/usr/bin/env python3
"""Own the disposable database, production gateway, clients, and safe report."""

import argparse
from contextlib import contextmanager, nullcontext
from datetime import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
from collections import Counter
from decimal import Decimal
from urllib.error import HTTPError, URLError
from urllib.request import Request, ProxyHandler, build_opener
from urllib.parse import parse_qs, urlencode, urlsplit

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from mock.upstream import Upstream  # noqa: E402
from mock.websocket import WebSocketUpstream  # noqa: E402

POSTGRES = "postgres:18.4-alpine@sha256:9a8afca54e7861fd90fab5fdf4c42477a6b1cb7d293595148e674e0a3181de15"
CLIENTS = json.loads((ROOT / "e2e/clients.json").read_text())
CODEX_VERSION = CLIENTS["codex"]["version_output"]
MAX_LOG = 8 * 1024 * 1024
HTTP = build_opener(ProxyHandler({}))


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def request(base, path, method="GET", body=None, token=None, etag=None, provider_authorization=None):
    headers = {}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    if etag:
        headers["If-Match"] = etag
    if provider_authorization:
        headers["X-Provider-Authorization"] = provider_authorization
    if body is not None:
        headers["Content-Type"] = "application/json"
    req = Request(base + path, method=method, headers=headers,
                  data=json.dumps(body).encode() if body is not None else None)
    try:
        with HTTP.open(req, timeout=10) as response:
            payload = response.read(MAX_LOG + 1)
            check(len(payload) <= MAX_LOG, "HTTP evidence limit exceeded")
            return json.loads(payload) if payload else None, response.headers
    except HTTPError as error:
        # Bodies can contain keys or echoed requests; only retain the error code.
        try:
            payload = json.loads(error.read(16384))
            value = payload.get("error", {})
            code = value if isinstance(value, str) else value.get("code", "unknown")
            if (not isinstance(code, str) or len(code) > 64
                    or not code or any(c not in "abcdefghijklmnopqrstuvwxyz0123456789_" for c in code)):
                code = "unknown"
        except (ValueError, AttributeError):
            code = "unknown"
        finally:
            error.close()
        raise RuntimeError(f"{method} {path}: HTTP {error.code} ({code})") from None


def wait_until(action, timeout=30):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if action():
            return
        time.sleep(0.2)
    raise TimeoutError("condition did not become ready")


def redact(text, values):
    for value in sorted(filter(None, values), key=len, reverse=True):
        text = text.replace(value, "[redacted]")
    return re.sub(r"(?i)Bearer\s+\S+", "Bearer [redacted]", text)


def exercise_providers(data):
    console, token = data["console"], data["token"]
    providers, _ = request(console, "/console/v1/system/providers", token=token)
    check({"general", "codex"} <= {p["id"] for p in providers if p["built_in"] and p["operations"]},
          "unexpected provider identity")
    system, _ = request(console, "/console/v1/system/settings", token=token)
    check(system["upstream"]["default_transport"] == data["transport"], "unexpected default transport")
    path = "/console/v1/providers/codex/settings"
    settings, headers = request(console, path, token=token)
    check(settings["provider"] == "codex", "unexpected settings provider")
    stale = headers["ETag"]
    values = {**settings["values"], "client_version": "0.146.0-e2e"}

    def save():
        auth, _ = request(console, "/console/v1/providers/reauth", "POST", {"password": data["password"]}, token)
        request(console, path, "PUT", {
            "schema_version": settings["schema_version"], "values": values,
        }, token, stale, auth["token"])

    save()
    changed, headers = request(console, path, token=token)
    check(changed["values"] == values and headers["ETag"] != stale, "provider settings lost")
    try:
        save()
    except RuntimeError as error:
        check("HTTP 409" in str(error), "wrong settings conflict")
    else:
        raise RuntimeError("stale settings accepted")
    return {"id": "provider-identity-and-settings", "status": "passed"}


def verify_oauth_plan(value):
    url = urlsplit(value["authorization_url"])
    query = parse_qs(url.query)
    check(url.scheme == "https" and url.hostname == "auth.openai.com"
          and url.path == "/oauth/authorize", "Codex provider authorization target mismatch")
    check(query.get("response_type") == ["code"]
          and query.get("code_challenge_method") == ["S256"]
          and query.get("redirect_uri") == ["http://localhost:1455/auth/callback"],
          "Codex provider authorization shape mismatch")
    check(len(query.get("state", [""])[0]) >= 32
          and len(query.get("code_challenge", [""])[0]) == 43,
          "Codex OAuth state or PKCE challenge missing")
    check(value.get("flow_id") and value.get("expires_at"), "Codex OAuth flow was not persisted")


def exercise_codex_oauth(data):
    path = "/console/v1/routing/upstream-credentials/codex/oauth/flows"
    flow, _ = request(data["console"], path, "POST", {"label": "System E2E provider"},
                      token=data["token"])
    verify_oauth_plan(flow)
    callback = "http://localhost:1455/auth/callback?" + urlencode({
        "code": "synthetic-never-dispatched", "state": "incorrect-synthetic-state",
    })
    try:
        request(data["console"], path + "/" + flow["flow_id"] + "/complete", "POST",
                {"callback_url": callback}, token=data["token"])
    except RuntimeError as error:
        check("codex_oauth_state_mismatch" in str(error),
              f"OAuth callback failed for the wrong reason: {error}")
    else:
        raise RuntimeError("OAuth callback accepted an incorrect state")
    return {"id": "codex-provider-oauth-plan", "status": "passed", "provider_requests": 0}


class Resources:
    def __init__(self, directory, backend="postgres"):
        self.directory = directory
        self.backend = backend
        temporary = directory / "tmp"
        temporary.mkdir()
        self.processes = []
        self.collectors = {}
        self.output_errors = []
        self.directories = []
        self.secret_values = []
        self.container = None
        self.transport_socket = None
        self.browser = False
        self.env = {
            "PATH": os.environ.get("PATH", ""),
            "HOME": str(directory), "TMPDIR": str(temporary),
            "LANG": "C.UTF-8", "NO_PROXY": "*",
        }

    def start(self, args, name, env=None, stdin=None, cwd=None):
        log = self.directory / f"{name}.log"
        process = subprocess.Popen(
            args, cwd=cwd or ROOT, env=env or self.env,
            stdin=subprocess.PIPE if stdin is not None else subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True,
        )
        self.processes.append(process)

        def collect():
            try:
                with log.open("wb") as output, process.stdout:
                    remaining = MAX_LOG
                    while chunk := process.stdout.read(8192):
                        output.write(chunk[:remaining])
                        output.flush()
                        remaining -= len(chunk)
                        if remaining < 0:
                            raise RuntimeError(f"{name}: output limit exceeded")
            except (OSError, RuntimeError) as error:
                self.output_errors.append(str(error))
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

        collector = threading.Thread(target=collect, daemon=True)
        self.collectors[process.pid] = collector
        collector.start()
        if stdin is not None:
            process.stdin.write(stdin)
            process.stdin.close()
        return process, log

    def run(self, args, name, env=None, stdin=None, cwd=None, timeout=90):
        process, log = self.start(args, name, env, stdin, cwd)
        deadline = time.monotonic() + timeout
        while process.poll() is None:
            check(not self.output_errors, "; ".join(self.output_errors))
            if time.monotonic() >= deadline:
                raise TimeoutError(f"{name}: deadline exceeded")
            time.sleep(0.1)
        self.collectors[process.pid].join(timeout=5)
        check(not self.output_errors, "; ".join(self.output_errors))
        check(process.returncode == 0, f"{name}: exit {process.returncode}")
        check(log.stat().st_size <= MAX_LOG, f"{name}: output limit exceeded")
        return log.read_text(errors="replace")

    def docker(self, *args):
        result = subprocess.run(["docker", *args], capture_output=True, timeout=90)
        check(result.returncode == 0, f"docker {args[0]} failed")
        return result.stdout.decode().strip()

    def database(self):
        if self.backend == "sqlite":
            directory = self.directory / "database"
            directory.mkdir(mode=0o700)
            self.database_file = directory / "gateway.sqlite"
            return "sqlite://" + str(self.database_file), ""
        check(os.environ.get("DOCKER_HOST", "unix:").startswith("unix:") and
              self.docker("context", "inspect", "--format", "{{.Endpoints.docker.Host}}").startswith("unix:"),
              "requires a local Docker socket")
        self.container = "ai-gateway-e2e-" + secrets.token_hex(8)
        password = secrets.token_hex(24)
        database = "ai_gateway_e2e_" + secrets.token_hex(8)
        self.database_name = database
        self.docker(
            "run", "--pull=never", "--detach", "--name", self.container,
            "--label", "ai-gateway.system-e2e=true",
            "--publish", "127.0.0.1::5432",
            "--env", f"POSTGRES_PASSWORD={password}", "--env", f"POSTGRES_DB={database}",
            POSTGRES,
        )
        address = self.docker("port", self.container, "5432/tcp")
        check(address.startswith("127.0.0.1:"), "database must bind only loopback")

        def ready():
            return subprocess.run(
                ["docker", "exec", self.container, "pg_isready", "-h", "127.0.0.1",
                 "-U", "postgres", "-d", database],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=5,
            ).returncode == 0

        wait_until(ready)
        return f"postgres://postgres:{password}@{address}/{database}", password

    def psql(self, sql):
        return self.docker("exec", self.container, "psql", "-U", "postgres", "-d", self.database_name,
                           "-Atc", sql)

    @contextmanager
    def block_intent_writes(self):
        if self.backend == "postgres":
            # Keep the gateway lock session healthy while rejecting new intents.
            self.psql("ALTER TABLE request_intents ADD CONSTRAINT e2e_reject_insert CHECK (false) NOT VALID")
            try:
                yield
            finally:
                self.psql("ALTER TABLE request_intents DROP CONSTRAINT e2e_reject_insert")
        else:
            # Test-only contention: take SQLite's writer lock without mutating application data.
            connection = sqlite3.connect(str(self.database_file), timeout=10)
            try:
                connection.execute("BEGIN IMMEDIATE")
                yield
            finally:
                connection.rollback()
                connection.close()

    def intents(self):
        sql = "SELECT id FROM request_intents"
        if self.backend == "postgres":
            return set(self.psql(sql).splitlines())
        connection = sqlite3.connect(f"file:{self.database_file}?mode=ro", uri=True)
        try:
            return {row[0] for row in connection.execute(sql)}
        finally:
            connection.close()

    def close(self):
        errors = []
        for process in reversed(self.processes):
            try:
                os.killpg(process.pid, signal.SIGTERM)
            except ProcessLookupError:
                continue
            try:
                try:
                    process.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    pass
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                process.wait(timeout=5)
            except (OSError, subprocess.TimeoutExpired):
                errors.append("child process cleanup failed")
        if self.container:
            try:
                self.docker("rm", "--force", "--volumes", self.container)
            except (RuntimeError, subprocess.TimeoutExpired):
                errors.append("database container cleanup failed")
        for collector in self.collectors.values():
            collector.join(timeout=5)
            if collector.is_alive():
                errors.append("output collector did not stop")
        for directory in self.directories:
            try:
                directory.cleanup()
            except OSError:
                errors.append("client directory cleanup failed")
        return errors + self.output_errors


def configure(resources, binary, database_url, public_port, console_port):
    private = resources.directory / "jwt-private.pem"
    public = resources.directory / "jwt-public.pem"
    resources.run(["openssl", "genpkey", "-algorithm", "ED25519", "-out", str(private)], "jwt")
    resources.run(["openssl", "pkey", "-in", str(private), "-pubout", "-out", str(public)], "jwt-public")
    config = resources.directory / "gateway.toml"
    quote = json.dumps
    config.write_text(f"""

[server]
host = "127.0.0.1"
port = {public_port}
shutdown_grace_period_seconds = 5
[database]
url = {quote(database_url)}
max_connections = 5
connect_timeout_seconds = 5
[runtime_config]
reload_interval_seconds = 30
[console]
enabled = true
ui_enabled = {str(resources.browser).lower()}
host = "127.0.0.1"
port = {console_port}
allowed_origins = ["http://localhost:{console_port}"]
[auth]
issuer = "system-e2e"
audience = "system-e2e-console"
key_id = "system-e2e"
access_token_ttl_seconds = 900
refresh_token_ttl_seconds = 3600
signing_key_path = {quote(str(private))}
verification_key_path = {quote(str(public))}
[request_limits]
image_edit_spool_directory = {quote(str(resources.directory / "images"))}
[request_logging]
shutdown_drain_seconds = 5
""")
    if resources.transport_socket:
        with config.open("a") as file:
            file.write(f"[transport]\nsocket = {quote(str(resources.transport_socket))}\n")
    config.chmod(0o600)
    password = secrets.token_urlsafe(24)
    resources.run([
        str(binary), "bootstrap-admin", "--config", str(config),
        "--email", "system-e2e@example.test", "--display-name", "System E2E", "--password-stdin",
    ], "bootstrap", stdin=(password + "\n").encode())
    password = secrets.token_urlsafe(24)
    resources.run([
        str(binary), "reset-admin-password", "--config", str(config),
        "--email", "system-e2e@example.test", "--password-stdin",
    ], "reset-admin-password", stdin=(password + "\n").encode())
    gateway, _ = resources.start([str(binary), str(config)], "gateway")
    resources.gateway = gateway
    console = f"http://localhost:{console_port}"

    def ready():
        check(gateway.poll() is None, "gateway exited before readiness")
        try:
            request(f"http://127.0.0.1:{public_port}", "/health")
            return True
        except URLError:
            return False

    wait_until(ready)
    return console, password


def seed(console, password, upstream, transport):
    login, _ = request(console, "/console/v1/auth/login", "POST", {
        "email": "system-e2e@example.test", "password": password,
    })
    token = login["access_token"]

    def api(path, method="GET", body=None, etag=None):
        return request(console, "/console/v1" + path, method, body, token, etag)

    settings, headers = api("/system/settings")
    check(settings["upstream"]["default_transport"] == "go", "unexpected initial transport")
    settings["upstream"].update(default_transport=transport, connect_timeout_seconds=5, response_header_timeout_seconds=15,
                                stream_idle_timeout_seconds=15)
    api("/system/settings/upstream", "PATCH", settings["upstream"], headers["ETag"])
    settings, headers = api("/system/settings")
    settings["request_retry"]["enabled"] = False
    reliability = {key: settings[key] for key in ("request_retry", "passive_health", "automatic_disable")}
    api("/system/settings/reliability", "PATCH", reliability, headers["ETag"])

    user = login["user"]["id"]
    _, headers = api(f"/users/{user}")
    api(f"/users/{user}", "PATCH", {"balance_amount": "100"}, headers["ETag"])
    group, _ = api("/routing/groups", "POST", {
        "name": "system-e2e", "enabled": True,
    })
    key, _ = api("/api-keys", "POST", {
        "user_id": user, "name": "system-e2e",
        "allowed_group_ids": [group["id"]], "allowed_channel_ids": [],
    })
    upstream_secret = secrets.token_urlsafe(24)
    credential, _ = api("/routing/upstream-credentials", "POST", {
        "name": "System E2E shared identity", "kind": "bearer", "secret": upstream_secret,
        "allowed_base_urls": [upstream], "enabled": True, "transport_kind": transport,
    })
    access, _ = api("/routing/accesses", "POST", {
        "name": "system-e2e", "provider_kind": "general",
        "base_url": upstream, "enabled": True,
    })
    access, _ = api(f"/routing/accesses/{access['id']}")
    check(access["provider_kind"] == "general" and "transport_kind" not in access,
          "unexpected access provider or transport setting")
    channel, _ = api("/routing/logical-channels", "POST", {
        "group_id": group["id"], "access_id": access["id"],
        "name": "system-e2e", "enabled": True, "credential_id": credential["id"],
    })
    api("/routing/logical-channels", "POST", {
        "group_id": group["id"], "access_id": access["id"],
        "name": "system-e2e-disabled-reference", "enabled": False,
        "credential_id": credential["id"],
    })
    capability_settings = {
        "operation": "responses",
        "enabled": True, "available_models": ["e2e-before", "e2e-wire"],
        "request_compression": "default", "auto_disable_allowed": False,
        "test_model": None, "test_pricing_model_id": None,
    }
    capability, _ = api("/routing/capabilities", "POST", {
        "channel_id": channel["id"],
        "settings": capability_settings,
    })
    model, _ = api("/models", "POST", {
        "source_model_id": "e2e-client", "display_name": "System E2E model", "enabled": True,
        "price_unit_tokens": 1000000, "input_unit_price": "1",
        "cached_input_unit_price": "0", "cache_write_unit_price": "0", "output_unit_price": "2",
        "price_effective_at": "2026-01-01T00:00:00Z",
    })
    parent, _ = api("/routing/profiles", "POST", {"model_id": model["id"]})
    ws_capability, _ = api("/routing/capabilities", "POST", {
        "channel_id": channel["id"],
        "settings": {**capability_settings, "operation": "responses-ws"},
    })
    api("/routing/operation-rules", "POST", {
        "model_routing_profile_id": parent["id"], "operation": "responses-ws", "enabled": True,
        "routing_tiers": [{
            "priority": 0, "selection_strategy": "weighted_round_robin",
            "candidates": [{"capability_id": ws_capability["id"], "upstream_model": "e2e-wire", "weight": 1}],
        }],
    })
    protocol, _ = api("/routing/operation-rules", "POST", {
        "model_routing_profile_id": parent["id"], "operation": "responses", "enabled": True,
        "routing_tiers": [{
            "priority": 0, "selection_strategy": "weighted_round_robin",
            "candidates": [{"capability_id": capability["id"], "upstream_model": "e2e-before", "weight": 1}],
        }],
    })
    path = f"/routing/operation-rules/{protocol['id']}"
    return {
        "console": console, "password": password, "token": token, "user_id": user,
        "api_key": key["secret"], "api_key_id": key["id"], "channel_id": capability["id"],
        "websocket_channel_id": ws_capability["id"],
        "logical_channel_id": channel["id"], "access_id": access["id"],
        "channel_group_id": group["id"], "protocol_path": path,
        "upstream_credential_id": credential["id"], "upstream_secret": upstream_secret,
    }


def exercise_group_membership(data):
    def visible():
        models, _ = request(data["public"], "/v1/models", token=data["api_key"])
        return any(model["id"] == "e2e-client" for model in models["data"])

    token = data["token"]
    console = data["console"]
    path = f"/console/v1/routing/logical-channels/{data['logical_channel_id']}"
    def move(group_id):
        channel, headers = request(console, path, token=token)
        update = {k: channel[k] for k in (
            "access_id", "credential_id", "name", "enabled", "allow_extra_credits",
            "allowed_clients", "lock_session", "filter_client_metadata", "upstream_session_header", "upstream_user_agent",
        )}
        request(console, path, "PUT", {**update, "group_id": group_id}, token, headers["ETag"])

    check(visible(), "a group key must see channels created after issuance")
    other, _ = request(console, "/console/v1/routing/groups", "POST", {"name": "outside-key", "enabled": True}, token)
    move(other["id"])
    check(not visible(), "a group key must lose a channel moved out of its scope")
    move(data["channel_group_id"])
    check(visible(), "a group key must regain a channel moved back into scope")
    return {"id": "dynamic-group-membership", "status": "passed"}


def set_upstream(data, url):
    def api(path, method="GET", body=None, etag=None):
        return request(data["console"], "/console/v1" + path, method, body, data["token"], etag)

    credential_path = f"/routing/upstream-credentials/{data['upstream_credential_id']}"
    credential, headers = api(credential_path)
    check(credential["transport_kind"] == data["transport"], "credential lost its transport after rotation")
    api(credential_path, "PUT", {
        "name": credential["name"], "kind": credential["kind"], "enabled": credential["enabled"],
        "header_name": credential["header_name"],
        "allowed_base_urls": sorted(set(credential["allowed_base_urls"] + [url])),
    }, headers["ETag"])
    path = f"/routing/accesses/{data['access_id']}"
    access, headers = api(path)
    api(path, "PUT", {
        "name": access["name"], "provider_kind": access["provider_kind"],
        "base_url": url, "enabled": access["enabled"],
        "connect_timeout_ms": access["connect_timeout_ms"],
        "response_header_timeout_ms": access["response_header_timeout_ms"],
        "stream_idle_timeout_ms": access["stream_idle_timeout_ms"],
    }, headers["ETag"])


def api_route_edit(data):
    def api(path, method="GET", body=None, etag=None):
        return request(data["console"], "/console/v1" + path, method, body, data["token"], etag)

    path = f"/routing/upstream-credentials/{data['upstream_credential_id']}"
    credential, headers = api(path)
    update = {k: credential[k] for k in ("name", "kind", "enabled", "header_name", "allowed_base_urls")}
    api(path, "PUT", {**update, "secret": data["upstream_rotated_secret"]}, headers["ETag"])
    rule, headers = api(data["protocol_path"])
    api(data["protocol_path"], "PUT", {
        "model_routing_profile_id": rule["model_routing_profile_id"], "operation": "responses", "enabled": True,
        "routing_tiers": [{"priority": 0, "selection_strategy": "weighted_round_robin", "candidates": [{
            "capability_id": data["channel_id"], "upstream_model": "e2e-wire", "weight": 7}]}],
    }, headers["ETag"])
    reply, _ = request(data["public"], "/v1/responses", "POST", {
        "model": "e2e-client", "input": "Reply E2E_TEXT_OK", "stream": False,
    }, token=data["api_key"])
    check(reply["output"][0]["content"][0]["text"] == "E2E_TEXT_OK", "unexpected response after edit")
    return {"id": "api-route-to-settlement", "status": "passed"}


def tool_cycle(data, marker, websocket=False):
    from websockets.sync.client import connect

    headers = {"Authorization": "Bearer " + data["api_key"]}
    url = data["public"] + "/v1/responses"
    body = {"model": "e2e-client", "stream": True, "tools": [{"type": "function", "name": "read"}]}

    def generate():
        if websocket:
            ws.send(json.dumps({**body, "type": "response.create"}))
            for _ in range(64):
                event = json.loads(ws.recv(timeout=5))
                if event["type"] == "response.completed":
                    return event["response"]
        else:
            req = Request(url, data=json.dumps(body).encode(), headers={**headers, "Content-Type": "application/json"})
            with HTTP.open(req, timeout=10) as response:
                wire = response.read(MAX_LOG + 1)
                check(len(wire) <= MAX_LOG, "SSE evidence too large")
                events = [json.loads(line[5:]) for line in wire.splitlines() if line.startswith(b"data:")]
                check(events[0]["type"] == "response.created" and events[-1]["type"] == "response.completed",
                      "missing SSE lifecycle")
                return events[-1]["response"]
        raise RuntimeError("missing WS terminal")

    session = connect(url.replace("http:", "ws:"), proxy=None, additional_headers=headers,
                      open_timeout=5, close_timeout=2) if websocket else nullcontext()
    with session as ws:
        first = generate()
        tool, = first["output"]
        check(tool["type"] == "function_call" and tool["name"] == "read"
              and json.loads(tool["arguments"]) == {"path": "marker.txt"}, "unexpected synthetic tool")
        body["previous_response_id"] = first["id"]
        body["input"] = [{"type": "function_call_output", "call_id": tool["call_id"], "output": marker}]
        check(generate()["output"][0]["content"][0]["text"] == "E2E_TOOL_OK", "missing final response")


def run_codex(resources, binary, data, marker, websocket=False):
    name = "codex-ws" if websocket else "codex-http"
    version = resources.run([binary, "--version"], name + "-version").strip().splitlines()[-1]
    check(version == CODEX_VERSION, f"requires {CODEX_VERSION}, got {version}")
    home = resources.directory / (name + "-home")
    # Keep cwd outside any repository so the CLI cannot inherit its AGENTS or
    # project configuration. CODEX_HOME must not be nested under the child's
    # TMPDIR, or Codex refuses to create its sandbox helper aliases.
    directory = tempfile.TemporaryDirectory(prefix="ai-gateway-cli-")
    resources.directories.append(directory)
    work = Path(directory.name)
    home.mkdir()
    (work / "marker.txt").write_text(marker)
    (home / "config.toml").write_text(f"""
model = "e2e-client"
model_provider = "system_e2e"
approval_policy = "never"
sandbox_mode = "read-only"
[model_providers.system_e2e]
name = "Loopback fixture"
base_url = "{data['public']}/v1"
env_key = "SYSTEM_E2E_KEY"
wire_api = "responses"
supports_websockets = {str(websocket).lower()}
request_max_retries = 0
stream_max_retries = 0
""")
    output = work / "answer.txt"
    resources.run([
        binary, "exec", "--json", "--ephemeral", "--skip-git-repo-check", "--output-last-message", str(output),
        "Read marker.txt with the shell tool. Then reply E2E_TOOL_OK. Do not use network or write files.",
    ], name, env={**resources.env, "CODEX_HOME": str(home), "SYSTEM_E2E_KEY": data["api_key"]},
        cwd=work)
    check(output.read_text().strip() == "E2E_TOOL_OK", "CLI final output mismatch")
    return version


def run_pi(resources, binary, data, marker):
    env = {**resources.env, "PI_OFFLINE": "1", "PI_TELEMETRY": "0"}
    version = resources.run([binary, "--version"], "pi-version", env=env).strip()
    check(version == CLIENTS["pi"]["version_output"], "Pi version mismatch")
    home = resources.directory / "pi-home"
    home.mkdir()
    directory = tempfile.TemporaryDirectory(prefix="ai-gateway-pi-")
    resources.directories.append(directory)
    work = Path(directory.name)
    (work / "marker.txt").write_text(marker)
    (home / "models.json").write_text(json.dumps({"providers": {"system-e2e": {
        "baseUrl": data["public"] + "/v1", "api": "openai-responses",
        "apiKey": "$SYSTEM_E2E_KEY", "models": [{"id": "e2e-client"}],
    }}}))
    output = resources.run([
        binary, "--mode", "json", "--no-session", "--offline", "--no-approve",
        "--no-context-files", "--no-extensions", "--no-skills", "--no-prompt-templates",
        "--no-themes", "--provider", "system-e2e", "--model", "e2e-client",
        "--tools", "read", "--thinking", "off",
        "Read marker.txt with the read tool, then reply E2E_TOOL_OK.",
    ], "pi", env={**env, "PI_CODING_AGENT_DIR": str(home), "SYSTEM_E2E_KEY": data["api_key"]}, cwd=work)
    validate_pi_output(output, marker)
    return version


def validate_pi_output(output, marker):
    events = [json.loads(line) for line in output.split("\n") if line]
    tools = [event for event in events if event["type"] == "tool_execution_end"]
    check(len(tools) == 1 and tools[0]["isError"] is False, "Pi tool execution failed")
    check(tools[0]["toolName"] == "read" and marker in json.dumps(tools[0]["result"]), "Pi read evidence missing")
    check(tools[0]["toolCallId"].split("|", 1)[0] == "call_system_e2e", "Pi tool ID mismatch")
    check(sum(event["type"] == "agent_end" for event in events) == 1, "Pi agent end missing")
    finals = [event["message"] for event in events if event["type"] == "message_end"
              and event["message"]["role"] == "assistant"]
    check(finals and finals[-1]["stopReason"] == "stop", "Pi terminal event missing")
    check(any(part.get("text") == "E2E_TOOL_OK" for part in finals[-1]["content"]), "Pi final text mismatch")


def settled_request_logs(data, key_id, expected_count):
    settled = []

    def ready():
        nonlocal settled
        logs_page, _ = request(data["console"], f"/console/v1/request-logs?api_key_id={key_id}", token=data["token"])
        logs = logs_page["items"]
        if len(logs) != expected_count or any(log["billed_at"] is None for log in logs):
            return False
        settled = logs
        return True

    wait_until(ready)
    check(len({log["id"] for log in settled}) == expected_count, "duplicate settled request ID")
    return settled


def websocket_warmup_id(http_ids, settled, request_kinds):
    # The CLI sends sequential creates. Match fixture arrival order against the
    # new requests' start times, without using their usage to identify warmup.
    phase = [log for log in settled if log["id"] not in http_ids]
    check(len(phase) == len(request_kinds) and all(log["request_protocol"] == "websocket" for log in phase),
          "unexpected WebSocket phase transport or count")
    starts = {datetime.fromisoformat(log["started_at"]): log["id"] for log in phase}
    check(len(starts) == len(phase), "ambiguous WebSocket start order")
    return next((starts[time] for time, kind in zip(sorted(starts), request_kinds) if kind == "warmup"), None)


def verify_settlement(data, protocols, warmup_id=None):
    def api(path):
        return request(data["console"], "/console/v1" + path, token=data["token"])[0]

    settled = settled_request_logs(data, data["api_key_id"], len(protocols))
    check(Counter(log["request_protocol"] for log in settled) == Counter(protocols),
          "unexpected request transport or HTTP fallback")
    check(warmup_id is None or any(log["id"] == warmup_id and log["request_protocol"] == "websocket"
                                   for log in settled), "WebSocket warmup settlement missing")
    for log in settled:
        check(log["outcome"] == "succeeded" and log["response_status_code"] == 200, "request failed")
        check(log["client_model"] == "e2e-client" and log["upstream_model"] == "e2e-wire", "log model mismatch")
        check(log["response_model"] == "e2e-snapshot", "upstream response model mismatch")
        websocket = log["request_protocol"] == "websocket"
        check(log["channel_id"] == data["websocket_channel_id" if websocket else "channel_id"], "log channel mismatch")
        check(log["api_operation"] == ("responses-ws" if websocket else "responses"), "log operation mismatch")
        zero = log["id"] == warmup_id
        check((log["input_tokens"], log["output_tokens"]) == ((0, 0) if zero else (5, 2)),
              "usage mismatch for WebSocket warmup or generation")
        check(Decimal(log["cost_amount"]) == Decimal("0" if zero else "0.000009"), "cost mismatch")
    expected = Decimal("0.000009") * (len(protocols) - (warmup_id is not None))
    check(Decimal(api("/me")["balance_amount"]) == Decimal("100") - expected, "balance mismatch")
    check(Decimal(api(f"/api-keys/{data['api_key_id']}")["quota_used_amount"]) == expected, "key usage mismatch")
    return {"logs": len(settled), "cost": str(expected), "billed": True}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=ROOT / "bin/ai-gateway")
    parser.add_argument("--backend", choices=("postgres", "sqlite"), default="postgres")
    parser.add_argument("--browser", action="store_true", help="edit through Playwright instead of Console API")
    parser.add_argument("--clients", action="store_true", help="use pinned Codex and Pi CLIs instead of Python")
    parser.add_argument("--transport-socket", type=Path, help="use a running Rust transport at this Unix socket")
    parser.add_argument("--codex", default=shutil.which("codex"))
    parser.add_argument("--pi", default=shutil.which("pi"))
    parser.add_argument("--output", type=Path, help="new directory under target/system-e2e")
    args = parser.parse_args()
    output = (args.output or ROOT / "target/system-e2e" / secrets.token_hex(8)).resolve()
    check(output.is_relative_to(ROOT / "target/system-e2e"), "output must be under target/system-e2e")
    os.umask(0o077)
    output.mkdir(parents=True, exist_ok=False)
    report = {"version": 1, "status": "failed", "stage": "preflight", "scenarios": []}
    secret_values = []
    interrupted = False

    def interrupt(_signum, _frame):
        raise InterruptedError("system E2E interrupted")

    previous = {sig: signal.signal(sig, interrupt) for sig in (signal.SIGINT, signal.SIGTERM)}
    with tempfile.TemporaryDirectory(prefix="gw-e2e-") as temporary:
        resources = Resources(Path(temporary), args.backend)
        try:
            check(args.binary.is_file(), "build the Go gateway or supply --binary")
            resources.browser = args.browser
            if args.clients:
                check(args.codex and args.pi, "install the pinned Codex and Pi CLIs")
            if args.transport_socket:
                check(args.transport_socket.is_absolute() and args.transport_socket.is_socket(),
                      "transport requires an absolute Unix socket path")
                resources.transport_socket = args.transport_socket
            report["transport"] = "rust" if resources.transport_socket else "go"
            from usage_normalization import exercise_usage_normalization
            for command in ("openssl", *(("node",) if args.browser else ()),
                            *(("docker",) if args.backend == "postgres" else ())):
                check(shutil.which(command), f"{command} is required")
            report["client_mode"] = "cli" if args.clients else "python"
            report["source_commit"] = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT).decode().strip()
            report["working_tree_dirty"] = bool(subprocess.check_output(["git", "status", "--porcelain"], cwd=ROOT))
            with args.binary.open("rb") as binary:
                report["binary_sha256"] = hashlib.file_digest(binary, "sha256").hexdigest()
            harness = hashlib.sha256()
            for area in ("e2e", "mock"):
                for path in sorted((ROOT / area).rglob("*")):
                    if path.suffix in (".py", ".mjs", ".json", ".c", ".txt"):
                        harness.update(str(path.relative_to(ROOT)).encode())
                        harness.update(path.read_bytes())
            report["harness_sha256"] = harness.hexdigest()
            report["backend"] = args.backend
            if args.backend == "postgres":
                report["postgres_image"] = POSTGRES
            report["stage"] = "database"
            database, db_password = resources.database()
            secret_values.extend([database, db_password])
            public_port, console_port = free_port(), free_port()
            check(public_port != console_port, "listener port collision")
            report["stage"] = "bootstrap"
            console, password = configure(resources, args.binary.resolve(), database, public_port, console_port)
            secret_values.append(password)
            marker = secrets.token_hex(24)
            rotated_secret = secrets.token_urlsafe(24)
            with Upstream(marker, secret=rotated_secret) as upstream:
                report["stage"] = "provision"
                data = seed(console, password, upstream.url, report["transport"])
                data["transport"] = report["transport"]
                data["upstream_rotated_secret"] = rotated_secret
                secret_values.extend([data["token"], data["api_key"], data["upstream_secret"], data["upstream_rotated_secret"]])
                data["public"] = f"http://127.0.0.1:{public_port}"
                report["stage"] = "group-membership"
                report["scenarios"].append(exercise_group_membership(data))
                report["stage"] = "provider-settings"
                report["scenarios"].append(exercise_providers(data))
                report["stage"] = "codex-oauth"
                report["scenarios"].append(exercise_codex_oauth(data))
                if args.browser:
                    report["stage"] = "browser"
                    browser_env = {
                        **resources.env,
                        "PLAYWRIGHT_BROWSERS_PATH": os.environ.get(
                            "PLAYWRIGHT_BROWSERS_PATH", str(Path.home() / ".cache/ms-playwright")),
                    }
                    browser = resources.run(["node", str(ROOT / "e2e/browser.mjs")], "browser",
                                            env=browser_env, stdin=json.dumps(data).encode())
                    report["scenarios"].append(json.loads(browser))
                else:
                    report["stage"] = "route-edit"
                    report["scenarios"].append(api_route_edit(data))
                protocols = ["non_stream"]
                verify_settlement(data, protocols)
                report["stage"] = "responses-sse"
                if args.clients:
                    report["codex_version"] = run_codex(resources, args.codex, data, marker)
                else:
                    tool_cycle(data, marker)
                check(upstream.scenario.tool_completed, "tool loop not completed")
                check(not upstream.scenario.errors, "fixture rejected a request")
                check(len(upstream.scenario.evidence) == 3, "unexpected upstream request count")
                report["scenarios"].append({"id": "responses-tool-cycle", "status": "passed"})
                report["upstream"] = upstream.scenario.evidence
                report["stage"] = "settlement"
                protocols += ["sse"] * 2
                report["settlement"] = verify_settlement(data, protocols)
                http_ids = {log["id"] for log in settled_request_logs(data, data["api_key_id"], len(protocols))}
            report["stage"] = "responses-websocket"
            with WebSocketUpstream(marker, secret=rotated_secret) as upstream:
                set_upstream(data, upstream.url)
                if args.clients:
                    run_codex(resources, args.codex, data, marker, websocket=True)
                else:
                    tool_cycle(data, marker, websocket=True)
                check(upstream.scenario.tool_completed and not upstream.errors
                      and not upstream.scenario.errors, "WS tool/continuation contract failed")
                evidence = upstream.scenario.evidence
                check(len(evidence) == 2 and len({entry["connection"] for entry in evidence}) == 1,
                      "WS tool cycle did not use one connection")
                check(evidence[1]["previous_response_id"] == "resp_e2e_0", "WS continuation missing")
                warmups = upstream.warmups
                protocols += ["websocket"] * (2 + warmups)
                warmup_id = websocket_warmup_id(
                    http_ids, settled_request_logs(data, data["api_key_id"], len(protocols)), upstream.request_kinds,
                )
                verify_settlement(data, protocols, warmup_id)
                report["upstream"].extend(evidence)
                report["scenarios"].append({"id": "responses-ws-tool-cycle", "status": "passed",
                                            "warmups": warmups})
            if args.clients:
                report["stage"] = "pi-responses"
                with Upstream(marker, secret=rotated_secret) as upstream:
                    set_upstream(data, upstream.url)
                    report["pi_version"] = run_pi(resources, args.pi, data, marker)
                    check(upstream.scenario.tool_completed and not upstream.scenario.errors
                          and len(upstream.scenario.evidence) == 2, "Pi upstream evidence missing")
                    report["upstream"].extend(upstream.scenario.evidence)
                    report["scenarios"].append({"id": "pi-responses-tool-cycle", "status": "passed"})
                report["stage"] = "settlement"
                protocols += ["sse"] * 2
                report["settlement"] = verify_settlement(data, protocols, warmup_id)
            report["stage"] = "durability-faults"
            from faults import exercise_faults
            faults, settlement = exercise_faults(
                resources, args.binary.resolve(), data, protocols, warmup_id,
            )
            report["scenarios"].extend(faults)
            report["settlement"] = settlement
            if args.backend == "sqlite":
                report["stage"] = "sqlite-backup-restore"
                from sqlite_recovery import exercise_backup
                report["scenarios"].extend(exercise_backup(resources, args.binary.resolve(), data, protocols, warmup_id))
            report["stage"] = "usage-normalization"
            scenarios, usage_settlement = exercise_usage_normalization(resources, data)
            report["scenarios"].extend(scenarios)
            report["usage_settlement"] = usage_settlement
            report["verified_durable_logs"] = (
                settlement["logs"] + usage_settlement["logs"]
            )
            report["status"] = "passed"
        except Exception as error:
            interrupted = isinstance(error, (InterruptedError, KeyboardInterrupt))
            report["error"] = redact(str(error), secret_values + resources.secret_values)[:4000]
        finally:
            for sig in previous:
                signal.signal(sig, signal.SIG_IGN)
            cleanup = resources.close()
            report["cleanup"] = {"status": "failed" if cleanup else "passed", "errors": cleanup}
            if cleanup:
                report["status"] = "failed"
            if report["status"] != "passed":
                for path in resources.directory.glob("*.log"):
                    with path.open("rb") as file:
                        file.seek(max(0, path.stat().st_size - 16384))
                        text = file.read(16384).decode(errors="replace")
                    (output / path.name).write_text(redact(text, secret_values + resources.secret_values))
            (output / "report.json").write_text(json.dumps(report, indent=2) + "\n")
            for sig, handler in previous.items():
                signal.signal(sig, handler)
    print(f"system E2E: {report['status']} — {output / 'report.json'}")
    if "error" in report:
        print(f"{report['stage']}: {report['error']}", file=sys.stderr)
    return 130 if interrupted else (0 if report["status"] == "passed" else 1)


if __name__ == "__main__":
    sys.exit(main())
