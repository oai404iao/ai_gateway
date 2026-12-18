"""Isolated crash/replay and process-local durable admission fault acceptance."""

import signal
import shutil
import threading
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.error import URLError

from run import check, request, set_upstream, verify_settlement, wait_until
from mock.upstream import Upstream


JOURNAL = Path("spool")


def stop_gateway(resources):
    process = resources.gateway
    process.send_signal(signal.SIGKILL)
    process.wait(timeout=5)
    resources.collectors[process.pid].join(timeout=5)
    check(process.returncode == -signal.SIGKILL, "gateway was not killed at requested boundary")


def start_gateway(resources, binary, data, name):
    resources.gateway, _ = resources.start(
        [str(binary), str(resources.directory / "gateway.toml")],
        name,
    )

    def ready():
        check(resources.gateway.poll() is None, "restarted gateway exited")
        try:
            request(data["public"], "/health")
            return True
        except URLError:
            return False

    wait_until(ready)


def restore_postgres_pair(resources):
    source = resources.database_name
    restored = source + "_restored"
    def docker(*args):
        return resources.docker("exec", resources.container, *args)
    archive = "/var/lib/postgresql/paired.dump"
    docker("pg_dump", "-U", "postgres", "-Fc", "-f", archive, source)
    spool = resources.directory / "spool"
    snapshot = resources.directory / "stopped-spool"
    spool.rename(snapshot)
    shutil.copytree(snapshot, spool)
    docker("createdb", "-U", "postgres", "-T", "template0", restored)
    docker("pg_restore", "-U", "postgres", "--exit-on-error", "-d", restored, archive)
    config = resources.directory / "gateway.toml"
    text = config.read_text()
    check(text.count(f'/{source}"') == 1, "test database URL not found")
    config.write_text(text.replace(f'/{source}"', f'/{restored}"'))
    resources.database_name = restored


def exercise_faults(resources, binary, data, protocols, warmup_id):
    def dispatch():
        result, _ = request(data["public"], "/v1/responses", "POST", {
            "model": "e2e-client", "input": "Reply E2E_TEXT_OK", "stream": False,
        }, token=data["api_key"])
        check(result["status"] == "completed", "fixture request did not complete")

    def denied():
        try:
            dispatch()
        except RuntimeError as error:
            check(str(error) == "POST /v1/responses: HTTP 503 (request_log_unavailable)",
                  "unexpected admission error")
        else:
            raise AssertionError("unavailable journal allowed dispatch")

    results = []
    spool = resources.directory / JOURNAL
    wait_until(lambda: not list(spool.glob("*.slot")))
    with Upstream("unused", secret=data["upstream_rotated_secret"]) as upstream:
        set_upstream(data, upstream.url)
        with resources.database_outage():
            dispatch()
            wait_until(lambda: len(list(spool.glob("*.slot"))) == 1)
            stop_gateway(resources)
            slot, = spool.glob("*.slot")
            completed = slot.read_bytes()
        protocols.append("non_stream")
        start_gateway(resources, binary, data, "gateway-recovered")
        verify_settlement(data, protocols, warmup_id)
        results.append({"id": "db-outage-kill-replay", "status": "passed"})

        # Reintroduce the committed terminal as if the process died just before unlink.
        stop_gateway(resources)
        check(not slot.exists(), "replayed terminal was not retired")
        slot.write_bytes(completed)
        if resources.backend == "postgres":
            restore_postgres_pair(resources)
        start_gateway(resources, binary, data, "gateway-duplicate-replay")
        wait_until(lambda: not slot.exists())
        wait_until(resources.ingress_empty)
        verify_settlement(data, protocols, warmup_id)
        check(upstream.post_count == 1, "recovery redispatched a model request")
        results.append({"id": "duplicate-replay-no-double-charge", "status": "passed"})
        if resources.backend == "postgres":
            results.append({"id": "postgres-offline-paired-restore", "status": "passed"})

    with Upstream("unused", secret=data["upstream_rotated_secret"]) as upstream:
        set_upstream(data, upstream.url)
        stop_gateway(resources)
        config = resources.directory / "gateway.toml"
        original = config.read_text()
        config.write_text(original.replace("[request_logging]", "[request_logging]\nspool_min_free_bytes = 9223372036854775807"))
        start_gateway(resources, binary, data, "gateway-capacity")
        denied()
        check(upstream.post_count == 0, "admission failure dispatched upstream")
        verify_settlement(data, protocols, warmup_id)
        stop_gateway(resources)
        config.write_text(original)
        start_gateway(resources, binary, data, "gateway-after-capacity")
        dispatch()
        protocols.append("non_stream")
        verify_settlement(data, protocols, warmup_id)
        results.append({"id": "spool-capacity-refusal-before-dispatch", "status": "passed"})

    gate = threading.Event()
    with (Upstream("unused", secret=data["upstream_rotated_secret"], response_gate=gate) as upstream,
          ThreadPoolExecutor(max_workers=1) as client):
        set_upstream(data, upstream.url)
        before_ids = {path.name for path in spool.glob("*.slot")}
        future = client.submit(dispatch)
        try:
            wait_until(lambda: len(upstream.scenario.evidence) == 1)
            intents = [path for path in spool.glob("*.slot") if path.name not in before_ids]
            check(len(intents) == 1, "dispatched request lacks exactly one durable intent")
            stop_gateway(resources)
        finally:
            gate.set()
        try:
            future.result(timeout=15)
        except (OSError, RuntimeError):
            pass
        else:
            raise AssertionError("request completed before the forced pre-terminal crash")
        start_gateway(resources, binary, data, "gateway-unknown-pending")
        check(intents[0].exists(), "unknown request intent was lost on restart")
        verify_settlement(data, protocols, warmup_id)
        check(upstream.post_count == 1, "unknown request was redispatched")
        dispatch()
        protocols.append("non_stream")
        verify_settlement(data, protocols, warmup_id)
        results.append({
            "id": "kill-before-terminal-pending", "status": "passed",
            "unknown_usage_retained": True, "new_dispatch_allowed": True,
        })
    return results, verify_settlement(data, protocols, warmup_id)
