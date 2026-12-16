#!/usr/bin/env python3
"""Explicitly build a local Go development package. Never runs from the watcher."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

import plugin_ui


def copy_inputs(source, stage):
    recipe = source / "gode-plugin.test.json"
    if not recipe.exists():
        return
    if not recipe.is_file() or recipe.is_symlink() or recipe.stat().st_size > 1 << 20:
        raise ValueError("invalid replay file")
    tests = json.loads(recipe.read_text(encoding="utf-8"))
    shutil.copyfile(recipe, stage / recipe.name)
    seen = set()
    for case in tests["cases"]:
        name = case["sample"]
        if name in seen:
            continue
        seen.add(name)
        path = source / name
        if (not name or name.startswith(".") or "/" in name or "\\" in name or ":" in name
                or path.is_symlink() or not path.is_file() or path.stat().st_size > 64 << 20
                or (stage / name).exists()):
            raise ValueError("invalid package sample")
        shutil.copyfile(path, stage / name)


def build(source, output, debug):
    manifest = source / "gode-plugin.json"
    if manifest.is_symlink() or manifest.stat().st_size > 1 << 20:
        raise ValueError("invalid plugin manifest")
    mf = json.loads(manifest.read_text(encoding="utf-8"))
    goos, arch = subprocess.check_output(
        ["go", "env", "GOHOSTOS", "GOHOSTARCH"], cwd=source, text=True).split()
    entry = plugin_ui.build_entry(mf, goos + "-" + arch)
    dest = output.absolute()
    dest.parent.mkdir(exist_ok=True, parents=True)
    if dest.is_symlink() or dest.resolve() == source.resolve():
        raise ValueError("choose a separate development output directory")
    marker = ".gode-local-build"
    if dest.exists() and (not dest.is_dir() or not (dest / marker).is_file()
                          or (dest / marker).is_symlink()
                          or (dest / marker).read_text() != mf["id"]):
        raise ValueError("output must be absent or owned by this build tool for the same ID")
    with tempfile.TemporaryDirectory(dir=dest.parent, prefix=".gode-build-") as tmp:
        folder = Path(tmp) / "package"
        folder.mkdir()
        shutil.copyfile(manifest, folder / manifest.name)
        (folder / marker).write_text(mf["id"])
        plugin_ui.stage(source, folder)
        copy_inputs(source, folder)
        exe = folder / entry
        exe.parent.mkdir(exist_ok=True, parents=True)
        if exe.exists():
            raise ValueError("entry collides with package data")
        flags = ["-gcflags=all=-N -l"] if debug else ["-trimpath"]
        package = "./cmd" if (source / "cmd/main.go").is_file() else "."
        subprocess.run(["go", "build", "-buildvcs=false", *flags, "-o", str(exe), package],
                       cwd=source, env=dict(os.environ, GOOS=goos, GOARCH=arch, CGO_ENABLED="0"), check=True)
        # Publish only a complete tree. Preserve user-added files in the old
        # output by refusing to replace any files outside the build inventory.
        inventory = ".gode-local-inventory"
        names = sorted(p.relative_to(folder).as_posix() for p in folder.rglob("*") if p.is_file())
        (folder / inventory).write_text(json.dumps(names))
        old = Path(tmp) / "old"
        if dest.exists():
            recorded = dest / inventory
            if not recorded.is_file() or recorded.is_symlink():
                raise ValueError("unrecognized prior build inventory")
            known = set(json.loads(recorded.read_text())) | {inventory}
            if any(p.is_symlink() or (p.is_file() and p.relative_to(dest).as_posix() not in known)
                   for p in dest.rglob("*")):
                raise ValueError("output contains extra files, choose a fresh build directory")
            dest.rename(old)
        try:
            folder.rename(dest)
        except BaseException:
            if old.exists():
                old.rename(dest)
            raise
    print("Built", mf["id"], goos + "-" + arch, "debug" if debug else "development", dest)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--debug", action="store_true", help="keep Go symbols and disable inlining for Delve")
    args = parser.parse_args()
    build(args.source.resolve(), args.output, args.debug)
