"""Negative protocol oracles, without a gateway."""

import copy
import json
import unittest

from websockets.exceptions import ConnectionClosedError
from websockets.sync.client import connect

from mock.websocket import WebSocketUpstream
from run import validate_pi_output


def create(**extra):
    return {
        "type": "response.create", "model": "e2e-wire",
        "tools": [{"type": "function", "name": "exec_command"}], **extra,
    }


def generate(socket, body):
    socket.send(json.dumps(body))
    while True:
        event = json.loads(socket.recv(timeout=5))
        if event["type"] == "response.completed":
            return event["response"]


def open_socket(upstream, secret="rotated"):
    url = upstream.url.replace("http:", "ws:") + "/v1/responses"
    return connect(url, proxy=None, additional_headers={"Authorization": f"Bearer {secret}"})


class WebSocketTests(unittest.TestCase):
    def test_stale_handshake_cannot_start_a_generation(self):
        with WebSocketUpstream("marker", secret="rotated") as upstream:
            with open_socket(upstream, "stale") as socket, self.assertRaises(ConnectionClosedError):
                generate(socket, create())
            self.assertEqual(upstream.errors, ["unexpected upstream credential"])
            self.assertEqual(upstream.scenario.evidence, [])

    def test_warmup_does_not_count_as_tool_success(self):
        with WebSocketUpstream("marker", secret="rotated") as upstream:
            with open_socket(upstream) as socket:
                response = generate(socket, create(generate=False))
                self.assertEqual(response["usage"]["input_tokens"], 0)
                self.assertEqual(upstream.scenario.evidence, [])
                self.assertFalse(upstream.scenario.tool_completed)
                response = generate(socket, create(previous_response_id=response["id"]))
                final = generate(socket, create(previous_response_id=response["id"], input=[{
                    "type": "function_call_output", "call_id": "call_system_e2e", "output": "marker",
                }]))
                self.assertEqual(final["output"][0]["content"][0]["text"], "E2E_TOOL_OK")
                self.assertTrue(upstream.scenario.tool_completed)
                self.assertEqual(upstream.errors, [])

    def test_missing_or_wrong_continuation_is_rejected(self):
        for previous in (None, "resp_wrong"):
            with WebSocketUpstream("marker", secret="rotated") as upstream:
                with open_socket(upstream) as socket:
                    generate(socket, create())
                    body = create(input=[{
                        "type": "function_call_output", "call_id": "call_system_e2e", "output": "marker",
                    }])
                    if previous:
                        body["previous_response_id"] = previous
                    with self.assertRaises(ConnectionClosedError):
                        generate(socket, body)
                self.assertTrue(upstream.errors)
                self.assertFalse(upstream.scenario.tool_completed)

    def test_connection_local_state_cannot_move(self):
        with WebSocketUpstream("marker", secret="rotated") as upstream:
            with open_socket(upstream) as first:
                response = generate(first, create())
            with open_socket(upstream) as second:
                with self.assertRaises(ConnectionClosedError):
                    generate(second, create(previous_response_id=response["id"]))
            self.assertIn("another socket", upstream.errors[0])


class PiOracleTests(unittest.TestCase):
    def test_rejects_wrong_tool_id_error_missing_terminal_or_marker(self):
        events = [
            {"type": "tool_execution_end", "isError": False, "toolName": "read",
             "toolCallId": "call_system_e2e|fc_system_e2e", "result": {"content": "marker"}},
            {"type": "message_end", "message": {
                "role": "assistant", "stopReason": "stop",
                "content": [{"type": "text", "text": "E2E_TOOL_OK"}],
            }},
            {"type": "agent_end"},
        ]
        encode = lambda entries: "\n".join(json.dumps(entry) for entry in entries)
        validate_pi_output(encode(events), "marker")
        bad = []
        for key, value in (("toolCallId", "wrong"), ("isError", True), ("result", {})):
            altered = copy.deepcopy(events)
            altered[0][key] = value
            bad.append(altered)
        bad.extend([events[:-1], events[1:]])
        for altered in bad:
            with self.assertRaises(RuntimeError):
                validate_pi_output(encode(altered), "marker")
