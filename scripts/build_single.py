#!/usr/bin/env python3
"""构建内嵌网页和 Agent 运行时的 nice-wiki。"""

import argparse
import fcntl
import gzip
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import urllib.request

from build_hermes import embed_hermes
from build_pageindex import embed_pageindex


ROOT = Path(__file__).resolve().parent.parent
VERSION = "v24.22.3"
NODE_RELEASES = {
    ("darwin", "arm64"): ("darwin-arm64.tar.gz", "ff6e17d4874b76d272212b908cc020d6e815fba5a6c7eaaa06add725840307fd"),
    ("linux", "arm64"): ("linux-arm64.tar.xz", "6e51a2ada00f0011cc266f65d98922b403d7ad88f809ca2aa615a5fe1ce6e86c"),
    ("linux", "amd64"): ("linux-x64.tar.xz", "4f2b175a6d53a5c617a80dba2676238a0688cef28c6da4eba35c7d844e66fcfb"),
}


def checksum(path):
    digest = hashlib.sha256()
    with path.open("rb") as file:
        for piece in iter(lambda: file.read(1 << 20), b""):
            digest.update(piece)
    return digest.hexdigest()


def node_archive(cache, release, expected):
    filename = f"node-{VERSION}-{release}"
    archive = cache / filename
    if not archive.is_file() or checksum(archive) != expected:
        with tempfile.NamedTemporaryFile(dir=cache, delete=False) as temporary:
            pending = Path(temporary.name)
            try:
                with urllib.request.urlopen(f"https://nodejs.org/dist/{VERSION}/{filename}", timeout=60) as response:
                    shutil.copyfileobj(response, temporary)
                temporary.close()
                if checksum(pending) != expected:
                    raise RuntimeError("Node.js 下载校验不符")
                pending.replace(archive)
            finally:
                pending.unlink(missing_ok=True)
    return archive


def embed_node(archive, runtime):
    directory = archive.name.split(".tar.", 1)[0]
    with tarfile.open(archive) as source:
        with source.extractfile(f"{directory}/bin/node") as node:
            with (runtime / "node.gz").open("wb") as output:
                with gzip.GzipFile(fileobj=output, mode="wb", compresslevel=5, mtime=0) as compressed:
                    shutil.copyfileobj(node, compressed)
        with source.extractfile(f"{directory}/LICENSE") as license_file:
            (runtime / "licenses" / "Node.js-LICENSE.txt").write_bytes(license_file.read())


def build(output, target, cache):
    release, expected = NODE_RELEASES[target]
    archive = node_archive(cache, release, expected)
    output.parent.mkdir(parents=True, exist_ok=True)
    package = ROOT / "cmd" / "nice-wiki"
    payload = package / "payload"
    with tempfile.TemporaryDirectory(dir=package, prefix=".bundle-") as temporary:
        stage = Path(temporary)
        runtime = stage / "runtime"
        env = {**os.environ, "NW_WEB_OUT": str(stage / "web"), "NW_AGENT_OUT": str(runtime / "worker.mjs")}
        subprocess.run(["pnpm", "install", "--frozen-lockfile"], cwd=ROOT, env=env, check=True)
        subprocess.run(["pnpm", "build"], cwd=ROOT, env=env, check=True)
        embed_node(archive, runtime)
        embed_hermes(runtime, target)
        embed_pageindex(runtime, target)
        for name in ("dnd-kit-MIT.txt", "Gravity-Icons-MIT.txt", "ArcMD-MIT.txt", "Opensource-UI-MIT.txt", "MCP-Go-SDK.txt"):
            shutil.copyfile(ROOT / "docs" / "licenses" / name, runtime / "licenses" / name)
        version = hashlib.sha256((expected + checksum(runtime / "worker.mjs")).encode()).hexdigest()
        (runtime / "version").write_text(version + "\n", encoding="utf-8")
        shutil.copyfile(ROOT / "THIRD_PARTY_NOTICES.md", stage / "THIRD_PARTY_NOTICES.md")
        if payload.exists():
            shutil.rmtree(payload)
        payload.mkdir()
        try:
            for path in stage.iterdir():
                path.rename(payload / path.name)
            with tempfile.TemporaryDirectory(dir=output.parent, prefix=".nice-wiki-") as release_dir:
                executable = Path(release_dir) / output.name
                goos, goarch = target
                env = {**os.environ, "GOOS": goos, "GOARCH": goarch, "CGO_ENABLED": "0"}
                subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-tags", "singlefile", "-ldflags", "-s -w",
                                "-o", str(executable), "./cmd/nice-wiki"], cwd=ROOT, env=env, check=True)
                executable.replace(output)
        finally:
            shutil.rmtree(payload)


# 缺工具时直接说缺什么、去哪装，不让 subprocess 抛一串 Python 回溯。
TOOLS = {
    "go": "Go 1.25 或更新：https://go.dev/dl/",
    "node": "Node.js 20 或更新：https://nodejs.org/",
    "pnpm": "pnpm 9：装好 Node.js 后运行 corepack enable",
}


def require_tools():
    missing = [f"  {name}：{hint}" for name, hint in TOOLS.items() if shutil.which(name) is None]
    if missing:
        raise SystemExit("构建单文件版缺少工具，装好后重试：\n" + "\n".join(missing))


def main():
    require_tools()
    goos, goarch = subprocess.check_output(["go", "env", "GOOS", "GOARCH"], cwd=ROOT, text=True).split()
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--goos", default=goos, help="目标操作系统")
    parser.add_argument("--goarch", default=goarch, help="目标 CPU 架构")
    parser.add_argument("--output", type=Path, default=ROOT / "bin" / "nice-wiki", help="发布文件路径")
    args = parser.parse_args()
    target = args.goos, args.goarch
    if target not in NODE_RELEASES:
        parser.error("构建目标支持 Linux amd64、Linux arm64 和 macOS arm64")
    cache = ROOT / ".local" / "single-build"
    cache.mkdir(parents=True, exist_ok=True)
    output = args.output.resolve()
    with (cache / "build.lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        build(output, target, cache)
    print(f"发布文件：{output}")


if __name__ == "__main__":
    main()
