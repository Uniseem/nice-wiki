#!/usr/bin/env python3
"""构建内嵌网页的 nice-wiki。"""

import argparse
import fcntl
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

TARGETS = {("linux", "amd64"), ("linux", "arm64"), ("darwin", "amd64"), ("darwin", "arm64")}


ROOT = Path(__file__).resolve().parent.parent


def build(output, target, cache):
    output.parent.mkdir(parents=True, exist_ok=True)
    package = ROOT / "cmd" / "nice-wiki"
    payload = package / "payload"
    with tempfile.TemporaryDirectory(dir=package, prefix=".bundle-") as temporary:
        stage = Path(temporary)
        runtime = stage / "runtime"
        (runtime / "licenses").mkdir(parents=True)
        env = {**os.environ, "NW_WEB_OUT": str(stage / "web")}
        subprocess.run(["pnpm", "install", "--frozen-lockfile"], cwd=ROOT, env=env, check=True)
        subprocess.run(["pnpm", "build"], cwd=ROOT, env=env, check=True)
        shutil.copyfile(ROOT / "node_modules/@fontsource-variable/figtree/LICENSE", runtime / "licenses/Figtree-OFL.txt")
        for name in ("dnd-kit-MIT.txt", "Gravity-Icons-MIT.txt", "ArcMD-MIT.txt", "Opensource-UI-MIT.txt", "MCP-Go-SDK.txt", "pi-go-MIT.txt"):
            shutil.copyfile(ROOT / "docs" / "licenses" / name, runtime / "licenses" / name)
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
    "go": "Go 1.26 或更新：https://go.dev/dl/",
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
    if target not in TARGETS:
        parser.error("构建目标支持 Linux amd64/arm64 和 macOS amd64/arm64")
    cache = ROOT / ".local" / "single-build"
    cache.mkdir(parents=True, exist_ok=True)
    output = args.output.resolve()
    with (cache / "build.lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        build(output, target, cache)
    print(f"发布文件：{output}")


if __name__ == "__main__":
    main()
