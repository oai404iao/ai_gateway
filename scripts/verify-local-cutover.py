#!/usr/bin/env python3
"""Exercise a disposable user unit and an offline container, never an installed instance."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tempfile
import time


def run(*args, stdin=None):
    return subprocess.run(args, input=stdin, text=True, stdout=subprocess.PIPE,
                          check=True, timeout=45).stdout.strip()


def ports():
    with socket.socket() as a, socket.socket() as b:
        for s in a, b:
            s.bind(('127.0.0.1', 0))
        return a.getsockname()[1], b.getsockname()[1]


def check(prefix, public, console, password, digest):
    def request(port, path, *, token=None, body=None, status=200):
        options = ['--noproxy', '*', '-s', '--max-time', '4', '-w', '\\n%{http_code}']
        data = None
        if token:
            options += ['-H', '@-']
            data = 'Authorization: Bearer ' + token + '\n'
        if body:
            options += ['--json', '@-']
            data = json.dumps(body)
        raw = run(*prefix, 'curl', '-q', *options, f'http://127.0.0.1:{port}{path}', stdin=data)
        result, _, code = raw.rpartition('\n')
        if code != str(status):
            raise RuntimeError(f'{path} expected {status}, got {code}')
        return result

    for _ in range(60):
        try:
            request(public, '/health', status=204)
            break
        except subprocess.CalledProcessError:
            time.sleep(.2)
    else:
        raise RuntimeError('gateway did not start')
    if '<script' not in request(console, '/admin/plugins'):
        raise RuntimeError('embedded SPA unavailable')
    request(console, '/console/v1/plugins', status=401)
    login = {'email': 'cutover@example.test', 'password': password}
    token = json.loads(request(console, '/console/v1/auth/login', body=login))['access_token']
    me = json.loads(request(console, '/console/v1/me', token=token))
    plugin = json.loads(request(console, '/console/v1/plugins/codex', token=token))
    if me['role'] != 'admin' or plugin['status'] != 'active' or plugin['artifact_digest'] != digest:
        raise RuntimeError('unexpected identity or connector')
    return me['id']


def exercise(root, args, container):
    name = 'gateway-check-' + secrets.token_hex(6)
    password = secrets.token_urlsafe(24)
    private = root / 'console_jwt_private'
    run('openssl', 'genpkey', '-algorithm', 'Ed25519', '-out', private)
    run('openssl', 'pkey', '-in', private, '-pubout', '-out', root / 'console_jwt_public')
    child = root / 'codex-connector'
    shutil.copyfile(args.child, child)
    child.chmod(0o555)
    digest = hashlib.sha256(child.read_bytes()).hexdigest()
    public, console = ports()
    state = Path('/var/lib/ai-gateway') if container else root
    keys = Path('/run/ai-gateway/secrets') if container else root
    exe = '/opt/connector/codex-connector' if container else child
    cfg = root / 'gateway.toml'
    cfg.write_text(f'''[server]
host="127.0.0.1"
port={public}
[database]
url="sqlite://{state}/sqlite/gateway.sqlite"
[request_logging]
spool_directory="{state}/request-log-spool"
[console]
enabled=true
ui_enabled=true
host="127.0.0.1"
port={console}
[auth]
issuer="ai-gateway"
audience="console"
key_id="test"
access_token_ttl_seconds=900
refresh_token_ttl_seconds=3600
signing_key_path="{keys}/console_jwt_private"
verification_key_path="{keys}/console_jwt_public"
[plugins]
executable="{exe}"
sha256="{digest}"
''')
    bootstrap = ['bootstrap-admin', '--email', 'cutover@example.test', '--display-name', 'Cutover', '--password-stdin']
    if container:
        base = ['docker', 'run', '--pull=never', '--network=none', '--read-only',
                '--tmpfs', '/tmp:mode=1777,size=64m', '--tmpfs', '/run/ai-gateway:mode=0700,size=2m',
                '-v', f'{name}-db:{state}/sqlite', '-v', f'{name}-log:{state}/request-log-spool',
                '-v', f'{cfg}:/run/config/ai-gateway.toml:ro', '-v', f'{name}-child:/opt/connector:ro']
        for key in root.glob('console_jwt_*'):
            base.extend(['-v', f'{key}:/run/secrets/{key.name}:ro'])
    else:
        (root / 'sqlite').mkdir(mode=0o700)
    try:
        if container:
            for suffix in ['db', 'log', 'child']:
                run('docker', 'volume', 'create', f'{name}-{suffix}')
            run('docker', 'run', '--rm', '--pull=never', '--network=none',
                '-v', f'{child}:/source:ro', '-v', f'{name}-child:/opt/connector',
                '--entrypoint', '/usr/bin/install', args.image, '-m', '0555', '/source', exe)
            run(*base, '--rm', '-i', args.image, *bootstrap, '--config', '/run/ai-gateway/config.toml', stdin=password)
        else:
            run(args.binary, *bootstrap, '--config', cfg, stdin=password)
        ids = set()
        for _ in range(2):
            if container:
                cid = run(*base, '-d', args.image)
                prefix = ['docker', 'exec', '-i', cid]
            else:
                run('systemd-run', '--user', '--quiet', '--collect', '--unit', name,
                    '--property=Type=exec', '--property=UMask=0077', '--property=KillMode=mixed',
                    '--property=NoNewPrivileges=yes', '--working-directory', root,
                    args.binary, 'serve', '--config', cfg)
                prefix = []
            try:
                ids.add(check(prefix, public, console, password, digest))
            finally:
                if container:
                    run('docker', 'stop', '-t', '20', cid)
                    code = run('docker', 'inspect', '-f', '{{.State.ExitCode}}', cid)
                    run('docker', 'rm', cid)
                    if code != '0':
                        raise RuntimeError(f'container exit {code}')
                else:
                    run('systemctl', '--user', 'stop', name)
        if len(ids) != 1:
            raise RuntimeError('administrator identity changed after restart')
        print(('Docker' if container else 'systemd --user'), 'SPA, auth, connector and restart passed')
    finally:
        if container:
            run('docker', 'volume', 'rm', name+'-db', name+'-log', name+'-child')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--binary', type=Path, required=True)
    parser.add_argument('--child', type=Path, required=True)
    parser.add_argument('--image', required=True)
    args = parser.parse_args()
    args.binary = args.binary.resolve(strict=True)
    if not os.environ.get('DOCKER_HOST', 'unix:').startswith('unix:') or not run(
            'docker', 'context', 'inspect', '--format', '{{.Endpoints.docker.Host}}').startswith('unix:'):
        raise SystemExit('local Docker socket required')
    os.umask(0o077)
    for container in False, True:
        with tempfile.TemporaryDirectory(prefix='cutover-') as work:
            exercise(Path(work), args, container)
