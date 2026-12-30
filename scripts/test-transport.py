import os
import signal
import socket
import subprocess
import tempfile
import time


def wait_ready(transport, path):
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        if transport.poll() is not None:
            raise SystemExit(f"gateway-transport exited before ready: {transport.returncode}")
        with socket.socket(socket.AF_UNIX) as client:
            try:
                client.connect(path)
                return
            except (FileNotFoundError, ConnectionRefusedError):
                time.sleep(0.01)
    raise SystemExit("gateway-transport socket not ready")


def main():
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    with tempfile.TemporaryDirectory() as directory:
        path = os.path.join(directory, "transport.sock")
        with subprocess.Popen(["bin/gateway-transport", path]) as transport:
            try:
                wait_ready(transport, path)
                result = subprocess.run(
                    [
                        "go", "test", "-race", "-count=1", "-v", "-run",
                        "^Test(WSRetireOnlyAfterPublication|WSReloadBilling|WSReloadTransport|PublicResponseHeaderTimeout|"
                        "PublicUpstreamUploadTimeout|ImageUploadReadFailure|BackgroundLifecycle|HTTPPoolLifecycle|"
                        "HTTPPoolDefaultTransport|SessionHeaderReal|SessionHeaderWindow|SessionHeaderRetry|SessionHeaderProbe)$",
                        "./internal/relay", "./internal/provider/codex", "./internal/probe",
                    ],
                    env={**os.environ, "GATEWAY_TEST_TRANSPORT_SOCKET": path},
                )
                if transport.poll() is not None:
                    raise SystemExit(f"gateway-transport exited during tests: {transport.returncode}")
                return result.returncode
            finally:
                transport.terminate()
                try:
                    transport.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    transport.kill()
                    raise


if __name__ == "__main__":
    raise SystemExit(main())
