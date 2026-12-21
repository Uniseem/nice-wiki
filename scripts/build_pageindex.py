"""打包 PageIndex（VectifyAI/PageIndex，MIT）运行时：独立 CPython、锁定依赖和 nice-wiki 调用脚本。"""

import hashlib
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
# python-build-standalone 的独立 CPython，按平台校验发布包哈希。
CPYTHON = "3.12.16"
RELEASE = "20261208"
PYTHON_BUILDS = {
    ("darwin", "arm64"): ("aarch64-apple-darwin", "141b69743c3d14686cce46e5264152f8f906ae31d41b2d8e2987542606ce24c9"),
    ("darwin", "amd64"): ("x86_64-apple-darwin", "238b575ca849fbe0e74be01a52a52ea3585b807712063bea10a3190b77d90bc2"),
    ("linux", "arm64"): ("aarch64-unknown-linux-gnu", "ea457787dd6b1e2eb9eb942b7a81a61a2e55c69b61cc0e7f66a36402235ba720"),
    ("linux", "amd64"): ("x86_64-unknown-linux-gnu", "540c6895268822c90e4e285ce22badfce6846c3b36cf8aef62be97cd081a6b0b"),
}
SOURCE = ROOT / "libs" / "platform" / "pageindex"
# 只用 Markdown 建树和 LiteLLM 的 OpenAI 兼容调用；这些目录是代理服务和管理界面，运行时不会导入。
PRUNE = ("bin", "litellm/proxy/_experimental", "litellm/proxy/scalar")


def sha256(path):
    digest = hashlib.sha256()
    with path.open("rb") as file:
        for part in iter(lambda: file.read(1 << 20), b""):
            digest.update(part)
    return digest.hexdigest()


def verified(cache, name, url, expected):
    destination = cache / name
    if destination.exists() and sha256(destination) == expected:
        return destination
    try:
        with tempfile.NamedTemporaryFile(dir=cache, delete=False) as file:
            pending = Path(file.name)
            request = urllib.request.Request(url, headers={"User-Agent": "nice-wiki-build"})
            with urllib.request.urlopen(request, timeout=90) as download:
                shutil.copyfileobj(download, file)
        if sha256(pending) != expected:
            raise RuntimeError("运行时发布包校验失败")
        pending.replace(destination)
    finally:
        if "pending" in locals():
            pending.unlink(missing_ok=True)
    return destination


def dependencies(cache, target, python_platform):
    uv = cache / "build-tools" / "bin" / "uv"
    if not uv.is_file():
        subprocess.run([sys.executable, "-m", "pip", "install", "--disable-pip-version-check", "--target",
                        str(uv.parent.parent), "uv==0.9.30"], check=True)
    lock = SOURCE / "requirements.lock"
    target_dir = cache / ("pageindex-deps-" + "-".join(target) + "-" + sha256(lock)[:12])
    if target_dir.is_dir():
        return target_dir
    with tempfile.TemporaryDirectory(dir=cache) as temporary:
        wheels = Path(temporary) / "packages"
        subprocess.run([str(uv), "pip", "install", "--target", str(wheels), "--python-version", "3.12",
                        "--python-platform", python_platform, "--require-hashes", "--no-deps", "--only-binary", ":all:",
                        "-r", str(lock)], check=True)
        for name in PRUNE:
            shutil.rmtree(wheels / name, ignore_errors=True)
        wheels.replace(target_dir)
    return target_dir


def collect_licenses(python, wheels, output):
    for path in (python / "licenses").glob("*.txt"):
        shutil.copyfile(path, output / ("pageindex-python-" + path.name))
    for distribution in wheels.glob("*.dist-info"):
        for path in distribution.rglob("*"):
            if path.is_file() and ("license" in path.name.lower() or "notice" in path.name.lower()
                                   or "copying" in path.name.lower()):
                shutil.copyfile(path, output / ("pageindex-" + distribution.stem + "-" + path.name))


def embed_pageindex(runtime, target):
    cache = ROOT / ".local" / "pageindex-build"
    cache.mkdir(parents=True, exist_ok=True)
    platform, expected = PYTHON_BUILDS[target]
    filename = f"cpython-{CPYTHON}+{RELEASE}-{platform}-install_only_stripped.tar.gz"
    archive = verified(cache, filename,
                       f"https://github.com/astral-sh/python-build-standalone/releases/download/{RELEASE}/{filename}", expected)
    wheels = dependencies(cache, target, platform)
    worker = SOURCE / "pageindex_worker.py"
    key = hashlib.sha256((expected + wheels.name + sha256(worker) + sha256(Path(__file__))).encode()).hexdigest()
    release = cache / f"pageindex-runtime-{key}.tar.gz"
    with tempfile.TemporaryDirectory(dir=cache) as temporary:
        stage = Path(temporary)
        subprocess.run(["tar", "-xzf", str(archive), "-C", str(stage)], check=True)
        python = stage / "python"
        collect_licenses(python, wheels, runtime / "licenses")
        if not release.is_file():
            site_packages = python / "lib" / "python3.12" / "site-packages"
            shutil.copytree(wheels, site_packages, dirs_exist_ok=True, ignore=shutil.ignore_patterns("__pycache__"))
            shutil.copyfile(worker, stage / "pageindex_worker.py")
            # 解包端只接受普通文件和目录，生成端展开 CPython 的内部链接。
            pending = stage / "runtime.tar.gz"
            with tarfile.open(pending, "w:gz", compresslevel=4, dereference=True) as package:
                for path in sorted(stage.iterdir()):
                    if path != pending:
                        package.add(path, arcname=path.name)
            pending.replace(release)
    shutil.copyfile(release, runtime / "pageindex.tar.gz")
    (runtime / "pageindex-version").write_text(sha256(release) + "\n", encoding="utf-8")
