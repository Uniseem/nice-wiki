"""打包 PageIndex（VectifyAI/PageIndex，MIT）运行时：独立 CPython、锁定依赖和 nice-wiki 调用脚本。"""

import hashlib
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile

from build_hermes import CPYTHON, PYTHON_BUILDS, RELEASE, sha256, verified

ROOT = Path(__file__).resolve().parent.parent
SOURCE = ROOT / "libs" / "platform" / "pageindex"
# 只用 Markdown 建树和 LiteLLM 的 OpenAI 兼容调用；这些目录是代理服务和管理界面，运行时不会导入。
PRUNE = ("bin", "litellm/proxy/_experimental", "litellm/proxy/scalar")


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
    cache = ROOT / ".local" / "hermes-build"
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
