"""打包 Hermes 原生运行时和 Wiki 维护适配器。"""

import hashlib
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
HERMES_COMMIT = "f97608f178d1ffeca59860195ab7da295f7c8e5f"
HERMES_ARCHIVE_HASH = "babbdb9706ad1c96708d75914afb45d809cd4b73dec1ceae233a6814f5ed97e3"
CPYTHON = "3.12.16"
RELEASE = "20261208"
PYTHON_BUILDS = {
    ("darwin", "arm64"): ("aarch64-apple-darwin", "141b69743c3d14686cce46e5264152f8f906ae31d41b2d8e2987542606ce24c9"),
    ("darwin", "amd64"): ("x86_64-apple-darwin", "238b575ca849fbe0e74be01a52a52ea3585b807712063bea10a3190b77d90bc2"),
    ("linux", "arm64"): ("aarch64-unknown-linux-gnu", "ea457787dd6b1e2eb9eb942b7a81a61a2e55c69b61cc0e7f66a36402235ba720"),
    ("linux", "amd64"): ("x86_64-unknown-linux-gnu", "540c6895268822c90e4e285ce22badfce6846c3b36cf8aef62be97cd081a6b0b"),
}
PACKAGES = {
    "agent", "tools", "hermes_cli", "gateway", "tui_gateway", "cron", "acp_adapter",
    "plugins", "providers", "hermes_platform", "persistence", "terminal_backends",
    "optional-skills", "assets", "images", "skills",
}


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


def upstream_source(cache):
    archive = verified(cache, "archive.tar.gz",
                       f"https://codeload.github.com/NousResearch/hermes-agent/tar.gz/{HERMES_COMMIT}", HERMES_ARCHIVE_HASH)
    source = cache / "upstream"
    if not (source / "uv.lock").is_file():
        with tempfile.TemporaryDirectory(dir=cache) as temporary:
            unpacked = Path(temporary) / "source"
            unpacked.mkdir()
            subprocess.run(["tar", "-xzf", str(archive), "-C", str(unpacked), "--strip-components=1"], check=True)
            unpacked.replace(source)
    return source


def dependencies(cache, source, target, python_platform):
    uv = cache / "build-tools" / "bin" / "uv"
    if not uv.is_file():
        subprocess.run([sys.executable, "-m", "pip", "install", "--disable-pip-version-check", "--target",
                        str(uv.parent.parent), "uv==0.9.30"], check=True)
    # 维护进程无需网页抓取组件，后者还会引入 GPL 图像插件。
    excluded = {"firecrawl-anydoc", "pillow-heif"}
    fingerprint = hashlib.sha256((sha256(source / "uv.lock") + ",".join(sorted(excluded))).encode()).hexdigest()
    target_dir = cache / ("deps-" + "-".join(target) + "-" + fingerprint[:12])
    if target_dir.is_dir():
        return target_dir
    with tempfile.TemporaryDirectory(dir=cache) as temporary:
        staging = Path(temporary)
        requirement = staging / "requirements.txt"
        locked = subprocess.check_output(
            [str(uv), "export", "--project", str(source), "--frozen", "--no-dev", "--no-emit-project",
             "--format", "requirements-txt"], text=True,
        )
        keep = True
        with requirement.open("w") as output:
            for line in locked.splitlines(keepends=True):
                if line and not line[0].isspace() and not line.startswith("#"):
                    keep = line.split("==", 1)[0] not in excluded
                if keep:
                    output.write(line)
        wheels = staging / "packages"
        subprocess.run([str(uv), "pip", "install", "--target", str(wheels), "--python-version", "3.12",
                        "--python-platform", python_platform, "--require-hashes", "--no-deps", "--only-binary", ":all:",
                        "-r", str(requirement)], check=True)
        wheels.replace(target_dir)
    return target_dir


def collect_licenses(source, python, wheels, output):
    shutil.copyfile(source / "LICENSE", output / "Hermes-Agent-LICENSE.txt")
    for path in (python / "licenses").glob("*.txt"):
        shutil.copyfile(path, output / ("hermes-python-" + path.name))
    for distribution in wheels.glob("*.dist-info"):
        for path in distribution.rglob("*"):
            if path.is_file() and ("license" in path.name.lower() or "notice" in path.name.lower()
                                   or "copying" in path.name.lower()):
                shutil.copyfile(path, output / ("hermes-" + distribution.stem + "-" + path.name))


def embed_hermes(runtime, target):
    cache = ROOT / ".local" / "hermes-build"
    cache.mkdir(parents=True, exist_ok=True)
    platform, expected = PYTHON_BUILDS[target]
    filename = f"cpython-{CPYTHON}+{RELEASE}-{platform}-install_only_stripped.tar.gz"
    archive = verified(cache, filename,
                       f"https://github.com/astral-sh/python-build-standalone/releases/download/{RELEASE}/{filename}", expected)
    source = upstream_source(cache)
    wheels = dependencies(cache, source, target, platform)
    worker = ROOT / "libs/platform/maintenance/worker/wiki_worker.py"
    key = hashlib.sha256((expected + HERMES_ARCHIVE_HASH + wheels.name + sha256(worker)
                          + sha256(Path(__file__))).encode()).hexdigest()
    release = cache / f"runtime-{key}.tar.gz"
    with tempfile.TemporaryDirectory(dir=cache) as temporary:
        stage = Path(temporary)
        subprocess.run(["tar", "-xzf", str(archive), "-C", str(stage)], check=True)
        python = stage / "python"
        site_packages = python / "lib" / "python3.12" / "site-packages"
        shutil.copytree(wheels, site_packages, dirs_exist_ok=True, ignore=shutil.ignore_patterns("__pycache__", "bin"))
        collect_licenses(source, python, wheels, runtime / "licenses")
        if not release.is_file():
            upstream = stage / "upstream"
            upstream.mkdir()
            for path in sorted(source.iterdir()):
                if path.is_file() and (path.suffix == ".py" or path.name == "pyproject.toml"):
                    shutil.copyfile(path, upstream / path.name)
                elif path.is_dir() and (path.name in PACKAGES or (path / "__init__.py").is_file()):
                    shutil.copytree(path, upstream / path.name,
                                    ignore=shutil.ignore_patterns("__pycache__", "tests", ".git"))
            shutil.copyfile(worker, stage / "wiki_worker.py")
            # 解包端只接受普通文件和目录，生成端展开 CPython 的内部链接。
            pending = stage / "runtime.tar.gz"
            with tarfile.open(pending, "w:gz", compresslevel=4, dereference=True) as package:
                for path in sorted(stage.iterdir()):
                    if path != pending:
                        package.add(path, arcname=path.name)
            pending.replace(release)
    shutil.copyfile(release, runtime / "hermes.tar.gz")
    (runtime / "hermes-version").write_text(sha256(release) + "\n", encoding="utf-8")
