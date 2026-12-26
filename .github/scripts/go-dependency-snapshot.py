#!/usr/bin/env python3
"""Create a dependency submission snapshot from the locked Go module graph."""

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import subprocess
from urllib.parse import quote


def run(*args, cwd=None):
    return subprocess.check_output(args, cwd=cwd, text=True)


def json_objects(output):
    decoder = json.JSONDecoder()
    whitespace = re.compile(r"\s*")
    index = whitespace.match(output).end()
    while index < len(output):
        value, index = decoder.raw_decode(output, index)
        yield value
        index = whitespace.match(output, index).end()


def package_url(path, version):
    return f"pkg:golang/{quote(path, safe='/')}@{quote(version, safe='')}"


def resolved_package(module):
    path, version = module["Path"], module["Version"]
    package = {
        "package_url": package_url(path, version),
        "relationship": "indirect" if module.get("Indirect") else "direct",
        "dependencies": [],
    }
    replacement = module.get("Replace")
    if replacement is None:
        return package
    if replacement.get("Version"):
        package["package_url"] = package_url(replacement["Path"], replacement["Version"])
        return package
    if path != "gorm.io/driver/clickhouse" or replacement["Path"] != "../clickhouse":
        raise ValueError(f"Unsupported local replacement for {path}")
    revision = run("git", "rev-parse", "HEAD", cwd="../clickhouse").strip()
    if revision != os.environ["CLICKHOUSE_SHA"]:
        raise ValueError("The ClickHouse source does not match its pinned revision")
    package["metadata"] = {
        "fork_repository": "tlalocweb/clickhouse",
        "fork_revision": revision,
    }
    return package


def selected_edges(graph, selected, packages):
    edges = {path: set() for path in selected}
    for line in graph.splitlines():
        source, target = line.split()
        source_path, _, source_version = source.rpartition("@")
        target_path, _, _ = target.rpartition("@")
        if selected.get(source_path) == source_version and target_path in packages:
            edges[source_path].add(packages[target_path]["package_url"])
    return edges


def add_package_edges(edges, packages, dependencies, module_by_package):
    # Some legacy modules lack requirements for imports used by the build.
    for dependency in dependencies:
        source = module_by_package.get(dependency["ImportPath"])
        if source not in edges:
            continue
        import_map = dependency.get("ImportMap", {})
        for imported in dependency.get("Imports", ()):
            target = module_by_package.get(import_map.get(imported, imported))
            if target in packages and target != source:
                edges[source].add(packages[target]["package_url"])


def module_manifest():
    modules = [
        module
        for module in json_objects(run("go", "list", "-mod=readonly", "-m", "-json", "all"))
        if not module.get("Main")
    ]
    selected = {module["Path"]: module["Version"] for module in modules}
    packages = {module["Path"]: resolved_package(module) for module in modules}
    edges = selected_edges(run("go", "mod", "graph"), selected, packages)
    runtime = set(run(
        "go", "list", "-mod=readonly", "-deps",
        "-f", "{{with .Module}}{{.Path}}{{end}}",
        ".", "./model/tools/hulactl", "./model/tools/hulabuild",
    ).split())
    dependencies = list(json_objects(run(
        "go", "list", "-mod=readonly", "-deps", "-test", "-json", "./...",
    )))
    module_by_package = {
        dependency["ImportPath"]: dependency["Module"]["Path"]
        for dependency in dependencies if dependency.get("Module")
    }
    add_package_edges(edges, packages, dependencies, module_by_package)
    development = set(module_by_package.values()) - runtime
    for path, package in packages.items():
        package["dependencies"] = sorted(edges[path])
        if path in runtime:
            package["scope"] = "runtime"
        elif path in development:
            package["scope"] = "development"
    resolved = {package["package_url"]: package for package in packages.values()}
    if not runtime.intersection(selected) or len(resolved) != len(selected):
        raise ValueError("The module graph is empty or has duplicate package URLs")
    return {"name": "go.mod", "file": {"source_location": "go.mod"}, "resolved": resolved}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    revision = run("git", "rev-parse", "HEAD").strip()
    if revision != os.environ["GITHUB_SHA"]:
        raise ValueError("The checkout does not match the snapshot revision")
    run_id = os.environ["GITHUB_RUN_ID"]
    manifest = module_manifest()
    snapshot = {
        "version": 0,
        "sha": revision,
        "ref": os.environ["GITHUB_REF"],
        "job": {
            "id": run_id,
            "correlator": "hula-locked-go-dependencies",
            "html_url": f"https://github.com/tlalocweb/hulation/actions/runs/{run_id}",
        },
        "detector": {
            "name": "Hula Go module graph",
            "version": "1.0.0",
            "url": "https://github.com/tlalocweb/hulation",
        },
        "scanned": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "manifests": {"go.mod": manifest},
    }
    with args.output.open("x", encoding="utf-8") as output:
        json.dump(snapshot, output, indent=2, sort_keys=True)
        output.write("\n")
    packages = manifest["resolved"].values()
    print(f"Wrote {len(packages)} Go modules and "
          f"{sum(len(item['dependencies']) for item in packages)} dependency links")


if __name__ == "__main__":
    main()
