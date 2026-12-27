#!/usr/bin/env python3
"""Measure the experimental Clarity Git readers on the same local fixture."""

import argparse
import gzip
import json
import math
import os
from pathlib import Path
import random
import statistics
import subprocess
import sys
import tempfile
import time


def git(repo, *args):
    return subprocess.run(
        ["git", "-C", str(repo), *args],
        check=True, capture_output=True, text=True,
    ).stdout.strip()


def fixture(repo):
    repo.mkdir()
    git(repo, "init", "-qb", "main")
    git(repo, "config", "user.name", "Clarity probe")
    git(repo, "config", "user.email", "probe@example.invalid")
    paths = [f"src/area-{i // 16}/source-{i:03}.ts" for i in range(128)]
    for i, name in enumerate(paths):
        file = repo / name
        file.parent.mkdir(parents=True, exist_ok=True)
        comment = f"// documentation for source {i}\n" * 120
        file.write_text(f"export const value{i} = 'base';\n" + comment)
    git(repo, "add", "src")
    git(repo, "commit", "-qm", "seed source")
    commit = git(repo, "rev-parse", "HEAD")
    git(repo, "gc", "--quiet")
    for name in paths:
        file = repo / name
        file.write_text(file.read_text().replace("'base'", "'stage'"))
    git(repo, "add", "src")
    first = repo / paths[0]
    first.write_text(first.read_text().replace("'stage'", "'worktree'"))
    return commit, paths


def invoke(command, env=None):
    with tempfile.TemporaryFile() as out, tempfile.TemporaryFile() as err:
        start = time.monotonic()
        process = subprocess.Popen(command, stdout=out, stderr=err, env=env)
        _, status, usage = os.wait4(process.pid, 0)
        elapsed = time.monotonic() - start
        process.returncode = os.waitstatus_to_exitcode(status)
        err.seek(0)
        if process.returncode:
            raise RuntimeError(err.read().decode(errors="replace"))
        out.seek(0)
        result = json.load(out)
    rss = usage.ru_maxrss
    if sys.platform != "darwin":
        rss *= 1024
    return result, (elapsed * 1000, (usage.ru_utime + usage.ru_stime) * 1000, rss)


def launches(command, trace):
    trace.unlink(missing_ok=True)
    invoke(command, env={**os.environ, "GIT_TRACE2_EVENT": str(trace)})
    if not trace.exists():
        return 0
    with trace.open() as records:
        return sum(json.loads(line).get("event") == "start" for line in records)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("plain_binary", type=Path)
    parser.add_argument("cli_probe", type=Path)
    parser.add_argument("native_probe", type=Path)
    parser.add_argument("--trials", type=int, default=15)
    args = parser.parse_args()
    if args.trials < 1:
        parser.error("--trials must be positive")

    binaries = {
        "plain": args.plain_binary.resolve(),
        "cli_probe": args.cli_probe.resolve(),
        "native_probe": args.native_probe.resolve(),
    }
    sizes = {}
    for name, binary in binaries.items():
        content = binary.read_bytes()
        sizes[name] = {"bytes": len(content), "gzip_bytes": len(gzip.compress(content, compresslevel=6, mtime=0))}
    print(json.dumps({"build_sizes": sizes}), flush=True)

    with tempfile.TemporaryDirectory(prefix="clarity-git-probe.") as scratch:
        root = Path(scratch).resolve()
        repo = root / "repository"
        commit, paths = fixture(repo)
        randomizer = random.Random(7)
        for revision, workload in (("index", "staged"), (commit, "committed")):
            for count in (1, len(paths)):
                commands = {
                    backend: [
                        str(binaries["native_probe" if backend == "native" else "cli_probe"]),
                        "git-snapshot-probe", backend, str(repo), revision, *paths[:count],
                    ]
                    for backend in ("cli", "batch", "native")
                }
                # Warm file caches and verify results before measuring.
                expected = invoke(commands["cli"])[0]
                for command in commands.values():
                    if invoke(command)[0] != expected:
                        raise RuntimeError(f"snapshot parity failed for {workload} / {count} paths")
                samples = {method: [] for method in commands}
                order = list(commands)
                for _ in range(args.trials):
                    randomizer.shuffle(order)
                    for method in order:
                        result, sample = invoke(commands[method])
                        if result != expected:
                            raise RuntimeError(f"inconsistent snapshot from {method}")
                        samples[method].append(sample)
                for method, measurements in samples.items():
                    wall, cpu, rss = zip(*measurements)
                    print(json.dumps({
                        "workload": workload,
                        "paths": count,
                        "backend": method,
                        "trials": args.trials,
                        "wall_median_ms": round(statistics.median(wall), 2),
                        "wall_p95_ms": round(sorted(wall)[math.ceil(0.95 * len(wall)) - 1], 2),
                        "cpu_median_ms": round(statistics.median(cpu), 2),
                        "peak_rss_median_bytes": int(statistics.median(rss)),
                        "git_processes": launches(commands[method], root / "git-trace.jsonl"),
                        "snapshot_bytes": expected["bytes"],
                    }), flush=True)


if __name__ == "__main__":
    main()
