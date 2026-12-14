#!/usr/bin/env python3
"""Aggregate registry/<plugin-id>.json shards into the root Marketplace index.json.

Usage:
  python3 scripts/build-index.py           # regenerate index.json (idempotent if unchanged)
  python3 scripts/build-index.py --check   # exit non-zero if index.json is out of sync
"""
import argparse
import datetime
import glob
import json
import os
import re
import sys

PLUGIN_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{1,62}[a-z0-9]$")
HEX64_RE = re.compile(r"^[0-9a-f]{64}$")
VALID_PLATFORMS = {"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64"}
INTERNAL_ONLY_KEYS = {"owners"}


def semver_key(v):
    v = (v or "").lstrip("v")
    main, _, pre = v.partition("-")
    parts = [int(x) if x.isdigit() else 0 for x in (main.split(".") + ["0", "0", "0"])[:3]]
    return (parts[0], parts[1], parts[2], 1 if not pre else 0, pre)


def load_and_validate_shards(registry_dir):
    paths = sorted(glob.glob(os.path.join(registry_dir, "*.json")))
    if not paths:
        sys.exit(f"error: no plugin shard files found in {registry_dir}/")

    plugins = []
    seen_ids = set()
    for path in paths:
        fname = os.path.basename(path)
        expected_id = fname[:-len(".json")]
        try:
            raw = json.load(open(path, encoding="utf-8"))
        except Exception as e:
            sys.exit(f"error: failed to parse {path}: {e}")

        if not isinstance(raw, dict):
            sys.exit(f"error: {path} must be a JSON object")
        pid = (raw.get("id") or "").strip()
        if pid != expected_id:
            sys.exit(f"error: {path} id {pid!r} must match filename {expected_id!r}")
        if not PLUGIN_ID_RE.match(pid):
            sys.exit(f"error: {path} invalid plugin id {pid!r}")
        if pid in seen_ids:
            sys.exit(f"error: duplicate plugin id {pid!r}")
        seen_ids.add(pid)

        for req in ("name", "publisher", "summary"):
            if not isinstance(raw.get(req), str) or not raw[req].strip():
                sys.exit(f"error: {path} missing required string field {req!r}")
        owners = raw.get("owners")
        if not isinstance(owners, list) or not owners or not all(isinstance(o, str) and o.strip() for o in owners):
            sys.exit(f"error: {path} must define non-empty 'owners' list of GitHub usernames")

        vers = raw.get("versions")
        if not isinstance(vers, list) or not vers:
            sys.exit(f"error: {path} must contain at least one version entry")

        seen_vers = set()
        cleaned_vers = []
        for v in vers:
            ver_str = (v.get("version") or "").strip()
            if not ver_str or ver_str in seen_vers:
                sys.exit(f"error: {path} missing or duplicate version {ver_str!r}")
            seen_vers.add(ver_str)
            arts = v.get("artifacts")
            if not isinstance(arts, dict) or not arts:
                sys.exit(f"error: {path} v{ver_str} missing artifacts map")
            for plat, art in arts.items():
                if plat not in VALID_PLATFORMS:
                    sys.exit(f"error: {path} v{ver_str} unsupported platform {plat!r}")
                url = (art.get("url") or "").strip()
                sha = (art.get("sha256") or "").strip()
                if not url.startswith("https://"):
                    sys.exit(f"error: {path} v{ver_str} {plat} artifact url must use https://")
                if not HEX64_RE.match(sha):
                    sys.exit(f"error: {path} v{ver_str} {plat} invalid sha256 {sha!r}")
            cleaned_vers.append(v)

        cleaned_vers.sort(key=lambda x: semver_key(x.get("version", "")), reverse=True)
        entry = {k: v for k, v in raw.items() if k not in INTERNAL_ONLY_KEYS}
        entry["versions"] = cleaned_vers
        entry["latest"] = cleaned_vers[0]["version"]
        plugins.append(entry)

    plugins.sort(key=lambda x: x["id"].lower())
    return plugins


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--registry-dir", default="registry")
    ap.add_argument("--out", default="index.json")
    ap.add_argument("--check", action="store_true", help="verify index.json matches registry/*.json")
    args = ap.parse_args()

    plugins = load_and_validate_shards(args.registry_dir)

    existing_plugins = None
    existing_generated_at = None
    if os.path.exists(args.out):
        try:
            cur = json.load(open(args.out, encoding="utf-8"))
            if cur.get("schemaVersion") == 1:
                existing_plugins = cur.get("plugins")
                existing_generated_at = cur.get("generatedAt")
        except Exception:
            existing_plugins = None

    if args.check:
        if existing_plugins != plugins:
            sys.exit(
                f"error: {args.out} is out of sync with {args.registry_dir}/*.json. "
                "Run `python3 scripts/build-index.py` (or let sync-index CI update it on merge)."
            )
        print(f"OK: {args.out} is in sync with {len(plugins)} plugin shard(s).")
        return

    now_iso = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    generated_at = existing_generated_at if (existing_plugins == plugins and existing_generated_at) else now_iso

    out_doc = {
        "schemaVersion": 1,
        "generatedAt": generated_at,
        "plugins": plugins,
    }
    with open(args.out, "w", encoding="utf-8") as f:
        json.dump(out_doc, f, indent=2, ensure_ascii=False)
        f.write("\n")
    print(f"Built {args.out} with {len(plugins)} plugin(s).")


if __name__ == "__main__":
    main()
