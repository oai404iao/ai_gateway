#!/usr/bin/env python3
"""Generate redistributable third-party license materials from locked dependencies.

The output intentionally preserves each dependency's supplied license and NOTICE
files rather than reducing them to SPDX identifiers.  This is required for
licenses such as MIT and Apache-2.0 whose redistribution conditions include
copyright and notice retention.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from collections.abc import Iterable
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
LICENSE_NAMES = ("license", "licence", "copying", "copyright", "notice", "patents")


def run(*command: str, cwd: Path = ROOT) -> str:
    return subprocess.run(
        command,
        cwd=cwd,
        env={**os.environ, "GOPROXY": "off", "GOTOOLCHAIN": "local"},
        check=True,
        text=True,
        stdout=subprocess.PIPE,
    ).stdout


def safe_name(value: str) -> str:
    return re.sub(r"[^A-Za-z0-9._-]+", "_", value).strip("_")


def license_files(directory: Path) -> list[Path]:
    files = [
        path
        for path in directory.iterdir()
        if path.is_file() and not path.is_symlink() and path.stat().st_size
        and any(
            path.name.lower().startswith(f"{candidate}.")
            or path.name.lower().startswith(f"{candidate}-")
            or path.name.lower() == candidate
            for candidate in LICENSE_NAMES
        )
    ]
    return sorted(files, key=lambda path: path.name.lower())


def copy_materials(
    output: Path, ecosystem: str, name: str, version: str, source: Path,
    recursive: bool = False,
) -> list[str]:
    destination = output / "LICENSES" / ecosystem / safe_name(f"{name}@{version}")
    copied = []
    materials = license_files(source)
    if recursive:
        for directory in sorted(source.rglob("*")):
            if directory.is_dir() and not directory.is_symlink():
                materials.extend(license_files(directory))
    for material in materials:
        target = destination / material.relative_to(source)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(material, target)
        copied.append(target.relative_to(output).as_posix())
    if not copied and ecosystem == "npm":
        for candidate in ("package.json", "README.md", "README"):
            material = source / candidate
            if material.is_file() and not material.is_symlink():
                destination.mkdir(parents=True, exist_ok=True)
                target = destination / f"UPSTREAM_{material.name}"
                shutil.copyfile(material, target)
                copied.append(target.relative_to(output).as_posix())
    return copied


def go_packages(binary: Path, output: Path) -> list[tuple[str, str, str | None, Path, list[str]]]:
    info = json.loads(run("go", "version", "-m", "-json", str(binary.resolve())))
    if info.get("Path") != "github.com/oai404iao/ai_gateway/cmd/gateway" or not info.get("Deps"):
        raise RuntimeError("expected a Gateway binary with Go module build information")
    deps = info["Deps"]
    if any(d.get("Replace") or not d.get("Sum") for d in deps):
        raise RuntimeError("release dependencies must be checksum-pinned without replacements")
    selected = run(
        "go", "list", "-mod=readonly", "-m", "-f", "{{.Path}}|{{.Version}}|{{.Sum}}|{{.Dir}}",
        *(d["Path"] for d in deps),
    )
    modules = {}
    for line in selected.splitlines():
        name, version, checksum, directory = line.split("|", 3)
        if not directory:
            raise RuntimeError(f"missing extracted module: {name}")
        modules[name] = (version, checksum, Path(directory))

    goroot = Path(run("go", "env", "GOROOT").strip())
    source = goroot if (goroot / "LICENSE").is_file() else Path("/usr/share/licenses/go")
    version = info["GoVersion"]
    if version != run("go", "env", "GOVERSION").strip():
        raise RuntimeError("generate Go notices with the toolchain used to build the release")
    result = [("Go", version, "BSD-3-Clause", source, copy_materials(output, "go", "Go", version, source))]
    vendor = goroot / "src/vendor/golang.org/x"
    if vendor.is_dir():
        for dep in sorted(vendor.iterdir()):
            if dep.is_dir() and license_files(dep):
                name = f"stdlib/vendor/golang.org/x/{dep.name}"
                result.append((name, version, None, dep, copy_materials(output, "go", name, version, dep)))
    for d in deps:
        name = d["Path"]
        if name not in modules or modules[name][:2] != (d["Version"], d["Sum"]):
            raise RuntimeError(f"binary dependency does not match locked module: {name}")
        version, _, source = modules[name]
        result.append((name, version, None, source, copy_materials(output, "go", name, version, source, recursive=True)))
    return sorted(result)


def walk_npm_dependencies(dependencies: dict[str, object]) -> Iterable[dict[str, object]]:
    for dependency in dependencies.values():
        assert isinstance(dependency, dict)
        yield dependency
        nested = dependency.get("dependencies", {})
        if isinstance(nested, dict):
            yield from walk_npm_dependencies(nested)


def npm_packages(console_dir: Path, output: Path) -> list[tuple[str, str, str | None, Path, list[str]]]:
    frozen_tree = console_dir / "production-dependencies.json"
    listing = (
        json.loads(frozen_tree.read_text(encoding="utf-8"))
        if frozen_tree.is_file()
        else json.loads(
            run(
                "pnpm",
                "list",
                "--prod",
                "--depth",
                "Infinity",
                "--json",
                cwd=console_dir,
            )
        )
    )
    seen: set[tuple[str, str]] = set()
    result = []
    root_dependencies = listing[0].get("dependencies", {})
    if not isinstance(root_dependencies, dict) or not root_dependencies:
        raise RuntimeError("missing Console production dependency tree")
    for dependency in walk_npm_dependencies(root_dependencies):
        name = str(dependency["from"])
        version = str(dependency["version"])
        if (name, version) in seen:
            continue
        seen.add((name, version))
        source = Path(str(dependency["path"]))
        manifest = json.loads((source / "package.json").read_text(encoding="utf-8"))
        result.append(
            (
                name,
                version,
                manifest.get("license"),
                source,
                copy_materials(output, "npm", name, version, source),
            )
        )
    return sorted(result)


def write_index(
    output: Path,
    go: list[tuple[str, str, str | None, Path, list[str]]],
    npm: list[tuple[str, str, str | None, Path, list[str]]],
) -> None:
    missing = [
        f"{ecosystem}:{name}@{version}"
        for ecosystem, packages in (("go", go), ("npm", npm))
        for name, version, _license, _source, materials in packages
        if not materials
    ]
    if missing:
        raise RuntimeError(
            "dependencies without a top-level license/notice file:\n"
            + "\n".join(sorted(missing))
        )

    shadcn = "LICENSES/shadcn-ui-MIT.txt"
    quickjs = "LICENSES/quickjs.txt"
    shutil.copyfile(ROOT / shadcn, output / shadcn)
    shutil.copyfile(ROOT / quickjs, output / quickjs)
    lines = [
        "# Third-party license materials",
        "",
        "Generated from the Gateway binary, Go modules, Console dependencies and bundled source.",
        "The `LICENSES/` tree preserves the license and notice files supplied by each",
        "redistributed dependency. For packages that publish no standalone license",
        "file, it instead retains their upstream manifest and README as `UPSTREAM_*`",
        "material; this condition should be reviewed before changing those packages.",
        "",
        "## Console component source",
        "",
        f"shadcn/ui, Copyright (c) 2023 shadcn. [MIT]({shadcn})",
        "",
        "## Embedded JavaScript engine",
        "",
        f"QuickJS-NG, fastschema/qjs glue and codemode-go WASM build. [MIT and build sources]({quickjs})",
        "",
    ]
    for title, packages in (("Go runtime and linked dependencies", go), ("Console production dependencies", npm)):
        lines.extend([f"## {title}", "", "| Package | Declared license | Materials |", "| --- | --- | --- |"])
        for name, version, license_id, _source, materials in packages:
            lines.append(
                f"| `{name}@{version}` | `{license_id or 'NOASSERTION'}` | "
                + "<br>".join(f"`{material}`" for material in materials)
                + " |"
            )
        lines.append("")
    (output / "THIRD_PARTY_NOTICES.md").write_text("\n".join(lines), encoding="utf-8")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "--output",
        type=Path,
        default=ROOT / "target" / "third-party-licenses",
        help="directory that receives THIRD_PARTY_NOTICES.md and LICENSES/",
    )
    parser.add_argument("--binary", type=Path, default=ROOT / "bin/ai-gateway")
    arguments = parser.parse_args()
    output = arguments.output.resolve()
    try:
        output.mkdir(parents=True, exist_ok=True)
        index = output / "THIRD_PARTY_NOTICES.md"
        licenses = output / "LICENSES"
        if index.is_symlink() or licenses.is_symlink():
            raise RuntimeError("refusing symlinked output")
        if licenses.exists():
            if not index.is_file() or not index.read_text(encoding="utf-8").startswith("# Third-party license materials\n"):
                raise RuntimeError("refusing to replace unrecognized license materials")
        with tempfile.TemporaryDirectory(dir=output) as temporary:
            stage = Path(temporary)
            go = go_packages(arguments.binary, stage)
            npm = npm_packages(ROOT / "web" / "console", stage)
            write_index(stage, go, npm)
            if licenses.exists():
                shutil.rmtree(licenses)
            (stage / "LICENSES").rename(licenses)
            (stage / index.name).replace(index)
    except (OSError, RuntimeError, subprocess.CalledProcessError, ValueError, KeyError) as error:
        print(f"license material generation failed: {error}", file=sys.stderr)
        return 1
    print(output)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
