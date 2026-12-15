"""Verify the vendored server export, or import an explicitly reviewed Git commit."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[2]
LOCK = ROOT / "tools/protogen/snapshot.json"
MODULE = "github.com/AsterLabsHQ/aster-proto"


def manifest(root):
    return {
        str(p.relative_to(root)): hashlib.sha256(p.read_bytes()).hexdigest()
        for pattern in ("api/**/*.proto", "api/openapi/*.json")
        for p in sorted(root.glob(pattern))
    }


def verify():
    lock = json.loads(LOCK.read_text())
    if lock["module"] != MODULE or not re.fullmatch("[0-9a-f]{40}", lock["commit"]):
        raise ValueError("invalid contract lock")
    actual = manifest(ROOT)
    expected = lock["files"]
    changed = sorted(
        k for k in actual.keys() | expected.keys() if actual.get(k) != expected.get(k)
    )
    if changed:
        raise ValueError("contract snapshot drift: " + ", ".join(changed))
    return lock


def sync(repo, sha):
    if not re.fullmatch("[0-9a-f]{40}", sha):
        raise ValueError("expected full reviewed commit SHA")
    old = verify()
    env = dict(
        os.environ, GOPRIVATE=MODULE, GONOPROXY=MODULE, GONOSUMDB=MODULE, GOWORK="off"
    )
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        archive = root / "source.tar"
        subprocess.run(
            ["git", "-C", repo, "archive", "--format=tar", "-o", archive, sha],
            check=True,
        )
        with tarfile.open(archive) as tar:
            tar.extractall(root / "src", filter="data")
        output = root / "export"
        subprocess.run(
            ["make", "export", f"OUT={output}"], cwd=root / "src", env=env, check=True
        )
        files = manifest(output)
        if not files or set(files) != set(old["files"]):
            raise ValueError("review export layout changes separately")
        for name in files:
            shutil.copyfile(output / name, ROOT / name)
        LOCK.write_text(
            json.dumps({"module": MODULE, "commit": sha, "files": files}, indent=2)
            + "\n"
        )
    verify()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--sync", nargs=2, metavar=("REPOSITORY", "COMMIT"))
    args = parser.parse_args()
    if args.sync:
        sync(*args.sync)
    else:
        print("Verified contract snapshot", verify()["commit"])
