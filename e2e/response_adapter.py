"""Offline wire and billing oracles for synthetic response transformations."""

from collections import Counter
from decimal import Decimal
from http.client import IncompleteRead, RemoteDisconnected
import json
from urllib.error import HTTPError
from urllib.request import Request

from run import HTTP, check, request, settled_request_logs
from mock.response_adapter import USAGE, responses_events

MAX_WIRE = 65536


def wire_request(data, key, stream=False, operation="chat_completion"):
    check(operation in ("chat_completion", "responses"), "unsupported fixture operation")
    body = {"model": "adapter-client", "stream": stream}
    if operation == "responses":
        body["input"] = "synthetic"
        path = "/v1/responses"
    else:
        body["messages"] = [{"role": "user", "content": "synthetic"}]
        path = "/v1/chat/completions"
    if stream and operation == "chat_completion":
        body["stream_options"] = {"include_usage": True}
    req = Request(data["public"] + path, method="POST",
                  headers={"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
                  data=json.dumps(body).encode())
    try:
        response = HTTP.open(req, timeout=15)
    except HTTPError as error:
        response = error
    except (RemoteDisconnected, ConnectionResetError):
        if not stream:
            raise
        return 0, b""
    with response:
        if stream:
            wire = bytearray()
            try:
                while len(wire) <= MAX_WIRE:
                    chunk = response.read1(MAX_WIRE + 1 - len(wire))
                    if not chunk:
                        break
                    wire.extend(chunk)
            except IncompleteRead as error:
                wire.extend(error.partial)
            except ConnectionResetError:
                pass
            wire = bytes(wire)
        else:
            wire = response.read(MAX_WIRE + 1)
        check(len(wire) <= MAX_WIRE, "adapter wire evidence limit exceeded")
        return response.status, wire


def sse_events(wire):
    name, data = "", []
    for line in wire.decode().replace("\r\n", "\n").replace("\r", "\n").splitlines(keepends=True):
        if line == "\n":
            if data:
                yield name, "\n".join(data)
            name, data = "", []
        else:
            field, _, value = line.removesuffix("\n").partition(":")
            if field == "event":
                name = value.removeprefix(" ")
            elif field == "data":
                data.append(value.removeprefix(" "))


def chat_deltas(events):
    return [choice["delta"]["content"] for event in events for choice in event.get("choices", [])
            if "content" in choice.get("delta", {})]


def verify_json(status, wire, label):
    check(status == 200, "adapted JSON status mismatch")
    value = json.loads(wire)
    check(value["choices"][0]["message"]["content"] == label + "raw-json",
          "JSON text was not adapted")
    check(value["choices"][0]["finish_reason"] == "stop" and value["usage"] == USAGE,
          "JSON usage or terminal changed")


def verify_responses_json(value, label):
    check(value["output"][0]["content"][0]["text"] == label + "raw-responses"
          and value["status"] == "completed" and value["usage"] == {
              "input_tokens": 5, "output_tokens": 2, "total_tokens": 7},
          "Responses JSON text, terminal or usage was not preserved")


def verify_no_dispatch(status, wire, arrived):
    check(status == 503, "expected route rejection for unsupported protocol")
    check(json.loads(wire)["error"]["code"] == "no_healthy_channel",
          "unexpected unsupported protocol error")
    check(not arrived, "unsupported protocol dispatched upstream")


def verify_sse(status, wire, label):
    check(status == 200, "adapted SSE status mismatch")
    values = [value for _, value in sse_events(wire)]
    check(values and values[-1] == "[DONE]" and values.count("[DONE]") == 1,
          "SSE terminal missing or synthesized twice")
    events = [json.loads(value) for value in values[:-1]]
    check(chat_deltas(events) == [label + "1:raw-first", label + "2:raw-second"],
          "SSE text or request-local state mismatch")
    check([event["usage"] for event in events if event.get("usage")] == [USAGE],
          "SSE usage changed")
    check(sum(choice.get("finish_reason") == "stop" for event in events
              for choice in event.get("choices", [])) == 1, "SSE finish reason changed")


def verify_responses_sse(status, wire, label, terminal="completed"):
    check(status == 200, "Responses SSE status mismatch")
    frames = list(sse_events(wire))
    values = [value for _, value in frames]
    check("[DONE]" not in values, "Responses SSE synthesized DONE")
    events = [json.loads(value) for value in values]
    expected = responses_events(terminal)
    check(len(events) == len(expected), "Responses SSE missing or synthesized event")
    for index in (1, 2):
        expected[index]["delta"] = f"{label}{index}:" + ("raw-first" if index == 1 else "raw-second")
    check(events == expected, "Responses SSE text, usage or terminal mutated")
    names = [name for name, _ in frames]
    check(names == [event["type"] for event in expected], "Responses SSE event name mismatch")


def verify_failed_wire(status, wire, stream=False, *, truncated_label=None):
    if truncated_label is not None:
        check(status == 200, "truncation must follow successful SSE response headers")
        values = [value for _, value in sse_events(wire)]
        check("[DONE]" not in values, "truncated stream synthesized success")
        text = chat_deltas(json.loads(value) for value in values)
        expected = [truncated_label + "1:raw-first", truncated_label + "2:raw-second"]
        check(bool(text) and text == expected[:len(text)], "truncated SSE leaked raw or incorrect deltas")
    elif stream and status in (0, 200):
        # A body failure on the first frame can close the connection before
        # headers escape, or after headers but before any SSE payload.
        check(not wire, "first-event adapter failure emitted a body")
    else:
        check(status == 502, "unexpected HTTP status for adapter failure")
        check(json.loads(wire)["error"]["code"] == "response_transform_failed", "wrong adapter failure")
        check(all(raw not in wire for raw in (b"raw-json", b"raw-first", b"raw-second")),
              "invalid adapter fell back to raw content")


def verify_adapter_settlement(data, key_id, baseline, channel_id, responses_channel_id, transform_failures):
    logs = settled_request_logs(data, key_id, 13)
    successes = [log for log in logs if log["outcome"] == "succeeded"]
    failures = [log for log in logs if log["outcome"] == "failed"
                and log["error_code"] == "response_transform_failed"]
    upstream_failures = [log for log in logs if log["outcome"] == "failed"
                         and log["error_code"] == "upstream_sse_error"]
    check(len(successes) == 7 and len(failures) == 4 and len(upstream_failures) == 2,
          "adapter durable outcomes mismatch")
    check(Counter(log["request_protocol"] for log in logs) == {"non_stream": 6, "sse": 7},
          "adapter protocol count mismatch")
    response_logs = [log for log in logs if log["api_operation"] == "responses"]
    check(len(response_logs) == 4 and sum(log in successes for log in response_logs) == 2
          and all(log in response_logs and log["request_protocol"] == "sse"
                  for log in upstream_failures),
          "Responses adapter request was not independently settled")
    check({log["id"] for log in failures} == set(transform_failures), "adapter failure request IDs mismatch")
    for log in logs:
        check(log["client_model"] == "adapter-client" and log["upstream_model"] == "adapter-wire"
              and ((log["channel_id"] == channel_id and log["api_operation"] == "chat_completion")
                   or (log["channel_id"] == responses_channel_id and log["api_operation"] == "responses")),
              "adapter routing log mismatch")
        tokens = (log["input_tokens"], log["output_tokens"])
        if log["id"] in transform_failures:
            protocol, known = transform_failures[log["id"]]
            check(log["request_protocol"] == protocol, "adapter failure protocol mismatch")
        else:
            known = True
        check(tokens in (((5, 2),) if known else ((0, 0), (None, None))),
              "adapter scenario lost known usage or synthesized unknown usage")
        check(Decimal(log["cost_amount"]) == (Decimal("0.000009") if log in successes else 0),
              "adapter settlement cost mismatch")
    cost = Decimal("0.000009") * len(successes)
    me = request(data["console"], "/console/v1/me", token=data["token"])[0]
    key = request(data["console"], f"/console/v1/api-keys/{key_id}", token=data["token"])[0]
    check(Decimal(me["balance_amount"]) == baseline - cost, "adapter balance mismatch")
    check(Decimal(key["quota_used_amount"]) == cost, "adapter key quota mismatch")
    return {"logs": len(logs), "succeeded": 7, "failed": 6, "cost": str(cost),
            "raw_usage_authoritative": True}
