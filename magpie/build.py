#!/usr/bin/env python3
"""Build a local Magpie extension archive from the pinned upstream tree."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

HERE = Path(__file__).resolve().parent
REV = "885ede2bd4aec87f7617dffe77d29a94d7526879"
UPSTREAM = "https://github.com/yetone/magpie.git"
UPSTREAM_VERSION = "v0.1.8072"
ADAPTER_REVISION = "r1"
PACKAGES = ("cli", "gateway", "gui", "library", "provider")


def digest(path):
    sha = hashlib.sha256()
    with path.open("rb") as src:
        for block in iter(lambda: src.read(1 << 20), b""):
            sha.update(block)
    return sha.hexdigest()


def package(src, binary, output):
    files = {
        "plugin.json": HERE / "plugin.json",
        "icon.png": src / "build/windows/icon-256.png",
        "LICENSE": src / "LICENSE",
        "NOTICE": HERE / "NOTICE",
        "THIRD_PARTY_NOTICES": src / "THIRD_PARTY_NOTICES",
        "bin/magpie": binary,
    }
    with output.open("xb") as dest, gzip.GzipFile(
        filename="", mode="wb", fileobj=dest, mtime=0
    ) as gz, tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tar:
        for name, path in files.items():
            entry = tarfile.TarInfo(name)
            entry.mode = 0o755 if path == binary else 0o644
            entry.size = path.stat().st_size
            with path.open("rb") as data:
                tar.addfile(entry, data)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new .tar.gz file")
    parser.add_argument("--mirror", type=Path, help="local upstream Git repository")
    parser.add_argument("--test", action="store_true", help="run the adapter tests first")
    args = parser.parse_args()
    package_version = json.loads((HERE / "plugin.json").read_bytes())["version"]
    notice = (HERE / "NOTICE").read_text()
    if (f"tag {UPSTREAM_VERSION} (commit {REV})" not in notice or
            f"cchouse {package_version} (adapter revision {ADAPTER_REVISION})" not in notice):
        raise SystemExit("NOTICE must match the manifest, upstream pin and adapter revision")
    print(f"Magpie {UPSTREAM_VERSION} ({REV}), adapter {ADAPTER_REVISION}, package {package_version}", flush=True)
    env = dict(os.environ, GOENV="off", GOFLAGS="", GOWORK="off", GOTOOLCHAIN="local",
               GOMAXPROCS="2")
    # GOENV=off only ignores the Go config file. Start tests on the host
    # toolchain defaults and set the archive target explicitly below.
    for key in ("GOOS", "GOARCH", "GOARM64", "GOEXPERIMENT", "GOFIPS140",
                "GOROOT", "GODEBUG", "GO_EXTLINK_ENABLED", "GOCACHEPROG", "CGO_ENABLED"):
        env.pop(key, None)
    version = subprocess.check_output(["go", "env", "GOVERSION"], env=env, text=True)
    if version.strip() != "go1.27.5":
        raise SystemExit("Go 1.27.5 is required")
    if args.output.exists():
        raise SystemExit("choose a new archive name")
    with tempfile.TemporaryDirectory() as temp:
        src = Path(temp) / "src"
        src.mkdir()

        def run(*args, **options):
            subprocess.run(args, cwd=src, check=True, env=env, **options)

        run("git", "init", "-q")
        remote = args.mirror.resolve().as_uri() if args.mirror else UPSTREAM
        run("git", "fetch", "--no-tags", "--depth=1", remote, REV)
        run("git", "checkout", "-q", "--detach", "FETCH_HEAD")
        if subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=src).strip() != REV.encode():
            raise SystemExit("unexpected upstream revision")
        run("git", "apply", "--whitespace=error", HERE / "entry.patch", HERE / "directory.patch")
        for package_name in PACKAGES:
            for file in sorted((HERE / package_name).glob("*.go")):
                with (src / "internal" / package_name / file.name).open("xb") as dest:
                    dest.write(file.read_bytes())
        if args.test:
            run("go", "test", "-p", "2", "-race", "-count=1",
                "./internal/cli/cch_plugin.go", "./internal/cli/cch_plugin_test.go",
                "./internal/cli/cch_manage.go", "./internal/cli/cch_manage_test.go")
            # Compile the real packages with only this overlay's tests. The
            # upstream gateway has thousands of unrelated test sources.
            tests = Path(temp) / "tests.json"
            tests.write_text(json.dumps({"Replace": {
                str(file): "" for name in PACKAGES
                for file in (src / "internal" / name).glob("*_test.go")
                if not (HERE / name / file.name).exists()
            }}))
            env["CGO_ENABLED"] = "0"
            run("go", "test", "-p", "2", "-count=1", "-mod=readonly", "-trimpath",
                "-overlay", tests,
                "-tags=nogui,grpcnotrace", "-run=^TestCCH", *(f"./internal/{name}" for name in PACKAGES))
        binary = Path(temp) / "magpie"
        env.update(CGO_ENABLED="0", GOOS="linux", GOARCH="arm64", GOARM64="v8.0")
        run("go", "build", "-p", "2", "-mod=readonly", "-buildvcs=false", "-trimpath",
            "-tags=nogui,grpcnotrace", f"-ldflags=-s -w -X main.version={UPSTREAM_VERSION}",
            "-o", binary, ".")
        run("go", "mod", "verify")
        package(src, binary, args.output)
        print(digest(binary), "bin/magpie")
        print(digest(args.output), args.output)


if __name__ == "__main__":
    main()
