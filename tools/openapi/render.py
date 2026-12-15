"""Export only the OpenAPI document, using the verified module's own projection."""

import argparse
import importlib.util
import json
import os
import re
import subprocess
from pathlib import Path
from types import SimpleNamespace

import yaml
from google.protobuf import descriptor_pb2, descriptor_pool, message_factory

ROOT = Path(__file__).resolve().parents[2]
MODULE = "github.com/AsterLabsHQ/aster-proto"


def go(*args):
    return subprocess.check_output(
        ["go", *args], cwd=ROOT, env={**os.environ, "GOWORK": "off", "GOFLAGS": ""}
    )


def module_dir():
    mod = json.loads(go("list", "-mod=readonly", "-m", "-json", MODULE))
    revision = (ROOT / "tools/protogen/revision").read_text().strip()
    if (
        "Replace" in mod
        or mod["Path"] != MODULE
        or not mod["Version"].endswith("-" + revision[:12])
        or not re.fullmatch("[0-9a-f]{40}", revision)
    ):
        raise ValueError("expected the approved public aster-proto module")
    # A version-qualified download cannot add a missing pin to go.sum.
    version = MODULE + "@" + mod["Version"]
    source = json.loads(go("mod", "download", "-json", version))
    checksum = f"{MODULE} {mod['Version']} {source['Sum']}"
    if checksum not in (ROOT / "go.sum").read_text().splitlines():
        raise ValueError("missing or incorrect aster-proto checksum")
    go("mod", "verify")  # detect edits to extracted code and annotations
    return Path(source["Dir"])


def descriptors():
    # Decode extensions dynamically from the Go registry. No generated Python
    # packages or descriptor files are needed, even temporarily.
    data = go("run", "-mod=readonly", "./cmd/openapi")
    parse = descriptor_pb2.FileDescriptorSet.FromString
    files = {file.name: file for file in parse(data).file}
    pool = descriptor_pool.Default()
    for name in (
        "google/api/http.proto",
        "google/api/annotations.proto",
        "common/v1/options.proto",
    ):
        pool.Add(files[name])
    common = pool.FindFileByName("common/v1/options.proto")
    opts = SimpleNamespace(
        **common.extensions_by_name,
        **{v.name: v.number for v in common.enum_types_by_name["Layout"].values},
        Parameter=message_factory.GetMessageClass(
            common.message_types_by_name["Parameter"]
        ),
    )
    http = SimpleNamespace(http=pool.FindExtensionByName("google.api.http"))
    return [f for f in parse(data).file if f.package.startswith("aster.")], opts, http


def render(module):
    files, opts, http = descriptors()
    os.chdir(module)  # projection.Contract reads annotations relative to this root.
    spec = importlib.util.spec_from_file_location(
        "projection", module / "tools/projection.py"
    )
    projection = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(projection)
    layout = json.loads(Path("tools/layout.json").read_text())

    # Restore the original document order after the common/business split.
    # Only reorder projection inputs. Do not merge or re-register services.
    def order(key):
        names = (name for p in sorted(layout) for name in layout[p][key])
        return {name: n for n, name in enumerate(names)}

    methods = order("methods")
    messages = order("messages")
    files.sort(key=lambda f: (f.package, f.name))
    contract = projection.Contract(files, opts, http)
    contract.methods.sort(key=lambda m: methods[m[2].name])
    # Only top-level schemas enter the document. Nested messages are
    # referenced by full name during projection.
    contract.messages = dict(
        sorted(
            contract.messages.items(),
            key=lambda item: messages.get(item[1].name, len(messages)),
        )
    )
    return contract.render()


class Dumper(yaml.SafeDumper):
    def ignore_aliases(self, data):
        return True


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", type=Path, default=ROOT / "api/openapi.yaml")
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    path = args.out.resolve()
    doc = render(module_dir())
    data = yaml.dump(
        doc, Dumper=Dumper, sort_keys=False, allow_unicode=True, width=115
    ).encode()
    if args.check:
        if not path.is_file() or path.read_bytes() != data:
            raise SystemExit(f"missing or stale OpenAPI document: {path}")
    else:
        path.write_bytes(data)
    print(
        f"OpenAPI {doc['openapi']}: {len(doc['paths'])} paths, "
        f"{len(doc['components']['schemas'])} schemas"
    )


if __name__ == "__main__":
    main()
