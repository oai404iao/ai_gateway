"""Local feedback and serial, disposable CI preflight. Run from the repository root."""

from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import signal
import socket
import subprocess
import sys
import tempfile
import time

from ci_resources import limits

CONSOLE = 'web/console'
PNPM = ['pnpm', '--dir', CONSOLE]
POSTGRES = 'postgres:18.4-alpine'
PIN = POSTGRES + '@sha256:9a8afca54e7861fd90fab5fdf4c42477a6b1cb7d293595148e674e0a3181de15'


def output(*args):
    return subprocess.check_output(args, text=True).strip()


def run(*args, **env):
    print('+', shlex.join(args), flush=True)
    start = time.monotonic()
    try:
        subprocess.run(args, env={**os.environ, **env}, check=True)
    finally:
        print(f'{time.monotonic() - start:.2f}s', flush=True)


def paths(*args):
    return set(os.fsdecode(subprocess.check_output(['git', *args, '-z'])).split('\0')) - {''}


def changes():
    return (paths('diff', '--no-renames', '--name-only') |
            paths('diff', '--cached', '--no-renames', '--name-only') |
            paths('ls-files', '--others', '--exclude-standard'))


def candidate():
    files = sorted(changes())
    diff = hashlib.sha256(subprocess.check_output(['git', 'diff', '--binary', 'HEAD', '--']))
    for name in sorted(paths('ls-files', '--others', '--exclude-standard')):
        path = Path(name)
        diff.update(os.fsencode(name) + b'\0')
        diff.update(os.fsencode(path.readlink()) if path.is_symlink() else path.read_bytes())
    return {'sha': output('git', 'rev-parse', 'HEAD'), 'diff': diff.hexdigest(), 'files': files}


def browser(*filters):
    with socket.socket() as sock:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        sock.bind(('127.0.0.1', 5174))
    with tempfile.TemporaryDirectory() as tmp:
        report = Path(tmp) / 'spa.json'
        run(*PNPM, 'e2e', '--workers=' + os.environ['PW_WORKERS'], '--reporter=line,json', *filters,
            PLAYWRIGHT_JSON_OUTPUT_FILE=str(report))
        stats = json.loads(report.read_text())['stats']
        if not (stats['expected'] + stats['flaky']):
            raise SystemExit('No SPA tests ran')


def unit_tests(files):
    with tempfile.TemporaryDirectory() as tmp:
        report = Path(tmp) / 'vitest.json'
        run(*PNPM, 'test', *sorted(files), '--reporter=default', '--reporter=json', '--outputFile.json=' + str(report))
        return json.loads(report.read_text())['numPassedTests']


def selection(files):
    targets, unit, specs, packages = set(), set(), set(), set()
    for name in files:
        path = Path(name)
        if name.endswith('.md'):
            targets.add('check-docs')
        elif not path.is_file():
            return None
        elif name.startswith('web/console/src/') and re.search(r'\.(test|spec)\.tsx?$', name):
            unit.add(str(path.relative_to(CONSOLE)))
        elif name.startswith(('web/console/src/api/', 'web/console/src/entities/', 'web/console/src/app/providers')):
            return None
        elif name.startswith('web/console/e2e/') and name.endswith('.spec.ts'):
            specs.add(re.escape(str(path.relative_to(CONSOLE))) + '$')
        elif name.startswith('web/console/src/features/') and path.suffix in ('.tsx', '.ts'):
            if path.stem == 'api' or 'api' in path.parts:
                return None
            related = [p for p in path.parent.glob(path.stem + '.*.ts*') if re.search(r'\.(test|spec)\.tsx?$', p.name)]
            if related:
                unit.update(str(p.relative_to(CONSOLE)) for p in related)
            else:
                targets.add('verify-console')
        elif name.startswith(('web/console/src/', 'web/console/e2e/')):
            targets.add('verify-console')
        elif name.startswith('transport/src/'):
            targets.add('verify-transport')
        elif name.startswith('internal/') and name.endswith('.go'):
            domain = path.parts[1]
            if domain in ('testutil', 'ledger', 'store', 'oauth', 'auth'):
                return None
            if name.endswith('_test.go'):
                source = path.read_text()
                if re.search(r'\.\s*Skip(?:f|Now)?\b', source) or 'testutil.Postgres' in source:
                    return None
            elif domain not in ('transform', 'transport'):
                return None
            packages.add('./' + str(path.parent))
            if domain == 'transport':
                targets.add('verify-transport')
            if domain in ('billing', 'routing', 'relay', 'probe', 'upstream'):
                targets.add('test-critical')
        else:
            return None
    return targets, unit, specs, packages


def feedback():
    files = [str(Path(f)) for f in shlex.split(os.environ['FILES'])] if 'FILES' in os.environ else sorted(changes())
    baseline = subprocess.run(['git', 'rev-parse', '--verify', '--quiet', 'HEAD'], stdout=subprocess.DEVNULL)
    selected = selection(files) if files and baseline.returncode == 0 else None
    if not selected:
        print('Empty, unknown or shared scope: expanding to verify-local.', flush=True)
        return verify_local()
    targets, unit, specs, packages = selected
    print('Partial feedback only. Unlisted checks, including full Go, dual databases and image, are unverified.')
    print('Previous full results remain under target/verify-local/. Go test result cache disabled.')
    if 'verify-console' not in targets:
        if unit and not unit_tests(unit):
            print('No passing Console tests selected; expanding to verify-local.')
            return verify_local()
        if specs:
            browser(*sorted(specs))
    for package in sorted(packages):
        args = ['go', 'test', '-count=1', '-v', package]
        print('+', shlex.join(args), flush=True)
        passed = False
        with subprocess.Popen(args, text=True, stdout=subprocess.PIPE) as proc:
            for line in proc.stdout:
                print(line, end='', flush=True)
                passed |= line.startswith('--- PASS:')
            if proc.wait():
                raise subprocess.CalledProcessError(proc.returncode, args)
        if not passed:
            print('No passing tests in selected package; expanding to verify-local.')
            return verify_local()
    for target in sorted(targets):
        run('make', target)
    if 'verify-console' in targets:
        browser()


@contextmanager
def postgres():
    password = secrets.token_hex(24)
    container = subprocess.check_output([
        'docker', 'run', '--rm', '-d', '--pull=never', '--tmpfs', '/var/lib/postgresql',
        '-p', '127.0.0.1::5432', '-e', 'POSTGRES_PASSWORD', PIN,
    ], env={**os.environ, 'POSTGRES_PASSWORD': password}, text=True).strip()
    try:
        address = output('docker', 'port', container, '5432/tcp')
        if not re.fullmatch(r'127\.0\.0\.1:\d+', address):
            raise SystemExit('PostgreSQL was not bound to loopback')
        for _ in range(60):
            if subprocess.run(['docker', 'exec', container, 'pg_isready', '-h', '127.0.0.1', '-U', 'postgres'],
                              stdout=subprocess.DEVNULL).returncode == 0:
                break
            time.sleep(0.25)
        else:
            raise SystemExit('Disposable PostgreSQL not ready')
        yield f'postgres://postgres:{password}@{address}/postgres?sslmode=disable'
    finally:
        run('docker', 'rm', '-f', container)


def check_image(tmp, sha):
    tag = 'ai-gateway:local-' + secrets.token_hex(12)
    iid = tmp / 'image.id'
    if output('docker', 'image', 'ls', '-q', tag):
        raise SystemExit('Local test tag already exists')
    try:
        run('docker', 'buildx', 'build', '--builder', 'default', '--platform', 'linux/amd64', '--load',
            '--iidfile', str(iid), '--tag', tag, '--build-arg', 'VERSION=ci', '--build-arg', f'REVISION={sha}',
            '--build-arg', 'SOURCE_URL=https://github.com/oai404iao/ai_gateway', '.')
        run('docker', 'run', '--rm', '--pull=never', '--network=none', tag, '--version')
    finally:
        if iid.exists() and output('docker', 'image', 'inspect', '--format', '{{.Id}}', tag) == iid.read_text().strip():
            run('docker', 'image', 'rm', '--no-prune', tag)


def prepare(tmp):
    endpoint = output('docker', 'context', 'inspect', '--format', '{{.Endpoints.docker.Host}}')
    if not endpoint.startswith('unix://'):
        raise SystemExit('Requires a local Docker UNIX socket')
    images = output('docker', 'image', 'inspect', '--format', '{{.Id}}', POSTGRES, PIN).splitlines()
    if len(images) != 2 or images[0] != images[1]:
        raise SystemExit(f'Expected {POSTGRES} to match {PIN}; not changing local tags')
    base = output('git', 'rev-parse', '--verify', '--end-of-options', os.environ.get('BASE', 'HEAD') + '^{commit}')
    run('git', 'diff', '--check', base, '--')
    run(*PNPM, 'install', '--frozen-lockfile', '--offline')
    venv = tmp / 'venv'
    run('uv', 'venv', '--offline', str(venv))
    os.environ['PATH'] = str(venv / 'bin') + os.pathsep + os.environ['PATH']
    run('uv', 'pip', 'install', '--offline', '--python', str(venv), 'PyYAML==6.0.3')
    run('uv', 'pip', 'install', '--offline', '--python', str(venv), '--require-hashes', '-r', 'e2e/requirements.txt')


def verify_local():
    source = candidate()
    folder = Path('target/verify-local') / (time.strftime('%Y%m%d-%H%M%S-') + secrets.token_hex(4))
    folder.mkdir(parents=True)
    report = folder / 'result.json'
    print('Full preflight:', report, source, flush=True)
    with tempfile.TemporaryDirectory(prefix='gw-') as directory:
        tmp = Path(directory)
        stages = {
            'prepare': lambda: prepare(tmp),
            'static': lambda: run('make', 'check-fast'),
            'console-unit': lambda: run('make', 'test-console'),
            'go-normal': lambda: go_checks('test-go-normal', 'test-sqlite'),
            'go-race': lambda: go_checks('test-go-race'),
            'build': lambda: run('make', 'build-console', 'check-embedded', 'build-gateway'),
            'sqlite': lambda: run('python3', 'e2e/run.py', '--backend', 'sqlite', '--browser'),
            'postgres': lambda: run('python3', 'e2e/run.py', '--backend', 'postgres', '--browser'),
            'parity': lambda: run('make', 'test-parity'),
            'ci': lambda: run('python3', 'scripts/test-ci.py'),
            'release': lambda: run('scripts/test-release-automation.sh'),
            'python': lambda: run('python3', '-m', 'unittest', 'discover', '-s', 'e2e'),
            'node': lambda: run('node', '--test', 'e2e/browser-checks.test.mjs'),
            'console-browser': lambda: browser('--output=' + str((folder / 'spa').resolve())),
            'transport': lambda: run('make', 'verify-transport'),
            'image': lambda: check_image(tmp, source['sha']),
            'unchanged': lambda: check_source(source),
        }
        status = dict.fromkeys(stages, 'not run')
        times = {}
        result = {**source, 'stages': status, 'seconds': times}
        for name, check in stages.items():
            start = time.monotonic()
            status[name] = 'interrupted'
            report.write_text(json.dumps(result, indent=2))
            try:
                check()
                status[name] = 'passed'
            except (OSError, subprocess.CalledProcessError, SystemExit):
                status[name] = 'failed'
                raise
            finally:
                times[name] = round(time.monotonic() - start, 2)
                report.write_text(json.dumps(result, indent=2))


def go_checks(*targets):
    args = ['make', 'require-postgres', *targets]
    print('+', shlex.join(args), flush=True)
    with postgres() as dsn:
        env = {**os.environ, 'AI_GATEWAY_LEDGER_TEST_POSTGRES': dsn, 'OAUTH_TEST_POSTGRES': '1'}
        with subprocess.Popen(args, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True) as proc:
            for line in proc.stdout:
                print(re.sub(r'postgres(?:ql)?://\S+', '<redacted>', line), end='', flush=True)
            if proc.wait():
                raise subprocess.CalledProcessError(proc.returncode, args)


def check_source(source):
    if candidate() != source:
        raise SystemExit('Candidate changed during verification; results are diagnostic only')


if __name__ == '__main__':
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    for key in list(os.environ):
        if key.startswith(('AI_GATEWAY_', 'GATEWAY_', 'PG', 'DOCKER_', 'BUILDX_')) or key in (
                'MAKEFLAGS', 'MAKEOVERRIDES', 'OAUTH_TEST_POSTGRES', 'RUN_REAL_UPSTREAM_SMOKE') or key.lower() in (
                'http_proxy', 'https_proxy', 'all_proxy'):
            del os.environ[key]
    os.environ.update(limits(), CI='true', NO_PROXY='*', no_proxy='*', GOPROXY='off',
                      CARGO_NET_OFFLINE='true', RUSTUP_AUTO_INSTALL='0', PYTHONDONTWRITEBYTECODE='1')
    os.environ['GOFLAGS'] += ' -count=1 -v'
    started = time.monotonic()
    try:
        if sys.argv[1] == 'feedback':
            feedback()
        else:
            verify_local()
    except subprocess.CalledProcessError as error:
        sys.exit(error.returncode)
    finally:
        print(f'Total: {time.monotonic() - started:.2f}s')
