import base64
import hashlib
import json
import secrets
import sys
from urllib.parse import parse_qs, urlsplit

from mock.upstream import Upstream


def main():
    expired, fresh = (secrets.token_hex(16) for _ in range(2))
    initial_refresh, next_refresh = (secrets.token_hex(16) for _ in range(2))
    upstream = Upstream("unused", secret=fresh)
    evidence = []
    challenges = []

    class OAuthHandler(upstream.server.RequestHandlerClass):
        def send_json(self, status, body):
            payload = json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def do_GET(self):
            path = urlsplit(self.path)
            if path.path == "/evidence":
                with upstream.scenario.lock:
                    snapshot = {
                        "oauth": list(evidence),
                        "responses": list(upstream.scenario.evidence),
                        "errors": list(upstream.scenario.errors),
                        "post_count": upstream.post_count,
                    }
                self.send_json(200, snapshot)
                return
            if path.path != "/authorize":
                self.send_error(404)
                return
            query = parse_qs(path.query)
            if set(query) != {"state", "code_challenge", "code_challenge_method"} or any(
                len(values) != 1 for values in query.values()
            ) or query["code_challenge_method"] != ["S256"]:
                self.send_error(400, "invalid fixture authorization")
                return
            with upstream.scenario.lock:
                evidence.append("authorize")
                challenges.append(query["code_challenge"][0])
            self.send_response(302)
            self.send_header(
                "Location", f"{upstream.url}/callback?code=fixture-code&state={query['state'][0]}"
            )
            self.send_header("Content-Length", "0")
            self.end_headers()

        def do_POST(self):
            if self.path == "/vendor/token":
                self.token()
                return
            if self.path == "/v1/responses" and self.headers.get_all("Authorization") == [
                f"Bearer {expired}"
            ]:
                with upstream.scenario.lock:
                    evidence.append("responses_unauthorized")
                self.send_json(401, {"error": {"message": "expired access token"}})
                return
            super().do_POST()

        def token(self):
            try:
                length = int(self.headers.get("Content-Length", "0"))
                if (
                    not 0 < length <= 1024
                    or self.headers.get_all("Content-Type") != ["application/x-www-form-urlencoded"]
                    or self.headers.get_all("Authorization") is not None
                ):
                    raise ValueError
                self.connection.settimeout(5)
                form = parse_qs(self.rfile.read(length).decode(), strict_parsing=True)
                grant = form.pop("grant_type")
                with upstream.scenario.lock:
                    if grant == ["authorization_code"] and evidence == ["authorize"]:
                        if form.pop("code") != ["fixture-code"]:
                            raise ValueError
                        (verifier,) = form.pop("code_verifier")
                        challenge = base64.urlsafe_b64encode(
                            hashlib.sha256(verifier.encode()).digest()
                        ).decode().rstrip("=")
                        if form or challenges != [challenge]:
                            raise ValueError
                        evidence.append("exchange")
                        access_token, refresh_token = expired, initial_refresh
                    elif grant == ["refresh_token"] and form == {"refresh_token": [initial_refresh]} and evidence == [
                        "authorize", "exchange", "responses_unauthorized"
                    ]:
                        evidence.append("refresh")
                        access_token, refresh_token = fresh, next_refresh
                    else:
                        raise ValueError
                self.send_json(200, {"access_token": access_token, "refresh_token": refresh_token})
            except (KeyError, ValueError):
                with upstream.scenario.lock:
                    evidence.append("token_rejected")
                self.send_error(400, "invalid fixture token request")

    upstream.server.RequestHandlerClass = OAuthHandler
    with upstream:
        print(upstream.url, flush=True)
        sys.stdin.read()


if __name__ == "__main__":
    main()
