"""Build ready-to-upload Linux archives from this checkout."""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parents[1]
CORE_FILES = (
    "LICENSE", "README.md", "deploy/install.sh", "deploy/mailshow.service",
)
PUBLIC_FILES = (
    "deploy/config.example.yaml", "deploy/public-tls.sh", "deploy/deferred-tls.sh",
    "deploy/mailshow-public-tls.service", "deploy/mailshow-public-tls.timer",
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
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--test-web", action="store_true", help="构建前在临时目录执行前端测试")
    mode.add_argument("--cli-only", action="store_true", help="仅打包本机管理命令和邮件服务，跳过前端构建")
    args = parser.parse_args()
    arches = ["amd64", "arm64"] if args.arch == "all" else [args.arch]
    if not shutil.which("go"):
        parser.error("构建发布包需要 Go")

    output = ROOT / "release"
    output.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output) as temp:
        work = Path(temp)
        # Isolate frontend builds from the developer's running Vite session.
        web = work / "web"
        files = CORE_FILES
        prefix = "mailshow-cli"
        if not args.cli_only:
            files += PUBLIC_FILES
            prefix = "mailshow"
            npm = shutil.which("npm.cmd" if os.name == "nt" else "npm")
            if not npm:
                parser.error("构建网页需要 npm")
            shutil.copytree(ROOT / "web", web, ignore=shutil.ignore_patterns("node_modules", "dist", ".env*"))
            subprocess.run([npm, "ci", "--include=dev", "--no-audit", "--no-fund"], cwd=web, check=True)
            if args.test_web:
                subprocess.run([npm, "test"], cwd=web, check=True)
            subprocess.run([npm, "run", "build"], cwd=web, check=True)
        for arch in arches:
            binary = work / "mailshow"
            env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
            subprocess.run([
                "go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags=-s -w",
                "-o", str(binary), "./cmd/mailshow",
            ], cwd=ROOT, env=env, check=True)
            filename = f"{prefix}-linux-{arch}.tar.gz"
            with tarfile.open(work / filename, "w:gz", compresslevel=6) as archive:
                for name in files:
                    add_file(archive, ROOT / name, name, name.endswith(".sh"))
                add_file(archive, binary, "bin/mailshow", executable=True)
                for asset in sorted((web / "dist").rglob("*")):
                    if asset.is_file():
                        add_file(archive, asset, asset.relative_to(work).as_posix())
            (work / filename).replace(output / filename)
            print(output / filename)


if __name__ == "__main__":
    main()
