"""Decide only from direct dependencies. Job metadata is for diagnostics."""

import json
import os
import sys
from datetime import datetime

REQUIRED = {
    'changes', 'dependency-review', 'static', 'go-normal', 'go-race', 'console-unit',
    'console-browser', 'embedded', 'scripts', 'transport', 'image',
}


def evaluate(event, jobs):
    if event not in ('pull_request', 'push') or jobs.keys() != REQUIRED:
        return False
    deps = jobs['changes'].get('outputs', {}).get('deps')
    if deps not in ('true', 'false'):
        return False
    for name, job in jobs.items():
        if name == 'dependency-review' and (event == 'push' or deps == 'false'):
            if job.get('result') == 'skipped':
                continue
        if job.get('result') != 'success':
            return False
    return True


def summary(event, jobs, metadata):
    print(f"## {event} `{os.environ['GITHUB_SHA']}` · run {os.environ['GITHUB_RUN_ID']} / {os.environ['GITHUB_RUN_ATTEMPT']}")
    print('| Job | Result | Queue¹ | Failed / not run |\n|---|---|---|---|')
    for name in sorted(REQUIRED):
        job = metadata.get(name, {})
        result = jobs.get(name, {}).get('result', 'missing')
        label = f"[{name}]({job['html_url']})" if job else name
        queue = '-'
        if job.get('started_at') and job.get('created_at'):
            wait = datetime.fromisoformat(job['started_at']) - datetime.fromisoformat(job['created_at'])
            queue = f'{wait.total_seconds():.0f}s'
        detail = [f"{step['name']} ({step['conclusion']})" for step in job.get('steps', [])
                  if step['conclusion'] in ('failure', 'cancelled', 'timed_out')]
        if result != 'success':
            detail += [step['name'] + ' (not run)' for step in job.get('steps', []) if step['conclusion'] == 'skipped']
        if name == 'dependency-review' and result == 'skipped':
            changes = jobs.get('changes', {})
            if event == 'push':
                detail.append('PR only')
            elif changes.get('result') == 'success' and changes.get('outputs', {}).get('deps') == 'false':
                detail.append('no dependency changes')
            else:
                detail.append('required or unknown')
        print(f"| {label} | {result} | {queue} | {', '.join(detail)} |")
    print('\n¹ Created to started, including dependency wait. See browser summaries and run artifacts below.')


if __name__ == '__main__':
    event = os.environ['GITHUB_EVENT_NAME']
    jobs = json.loads(os.environ['NEEDS'])
    metadata = {job['name']: job for job in json.load(sys.stdin)['jobs']}
    summary(event, jobs, metadata)
    sys.exit(0 if evaluate(event, jobs) else 1)
