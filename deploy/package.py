"""Build ready-to-upload Linux archives from this checkout."""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parents[1]
INSTALL_FILES = (
    "LICENSE", "README.md", "deploy/install.sh", "deploy/mailshow.service",
    "deploy/config.example.yaml", "deploy/public-tls.sh",
)


def add_file(archive, source, name, executable=False):
    info = tarfile.TarInfo(f"mailshow/{name}")
    info.size = source.stat().st_size
    info.mode = 0o755 if executable else 0o644
    with source.open("rb") as stream:
        archive.addfile(info, stream)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("arch", choices=["amd64", "arm64", "all"], default="all", nargs="?")
    args = parser.parse_args()
    arches = ["amd64", "arm64"] if args.arch == "all" else [args.arch]
    npm = shutil.which("npm.cmd" if os.name == "nt" else "npm")
    if not npm or not shutil.which("go"):
        parser.error("构建发布包需要 npm 和 Go")

    output = ROOT / "release"
    output.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output) as temp:
        work = Path(temp)
        # Isolate frontend builds from the developer's running Vite session.
        web = work / "web"
        shutil.copytree(ROOT / "web", web, ignore=shutil.ignore_patterns("node_modules", "dist", ".env*"))
        subprocess.run([npm, "ci", "--include=dev", "--no-audit", "--no-fund"], cwd=web, check=True)
        subprocess.run([npm, "run", "build"], cwd=web, check=True)
        for arch in arches:
            binary = work / "mailshow"
            env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
            subprocess.run([
                "go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags=-s -w",
                "-o", str(binary), "./cmd/mailshow",
            ], cwd=ROOT, env=env, check=True)
            filename = f"mailshow-linux-{arch}.tar.gz"
            with tarfile.open(work / filename, "w:gz", compresslevel=6) as archive:
                for name in INSTALL_FILES:
                    add_file(archive, ROOT / name, name, name.endswith(".sh"))
                add_file(archive, binary, "bin/mailshow", executable=True)
                for asset in sorted((web / "dist").rglob("*")):
                    if asset.is_file():
                        add_file(archive, asset, asset.relative_to(work).as_posix())
            (work / filename).replace(output / filename)
            print(output / filename)


if __name__ == "__main__":
    main()
