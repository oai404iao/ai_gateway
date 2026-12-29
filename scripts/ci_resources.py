"""Bound process and worker counts using Linux affinity and cgroup v2 quotas."""

import os
from pathlib import Path
import sys


def limits():
    cpus = len(os.sched_getaffinity(0))
    memory = os.sysconf('SC_PHYS_PAGES') * os.sysconf('SC_PAGE_SIZE')
    root = Path('/sys/fs/cgroup')
    group = root
    for line in Path('/proc/self/cgroup').read_text().splitlines():
        if line.startswith('0::/'):
            group = root / line[4:]
    print(f'affinity={cpus} memory={memory}', file=sys.stderr)
    while group.is_relative_to(root):
        if (group / 'cpu.max').exists():
            quota, period = (group / 'cpu.max').read_text().split()
            if quota != 'max':
                cpus = min(cpus, max(1, int(quota) // int(period)))
        if (group / 'memory.max').exists():
            limit = (group / 'memory.max').read_text().strip()
            if limit != 'max':
                memory = min(memory, int(limit))
        group = group.parent
    print(f'effective cpus={cpus} memory={memory}', file=sys.stderr)
    workers = min(3, max(1, cpus - 1), max(1, memory // (2 << 30)))
    return {
        'GOMAXPROCS': str(min(4, cpus)), 'GOFLAGS': f'-p={workers}',
        'CARGO_BUILD_JOBS': str(workers), 'VITEST_MAX_WORKERS': str(workers),
        'PW_WORKERS': str(min(2, cpus, max(1, memory // (2 << 30)))),
    }


if __name__ == '__main__':
    for name, value in limits().items():
        print(f'{name}={value}')
