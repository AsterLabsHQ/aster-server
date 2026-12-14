"""Rebuild from the source protos in a clean directory, never from OpenAPI."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

from google.protobuf import descriptor_pb2
import yaml


ROOT = Path(__file__).resolve().parents[2]
HERE = Path("tools/protogen")
DOMAINS = {"identity", "project", "workitem", "planning", "insights", "common"}


def run(*args):
    return subprocess.check_output(args, text=True).strip()


def compile_api(work, out):
    if run("protoc", "--version") != "libprotoc 36.1":
        raise SystemExit("protoc 36.1 is required")
    kratos = run(
        "go",
        "list",
        "-mod=readonly",
        "-m",
        "-f",
        "{{.Dir}}",
        "github.com/go-kratos/kratos/v3",
    )
    if not kratos:
        run("go", "mod", "download", "github.com/go-kratos/kratos/v3")
        return compile_api(work, out)
    sources = sorted(Path("api").rglob("*.proto"))
    for path in sources:
        if (
            len(path.parts) != 4
            or path.parts[1] not in DOMAINS
            or path.parts[2] != "v1"
        ):
            raise ValueError(f"unexpected API source {path}")
    protoc = ["protoc", "-I.", "-I" + kratos + "/third_party"]
    # Bootstrap extensions in isolation. Even a checkout with no generated Go
    # files and no embedded openapi.yaml can regenerate the complete API.
    run(
        *protoc,
        f"--python_out={work}",
        "api/common/v1/options.proto",
        "google/api/annotations.proto",
        "google/api/http.proto",
    )
    sys.path.insert(0, str(work))
    flags = []
    for name in ["go", "go-grpc", "go-http"]:
        tool = "protoc-gen-" + name
        flags += [
            f"--plugin={tool}=" + run("go", "tool", "-n", tool),
            f"--{name}_out=paths=source_relative:{out}",
        ]
    run(*protoc, *flags, f"--descriptor_set_out={work}/api.bin", *sources)
    from api.common.v1 import options_pb2
    from google.api import annotations_pb2

    files = descriptor_pb2.FileDescriptorSet.FromString(
        (work / "api.bin").read_bytes()
    ).file
    return files, options_pb2, annotations_pb2


def digest(value):
    return hashlib.sha256(
        json.dumps(
            value, sort_keys=True, ensure_ascii=False, separators=(",", ":")
        ).encode()
    ).hexdigest()


def compare(expected, actual, label):
    errors = [
        f"{label} {k}"
        for k in sorted(expected.keys() | actual.keys())
        if expected.get(k) != actual.get(k)
    ]
    if errors:
        raise ValueError("migration baseline mismatch: " + ", ".join(errors[:20]))


def check_baseline(doc):
    expected = {}
    for line in (HERE / "baseline.tsv").read_text().splitlines():
        if line.startswith("#"):
            continue
        method, path, oid, *_, sha = line.split("\t")
        expected[method + " " + path] = (oid, sha)
    actual = {}
    for path, entry in doc["paths"].items():
        for method, operation in entry.items():
            if method != "parameters":
                actual[method.upper() + " " + path] = (
                    operation["operationId"],
                    digest([entry.get("parameters"), operation]),
                )
    compare(expected, actual, "operation")
    actual = {
        "document": digest(
            {k: v for k, v in doc.items() if k not in ("paths", "components")}
        )
    }
    for category, items in doc["components"].items():
        for key, value in items.items():
            actual[category + "/" + key] = digest(value)
    expected = {
        key: sha
        for sha, key in (
            line.split()
            for line in (HERE / "components.sha256").read_text().splitlines()
        )
    }
    compare(expected, actual, "component")


def check_wire(files, update):
    # Unlike generated files, this reviewed fingerprint is never refreshed by
    # make proto. It also covers unbound types and the internal mTLS service.
    lock = HERE / "descriptors.sha256"
    hashes = {
        f.name: hashlib.sha256(f.SerializeToString(deterministic=True)).hexdigest()
        for f in files
    }
    if update:
        lock.write_text(
            "".join(f"{value}  {name}\n" for name, value in sorted(hashes.items()))
        )
    else:
        compare(
            {
                name: value
                for value, name in (
                    line.split() for line in lock.read_text().splitlines()
                )
            },
            hashes,
            "descriptor",
        )


def install(out, target, check):
    generated = {file.relative_to(out) for file in out.rglob("*") if file.is_file()}
    existing = {
        file.relative_to(target)
        for pattern in (
            "api/**/*.pb.go",
            "internal/service/**/*.pb.go",
            "api/openapi.yaml",
        )
        for file in target.glob(pattern)
    }
    unexpected = existing - generated
    if unexpected:
        raise ValueError(
            "unexpected generated files: " + str(sorted(map(str, unexpected)))
        )
    stale = []
    for path in sorted(generated):
        dest = target / path
        content = (out / path).read_bytes()
        if not dest.exists() or dest.read_bytes() != content:
            stale.append(str(path))
            if not check:
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_bytes(content)
    if check and stale:
        raise ValueError("missing or stale outputs: " + ", ".join(stale))


class Dumper(yaml.SafeDumper):
    def ignore_aliases(self, data):
        return True


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--check", action="store_true")
    parser.add_argument("--out", type=Path, default=Path("."))
    parser.add_argument("--update-descriptor-lock", action="store_true")
    args = parser.parse_args()
    os.chdir(ROOT)
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        out = work / "output"
        out.mkdir()
        files, opts, http = compile_api(work, out)
        from openapi import Contract

        spec = Contract(files, opts, http)
        doc = spec.render()
        import bindings
        bindings.generate(out, spec.methods, opts)
        path = out / "api/openapi.yaml"
        with path.open("w") as stream:
            yaml.dump(
                doc,
                stream,
                Dumper=Dumper,
                sort_keys=False,
                allow_unicode=True,
                width=115,
            )
        if args.check:
            check_baseline(yaml.safe_load(path.read_text()))
        if args.check or args.update_descriptor_lock:
            check_wire(files, args.update_descriptor_lock)
        install(out, args.out, args.check)
        print(
            f"{len(files)} proto files, {len(spec.methods)} HTTP operations, {len(doc['paths'])} paths, {len(doc['components']['schemas'])} schemas"
        )


if __name__ == "__main__":
    main()
