"""Black-box checks. Copy only inputs, then corrupt disposable outputs and sources."""

import hashlib
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def run(root, target, *errors):
    result = subprocess.run(
        ["make", target, f"PYTHON={sys.executable}"],
        cwd=root,
        check=False,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    )
    if not errors:
        check(result.returncode == 0, result.stdout)
    else:
        check(
            result.returncode != 0 and all(s in result.stdout for s in errors),
            result.stdout,
        )
        print("Rejected", ", ".join(errors))


def hashes(root):
    return {
        p.relative_to(root): hashlib.sha256(p.read_bytes()).hexdigest()
        for p in root.rglob("*")
        if p.is_file()
    }


def main():
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        for pattern in (
            "Makefile",
            "go.mod",
            "go.sum",
            "tools/protogen/*",
            "api/**/*.proto",
            "api/openapi/*.json",
        ):
            for src in ROOT.glob(pattern):
                if src.is_file():
                    dest = root / src.relative_to(ROOT)
                    dest.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(src, dest)
        run(root, "proto")
        first = hashes(root)
        run(root, "proto")
        check(first == hashes(root), "nondeterministic regeneration")
        run(root, "check-proto")
        print("Clean generation and two-run comparison passed")
        api = root / "api"
        spec = api / "openapi.yaml"
        source = api / "insights/v1/search.proto"
        go = source.with_suffix(".pb.go")
        http = go.with_name("search_http.pb.go")
        grpc = go.with_name("search_grpc.pb.go")
        bindings = root / "internal/service/route/bindings.pb.go"
        spec.write_text("invalid: [")
        http.unlink()
        grpc.write_text("// stale")
        run(root, "check-proto", spec.name, http.name, grpc.name)
        run(root, "proto")
        check(first == hashes(root), "outputs not recovered")
        extra = http.with_name("orphan.pb.go")
        extra.touch()
        run(root, "check-proto", "unexpected generated files", extra.name)
        extra.unlink()
        extra = source.with_name("orphan.proto")
        extra.write_text(
            'syntax="proto3"; package aster.insights.v1; option go_package="github.com/AsterLabsHQ/aster-server/api/insights/v1;insightsv1";'
        )
        run(root, "check-proto", "descriptor", extra.name)
        extra.unlink()

        # Neither HTTP nor OpenAPI sees this field number change.
        original = source.read_text()
        source.write_text(original.replace("string q = 1", "string q = 9"))
        run(root, "check-proto", "descriptor", "search.proto")
        old = "/open/v1/search:suggest"
        new = "/open/v1/search:suggestions"
        source.write_text(
            original.replace("string q = 1", "string phrase = 1").replace(old, new)
        )
        run(root, "proto")
        paths = yaml.safe_load(spec.read_text())["paths"]
        check(
            old not in paths and paths[new]["get"]["parameters"][0]["name"] == "phrase",
            "OpenAPI ignored Proto",
        )
        check(
            "Phrase " in go.read_text()
            and new in http.read_text()
            and new in bindings.read_text(),
            "Go ignored Proto",
        )
        print(
            "Suggested search: changed query and path reached Go, Kratos, policy constants and OpenAPI"
        )
        run(root, "check-proto", "migration baseline mismatch", "operation")
        source.write_text(original)
        run(root, "proto")
        check(first == hashes(root), "restoration drift")
        print("Restoration is byte-identical")


if __name__ == "__main__":
    main()
