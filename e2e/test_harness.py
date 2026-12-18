"""Offline contract and lifecycle tests; never start Docker or paid upstreams."""

import json
import io
import hashlib
import os
from pathlib import Path
import signal
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

from run import (
    Resources, exercise_codex_oauth, exercise_connector, connector_config, redact,
    verify_oauth_plan, verify_settlement, websocket_warmup_id,
)
from mock.upstream import CONTRACT, MAX_REQUESTS, Scenario, Upstream
from run import request


def tool_request(**extra):
    return {
        "model": "e2e-wire", "stream": True,
        "tools": [{"type": "function", "name": "exec_command"}], **extra,
    }


class ScenarioTests(unittest.TestCase):
    def test_actual_tool_output_required(self):
        fixture = Scenario("random-marker")
        events, response = fixture.respond(tool_request())
        call = response["output"][0]
        self.assertEqual(call["type"], "function_call")
        self.assertEqual(json.loads(call["arguments"])["cmd"], "cat marker.txt")
        self.assertNotIn("random-marker", json.dumps(events))
        self.assertFalse(fixture.tool_completed)
        fixture.respond(tool_request(input=[{
            "type": "function_call_output", "call_id": call["call_id"],
            "output": "Process exited with code 0\nrandom-marker",
        }]))
        self.assertTrue(fixture.tool_completed)
        self.assertEqual(len(fixture.evidence), 2)
        with self.assertRaisesRegex(ValueError, "third"):
            fixture.respond(tool_request())

    def test_fake_final_text_wrong_call_id_and_wrong_output_fail(self):
        for entry in (
            {"type": "message", "role": "assistant", "content": "E2E_TOOL_OK"},
            {"type": "function_call_output", "call_id": "wrong", "output": "random-marker"},
            {"type": "function_call_output", "call_id": "call_system_e2e", "output": "error"},
        ):
            fixture = Scenario("random-marker")
            fixture.respond(tool_request())
            with self.assertRaisesRegex(ValueError, "tool output missing"):
                fixture.respond(tool_request(input=[entry]))
            self.assertFalse(fixture.tool_completed)

    def test_wrong_model_unknown_tool_and_request_limit_fail(self):
        fixture = Scenario("marker")
        with self.assertRaisesRegex(ValueError, "model rewrite"):
            fixture.respond({"model": "e2e-client"})
        with self.assertRaisesRegex(ValueError, "supported shell"):
            fixture.respond(tool_request(tools=[{"type": "function", "name": "network"}]))
        for _ in range(MAX_REQUESTS * 2):
            try:
                fixture.respond({"model": "e2e-wire"})
            except ValueError:
                pass
        self.assertLessEqual(len(fixture.errors), MAX_REQUESTS)
        self.assertLessEqual(len(fixture.evidence), MAX_REQUESTS)

    def test_stream_lifecycle_and_usage(self):
        fixture = Scenario("marker")
        events, response = fixture.respond({"model": "e2e-wire", "stream": True})
        self.assertEqual(events[0]["type"], "response.created")
        self.assertEqual(events[-1]["type"], "response.completed")
        self.assertEqual(events[-1]["response"]["status"], "completed")
        self.assertEqual(response["usage"], {"input_tokens": 5, "output_tokens": 2, "total_tokens": 7})
        self.assertEqual([event["sequence_number"] for event in events], list(range(len(events))))
        self.assertEqual(response["output"][0]["content"][0]["text"], "E2E_TEXT_OK")
        self.assertEqual(CONTRACT["version"], 1)

    def test_http_fixture_and_shutdown(self):
        with Upstream("marker", secret="rotated") as fixture:
            for token in (None, "stale"):
                with self.assertRaisesRegex(RuntimeError, "HTTP 400"):
                    request(fixture.url, "/v1/responses", "POST", {"model": "e2e-wire"}, token=token)
            self.assertEqual(fixture.scenario.evidence, [])
            self.assertEqual(fixture.post_count, 2)
            body, _ = request(fixture.url, "/v1/responses", "POST", {"model": "e2e-wire"}, token="rotated")
            self.assertEqual(body["status"], "completed")
            with self.assertRaisesRegex(RuntimeError, "HTTP 400"):
                request(fixture.url, "/unexpected", "POST", {"model": "e2e-wire"}, token="rotated")
        self.assertFalse(fixture.thread.is_alive())


class HarnessTests(unittest.TestCase):
    def test_http_error_codes_accept_console_and_data_plane_shapes_without_echoing(self):
        for body in (
            {"error": "codex_oauth_state_mismatch"},
            {"error": {"code": "codex_oauth_state_mismatch"}},
        ):
            error = HTTPError("http://localhost", 422, "rejected", {},
                              io.BytesIO(json.dumps(body).encode()))
            with patch("run.HTTP.open", side_effect=error):
                with self.assertRaisesRegex(RuntimeError, "codex_oauth_state_mismatch"):
                    request("http://localhost", "/test")
        error = HTTPError("http://localhost", 422, "rejected", {},
                          io.BytesIO(b'{"error":"echoed private request"}'))
        with patch("run.HTTP.open", side_effect=error):
            with self.assertRaisesRegex(RuntimeError, r"\(unknown\)"):
                request("http://localhost", "/test")

    def test_connector_path_and_digest(self):
        with self.assertRaisesRegex(RuntimeError, "absolute"):
            connector_config(Path("relative"))
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'fixture"quoted'
            path.write_bytes(b"synthetic executable")
            for mode in (0o444, 0o777):
                path.chmod(mode)
                with self.assertRaisesRegex(RuntimeError, "unsafe"):
                    connector_config(path)
            path.chmod(0o755)
            self.assertEqual(connector_config(path), {
                "executable": str(path), "sha256": hashlib.sha256(path.read_bytes()).hexdigest()})
            link = path.with_name("link")
            link.symlink_to(path)
            with self.assertRaisesRegex(RuntimeError, "symlinks"):
                connector_config(link)

    def test_codex_oauth_requires_provider_plan_and_rejects_state_without_exchange(self):
        flow = {
            "flow_id": "synthetic-flow",
            "expires_at": "2026-09-16T00:15:00Z",
            "authorization_url": "https://auth.openai.com/oauth/authorize?"
            "response_type=code&code_challenge_method=S256&"
            "redirect_uri=http%3A%2F%2Flocalhost%3A1455%2Fauth%2Fcallback&"
            f"state={'s' * 43}&code_challenge={'c' * 43}",
        }
        verify_oauth_plan(flow)
        for url in (
            flow["authorization_url"].replace("auth.openai.com", "unexpected.test"),
            flow["authorization_url"].replace("S256", "plain"),
            flow["authorization_url"].replace("code_challenge=", "missing="),
        ):
            with self.assertRaises(RuntimeError):
                verify_oauth_plan({**flow, "authorization_url": url})
        data = {"console": "http://localhost", "token": "synthetic"}
        with patch("run.request", side_effect=[
            (flow, {}), RuntimeError("HTTP 422 (codex_oauth_state_mismatch)"),
        ]) as api:
            self.assertEqual(exercise_codex_oauth(data)["status"], "passed")
            self.assertEqual(api.call_count, 2)
            self.assertIn("incorrect-synthetic-state", api.call_args.args[3]["callback_url"])
        for completion in (({}, {}), RuntimeError("HTTP 502 (codex_upstream_unavailable)")):
            with patch("run.request", side_effect=[(flow, {}), completion]):
                with self.assertRaises(RuntimeError):
                    exercise_codex_oauth(data)

    def test_connector_rejects_digest_mismatch_before_settings_write(self):
        data = {"console": "http://localhost", "token": "test"}
        with patch("run.request", return_value=({"status": "active", "artifact_digest": "different"}, {})) as api:
            with self.assertRaisesRegex(RuntimeError, "identity"):
                exercise_connector(data, "expected")
            self.assertEqual(api.call_count, 1)

    def test_child_temp_directory_does_not_enclose_client_homes(self):
        with tempfile.TemporaryDirectory() as directory:
            resources = Resources(Path(directory))
            temporary = Path(resources.env["TMPDIR"])
            self.assertTrue(temporary.is_dir())
            self.assertTrue(temporary.is_relative_to(resources.directory))
            for name in ("codex-http-home", "codex-ws-home"):
                self.assertFalse((resources.directory / name).is_relative_to(temporary))
            self.assertEqual(resources.close(), [])

    def test_redaction(self):
        text = redact("postgres://u:secret@host/db Bearer jwt-token\npassword secret", ["secret"])
        self.assertNotIn("secret", text)
        self.assertNotIn("jwt-token", text)

    def test_failed_and_timed_out_children_are_reaped(self):
        for code, timeout, expected in [
            ("raise SystemExit(3)", 5, RuntimeError),
            ("import time; time.sleep(60)", 0.1, TimeoutError),
        ]:
            with tempfile.TemporaryDirectory() as directory:
                resources = Resources(Path(directory))
                try:
                    with self.assertRaises(expected):
                        resources.run([sys.executable, "-c", code], "child", timeout=timeout)
                finally:
                    self.assertEqual(resources.close(), [])
                for process in resources.processes:
                    self.assertIsNotNone(process.poll())
                    with self.assertRaises(ProcessLookupError):
                        os.killpg(process.pid, signal.SIGCONT)

    def test_cleanup_failure_is_reportable(self):
        with tempfile.TemporaryDirectory() as directory:
            resources = Resources(Path(directory))
            resources.container = "only-this-test-container"
            with patch.object(resources, "docker", side_effect=RuntimeError("failed")) as docker:
                self.assertEqual(resources.close(), ["database container cleanup failed"])
                docker.assert_called_once_with("rm", "--force", "--volumes", "only-this-test-container")

    def test_background_output_is_bounded_and_fails_cleanup(self):
        with tempfile.TemporaryDirectory() as directory:
            resources = Resources(Path(directory))
            with patch("run.MAX_LOG", 1024):
                process, log = resources.start(
                    [sys.executable, "-c", "import sys; sys.stdout.write('x' * 100000)"], "noisy")
                process.wait(timeout=5)
                errors = resources.close()
            self.assertIn("noisy: output limit exceeded", errors)
            self.assertLessEqual(log.stat().st_size, 1024)

    def test_settlement_rejects_wrong_cost_and_balance(self):
        log = {
            "id": "generation", "billed_at": "2026-09-16T00:00:00Z", "outcome": "succeeded",
            "response_status_code": 200, "client_model": "e2e-client",
            "upstream_model": "e2e-wire", "response_model": "e2e-snapshot", "channel_id": "channel",
            "request_protocol": "sse", "api_operation": "responses",
            "input_tokens": 5, "output_tokens": 2, "cost_amount": "0.000009",
        }
        data = {"console": "http://localhost", "token": "test", "api_key_id": "key", "channel_id": "channel"}
        for cost, balance, expected in [
            ("0", "99.999991", "cost mismatch"),
            ("0.000009", "100", "balance mismatch"),
        ]:
            def fake_request(_base, path, **_kwargs):
                if "request-logs" in path:
                    return {"items": [{**log, "cost_amount": cost}], "next_cursor": None}, {}
                return {"balance_amount": balance}, {}

            with patch("run.request", side_effect=fake_request):
                with self.assertRaisesRegex(RuntimeError, expected):
                    verify_settlement(data, ["sse"])

    def test_settlement_matches_warmup_to_upstream_observed_request_not_zero_usage(self):
        base = {
            "billed_at": "2026-09-16T00:00:01Z", "outcome": "succeeded", "response_status_code": 200,
            "client_model": "e2e-client", "upstream_model": "e2e-wire", "response_model": "e2e-snapshot", "channel_id": "socket-channel",
            "api_operation": "responses-ws", "request_protocol": "websocket", "input_tokens": 5,
            "output_tokens": 2, "cost_amount": "0.000009",
        }
        def dated(kind, second, **changes):
            return {**base, "id": kind, "started_at": f"2026-09-16T00:00:00.{second}Z", **changes}
        logs = [dated("final", 4), dated("tool", 3),
                dated("warmup", 2, input_tokens=0, output_tokens=0, cost_amount="0"),
                dated("http", 1, request_protocol="sse", api_operation="responses", channel_id="channel")]
        data = {"console": "http://localhost", "token": "test", "api_key_id": "key",
                "channel_id": "channel", "websocket_channel_id": "socket-channel"}
        protocols = ["sse"] + ["websocket"] * 3
        for swap_with in (None, "http", "tool"):
            with self.subTest(swap_with=swap_with):
                rows = {log["id"]: dict(log) for log in logs}
                if swap_with:
                    for field in ("input_tokens", "output_tokens", "cost_amount"):
                        rows["warmup"][field], rows[swap_with][field] = rows[swap_with][field], rows["warmup"][field]
                def api(_base, path, **_kwargs):
                    if "request-logs" in path:
                        return {"items": list(rows.values()), "next_cursor": None}, {}
                    return {"quota_used_amount": "0.000027", "balance_amount": "99.999973"}, {}
                warmup_id = websocket_warmup_id({"http"}, rows.values(), ["warmup", "generation", "generation"])
                self.assertEqual(warmup_id, "warmup")
                with patch("run.request", side_effect=api):
                    if swap_with:
                        with self.assertRaisesRegex(RuntimeError, "usage mismatch"):
                            verify_settlement(data, protocols, warmup_id)
                    else:
                        self.assertEqual(verify_settlement(data, protocols, warmup_id)["cost"], "0.000027")


if __name__ == "__main__":
    unittest.main()
