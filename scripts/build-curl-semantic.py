#!/usr/bin/env python3
"""Assemble verified inputs for the existing semantic package stager."""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import sys
import urllib.request
import zipfile

SOURCE = Path(__file__).resolve().parents[1]
TARGET = "x86_64-unknown-linux-gnu"
MODEL_URL = (
    "https://huggingface.co/Qdrant/bge-small-en-v1.5-onnx-Q/resolve/"
    "aa8f8b060edb00e03bfdd08813a2949946c8ba55/"
)
MODEL = {
    "model_optimized.onnx": "51f1bd0addd6e859e42c2c8021a5e5461385bb676a649f4b269aa445449f2431",
    "tokenizer.json": "d241a60d5e8f04cc1b2b3e9ef7a4921b27bf526d9f6050ab90f9267a1f9e5c66",
    "tokenizer_config.json": "0b29c7bfc889e53b36d9dd3e686dd4300f6525110eaa98c76a5dafceb2029f53",
    "special_tokens_map.json": "5d5b662e421ea9fac075174bb0688ee0d9431699900b90662acd44b2a350503a",
    "config.json": "13582bcf2effc85b7bf3d3f5532e686bc1c9ce86bb009d10f0ec33cbe92299dd",
}
WHEELS = {
    "onnxruntime": (
        "https://files.pythonhosted.org/packages/96/eb/e6968f5e41aac3125f2ff5708855f09cb0b70d85ed3115b625b0b58305ba/"
        "onnxruntime-1.29.0-cp312-cp312-manylinux_2_28_x86_64.whl",
        "2b80d8c7ec2cc7438e4da3760b88c24568cba72c9ace96d668800a6c79419acb",
        {"ort": ("onnxruntime/capi/libonnxruntime.so.1.29.0",
                 "8902e52a04bf6bf26f1613746811d6194f9c97ce7a6a7a28452b48522d3bd8d0")},
    ),
    "numpy": (
        "https://files.pythonhosted.org/packages/0a/0d/0e3ecece05b7a7e87ab9fb587855548da437a061326fff64a223b6dcb78a/"
        "numpy-2.4.4-cp312-cp312-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl",
        "81f4a14bee47aec54f883e0cad2d73986640c1590eb9bfaaba7ad17394481e6e",
        {
            "openblas": ("numpy.libs/libscipy_openblas64_-32a4b2a6.so",
                         "05c9f9eb89ee68a4b9d673184fa91c99587e736392c0c2d49180a8aa5303d080"),
            "gfortran": ("numpy.libs/libgfortran-040039e1-0352e75f.so.5.0.0",
                         "c6090048eccc763522c12ef016f81da6b627cb3a044f55cf0479a839c41c0980"),
            "quadmath": ("numpy.libs/libquadmath-96973f99-934c22de.so.0.0.0",
                         "6ed5137f412781ad7863439fb543613f620b43c32b63292a0029246162f5bbc6"),
        },
    ),
}
STAGER_FILES = (
    "scripts/semantic_package.py",
    "scripts/semantic_qualify.py",
    "scripts/semantic_fixture_cases.py",
    "scripts/semantic_acceptance_isolation.py",
    "scripts/compare_semantic_workers.py",
    "core/testdata/retrieval-quality.json",
)


def verify(path, expected):
    with path.open("rb") as data:
        actual = hashlib.file_digest(data, "sha256").hexdigest()
    if actual != expected:
        raise ValueError("SHA-256 mismatch for " + path.name)


def download(url, path, sha256=None):
    with urllib.request.urlopen(url, timeout=60) as response, path.open("xb") as output:
        shutil.copyfileobj(response, output)
    if sha256 is not None:
        verify(path, sha256)


def copy_release_file(relative, bundle):
    dest = bundle / relative
    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(SOURCE / relative, dest)


def copy_wheel_notices(wheel, license_dir):
    noticed = False
    for name in wheel.namelist():
        path = PurePosixPath(name)
        if name.endswith("/") or path.is_absolute() or ".." in path.parts:
            continue
        if "licenses" in path.parts or path.name.upper().startswith(("LICENSE", "NOTICE", "THIRDPARTYNOTICE")):
            dest = license_dir / path
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(wheel.read(name))
            noticed = True
    if not noticed:
        raise ValueError(f"no notices in {license_dir.name} wheel")


def copy_cargo_notices(metadata, license_dir):
    for package in metadata["packages"]:
        if package["source"] is None:
            continue
        root = Path(package["manifest_path"]).parent
        dest = license_dir / f'{package["name"]}-{package["version"]}'
        dest.mkdir()
        (dest / "metadata.json").write_text(json.dumps({
            key: package[key] for key in ("name", "version", "license", "license_file", "source", "repository")
        }) + "\n", encoding="utf-8")
        notices = {path for path in root.iterdir() if path.is_file()
                   and path.name.upper().startswith(("COPYING", "LICENSE", "NOTICE", "UNLICENSE"))}
        if package["license_file"]:
            notices.add(root / package["license_file"])
        for path in sorted(notices):
            shutil.copyfile(path, dest / path.name)


def assemble(bundle):
    bundle.mkdir(mode=0o700)
    for relative in ("model", "native", "licenses", "licenses/cargo"):
        (bundle / relative).mkdir()
    for relative in STAGER_FILES:
        copy_release_file(relative, bundle)

    env = {key: os.environ[key] for key in ("HOME", "PATH", "CARGO_HOME", "RUSTUP_HOME") if key in os.environ}
    manifest = str(SOURCE / "rust/semantic-backend/Cargo.toml")
    subprocess.run(["cargo", "fetch", "--locked", "--manifest-path", manifest, "--target", TARGET],
                   check=True, env=env)
    metadata = json.loads(subprocess.check_output([
        "cargo", "metadata", "--locked", "--offline", "--manifest-path", manifest,
        "--format-version", "1", "--filter-platform", TARGET,
    ], env=env))
    copy_cargo_notices(metadata, bundle / "licenses/cargo")
    build = bundle / "build"
    try:
        subprocess.run([sys.executable, "-I", "-B", str(SOURCE / "scripts/semantic_package.py"),
                        "build", "--source-root", str(SOURCE), "--output", str(build)],
                       check=True, env=env)
    except subprocess.CalledProcessError:
        stderr = build / "cargo.stderr"
        if stderr.exists():
            print(stderr.read_text(encoding="utf-8", errors="replace")[-4000:], file=sys.stderr)
        raise
    receipt = json.loads((build / "build.json").read_text(encoding="utf-8"))
    for relative in receipt["source_inputs"]:
        copy_release_file(relative, bundle)
    shutil.rmtree(build / "target")

    provenance = {}
    for name, sha256 in MODEL.items():
        url = MODEL_URL + name
        download(url, bundle / "model" / name, sha256)
        provenance[name] = {"source": url, "sha256": sha256}
    # The pinned model card records the model's MIT license and upstream.
    download(MODEL_URL + "README.md", bundle / "licenses/Qdrant-bge-small-model-card.md",
             "01e220eed6921254f7e086bb3506d1c03f019f5f747bb9ac2f6ec5ce541edc12")

    download(
        "https://raw.githubusercontent.com/FlagOpen/FlagEmbedding/"
        "897baa67c0ffddbfccf4e6776ff55310d67809d4/LICENSE",
        bundle / "licenses/FlagEmbedding-LICENSE",
        "587a673933425dbc36ec61268d3b954051b2d3ef3c9b322ede357976055ffdd5",
    )

    for package, (url, sha256, members) in WHEELS.items():
        path = bundle / (package + ".whl")
        download(url, path, sha256)
        with zipfile.ZipFile(path) as wheel:
            for role, (member, member_hash) in members.items():
                library = bundle / "native" / role
                library.write_bytes(wheel.read(member))
                verify(library, member_hash)
                provenance[role] = {"source": f"{url}#{member}", "sha256": member_hash}
            copy_wheel_notices(wheel, bundle / "licenses" / package)
        path.unlink()

    (bundle / "provenance.json").write_text(json.dumps(provenance, indent=2, sort_keys=True) + "\n",
                                          encoding="utf-8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("payload_directory", type=Path)
    args = parser.parse_args()
    try:
        assemble(args.payload_directory.resolve())
    except (OSError, ValueError, subprocess.CalledProcessError, zipfile.BadZipFile) as error:
        sys.exit(f"could not assemble release semantic inputs: {error}")
