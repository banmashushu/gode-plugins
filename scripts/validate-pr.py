#!/usr/bin/env python3
"""Pull Request security, schema, ownership, and supply-chain validator for banmashushu/gode-plugins.

Validates:
  1. PRs must not hand-edit index.json (auto-generated from registry/*.json on merge).
  2. Plugin ID format, reserved `gode.*` official namespace, and existing plugin `owners` protection.
  3. Live HTTPS download, exact SHA-256 checksum, safe archive inspection (no traversal/symlinks/zip bombs),
     binary entry existence, and exact manifest permission parity for every new/modified release artifact.
  4. Hosted source plugin layout checks under `plugins/<id>/`.
  5. Writes a Markdown review summary (permissions diff + artifact table) for maintainer review.
"""
import argparse
import hashlib
import io
import ipaddress
import json
import os
import posixpath
import re
import subprocess
import sys
import tarfile
import urllib.parse
import urllib.request
import zipfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import plugin_ui

PLUGIN_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{1,62}[a-z0-9]$")
SEMVER_RE = re.compile(r"^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$")
HEX64_RE = re.compile(r"^[0-9a-f]{64}$")
VALID_PLATFORMS = {"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64", "windows-amd64"}
MAX_ARCHIVE_BYTES = 50 * 1024 * 1024        # 50 MiB compressed download limit
MAX_UNCOMPRESSED_BYTES = 256 * 1024 * 1024  # 256 MiB decompressed cap (matches Gode installer.go)
SENSITIVE_PERMS = {"secrets:read-write", "workspace:write", "workflow:run", "mcp:register"}


def git_changed_files(base_ref):
    out = subprocess.check_output(
        ["git", "diff", "--name-status", f"{base_ref}...HEAD"],
        text=True,
    )
    changed = []
    for line in out.splitlines():
        if not line.strip():
            continue
        parts = line.split("\t")
        status = parts[0]
        path = parts[-1]
        changed.append((status, path))
    return changed


def git_show_json(base_ref, path):
    res = subprocess.run(
        ["git", "show", f"{base_ref}:{path}"],
        capture_output=True,
        text=True,
    )
    if res.returncode != 0:
        return None
    return json.loads(res.stdout)


def check_safe_https_url(raw_url, label):
    u = urllib.parse.urlparse((raw_url or "").strip())
    if u.scheme != "https" or not u.hostname:
        raise ValueError(f"{label}: URL must use https:// with a valid hostname ({raw_url!r})")
    host = u.hostname.lower()
    if host in ("localhost", "127.0.0.1", "::1") or host.endswith(".local") or host.endswith(".internal"):
        raise ValueError(f"{label}: private/local host not allowed ({raw_url!r})")
    try:
        ip = ipaddress.ip_address(host)
        if ip.is_private or ip.is_loopback or ip.is_link_local or ip.is_reserved:
            raise ValueError(f"{label}: non-public IP not allowed ({raw_url!r})")
    except ValueError as e:
        if "not allowed" in str(e):
            raise


def download_bounded(url, max_bytes):
    req = urllib.request.Request(url, headers={"User-Agent": "gode-plugins-pr-validator/1.0"})
    with urllib.request.urlopen(req, timeout=60) as resp:
        if resp.status < 200 or resp.status >= 300:
            raise ValueError(f"HTTP {resp.status} fetching {url}")
        buf = bytearray()
        while True:
            chunk = resp.read(64 * 1024)
            if not chunk:
                break
            buf.extend(chunk)
            if len(buf) > max_bytes:
                raise ValueError(f"archive exceeds {max_bytes // (1024 * 1024)} MiB limit: {url}")
        return bytes(buf)


def normalize_member_path(name):
    if "\\" in name:
        raise ValueError(f"archive contains backslash path: {name!r}")
    if name.startswith("/"):
        raise ValueError(f"archive contains absolute path: {name!r}")
    cleaned = posixpath.normpath(name)
    if cleaned == ".":
        return ""
    if cleaned == ".." or cleaned.startswith("../"):
        raise ValueError(f"archive contains path traversal: {name!r}")
    return cleaned


def inspect_archive_and_read_manifest(data, archive_url, platform):
    files = {}
    total_uncompressed = 0

    if archive_url.lower().endswith(".zip"):
        with zipfile.ZipFile(io.BytesIO(data)) as zf:
            for info in zf.infolist():
                # Reject Unix symlinks in zip (mode 0120000)
                mode = (info.external_attr >> 16) & 0o170000
                if mode == 0o120000:
                    raise ValueError(f"zip contains symlink entry: {info.filename!r}")
                rel = normalize_member_path(info.filename)
                if not rel or info.is_dir():
                    continue
                total_uncompressed += info.file_size
                if total_uncompressed > MAX_UNCOMPRESSED_BYTES:
                    raise ValueError("zip exceeds 256 MiB decompressed size limit")
                files[rel] = None
                if rel == "gode-plugin.json":
                    files[rel] = zf.read(info)
    else:
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tf:
            for m in tf.getmembers():
                if m.issym() or m.islnk() or m.isdev() or m.isfifo():
                    raise ValueError(f"tar.gz contains forbidden special/link entry: {m.name!r}")
                rel = normalize_member_path(m.name)
                if not rel or m.isdir():
                    continue
                if not m.isfile():
                    raise ValueError(f"tar.gz contains non-regular file: {m.name!r}")
                total_uncompressed += m.size
                if total_uncompressed > MAX_UNCOMPRESSED_BYTES:
                    raise ValueError("tar.gz exceeds 256 MiB decompressed size limit")
                files[rel] = None
                if rel == "gode-plugin.json":
                    fobj = tf.extractfile(m)
                    files[rel] = fobj.read() if fobj else None

    raw_mf = files.get("gode-plugin.json")
    if not raw_mf:
        raise ValueError(f"{platform} archive missing root gode-plugin.json")
    try:
        mf = json.loads(raw_mf.decode("utf-8"))
    except Exception as e:
        raise ValueError(f"{platform} archive has invalid gode-plugin.json: {e}")

    rt = mf.get("runtime") or {}
    if rt.get("kind", "stdio-rpc") == "stdio-rpc":
        entries = rt.get("entry") or {}
        entry_rel = (entries.get(platform) or entries.get("any") or "").strip()
        if not entry_rel:
            raise ValueError(f"{platform} archive manifest missing runtime.entry[{platform!r}]")
        norm_entry = normalize_member_path(entry_rel)
        if norm_entry not in files:
            raise ValueError(f"{platform} archive missing declared binary {norm_entry!r}")

    for asset in plugin_ui.resources(mf):
        if asset not in files:
            raise ValueError(f"{platform} archive missing UI resource {asset}")
    return mf


def validate_registry_shard(path, base_ref, pr_author, repo_owner, verify_downloads, summary_lines):
    fname = os.path.basename(path)
    if not fname.endswith(".json"):
        raise ValueError(f"{path}: files under registry/ must end with .json")
    expected_id = fname[:-len(".json")]
    if not PLUGIN_ID_RE.match(expected_id):
        raise ValueError(f"{path}: invalid plugin ID {expected_id!r}")

    is_maintainer = pr_author.lower() == repo_owner.lower()
    if expected_id.startswith("gode.") and not is_maintainer:
        raise ValueError(
            f"{path}: plugin ID prefix 'gode.' is reserved for official plugins. "
            f"Please use '<your-github-username>.<plugin-name>' (e.g. '{pr_author.lower()}.myplugin')."
        )
    if "." not in expected_id and not is_maintainer:
        raise ValueError(
            f"{path}: community plugin IDs must include a namespace prefix, "
            f"e.g. '{pr_author.lower()}.{expected_id}'."
        )

    shard = json.load(open(path, encoding="utf-8"))
    if shard.get("id") != expected_id:
        raise ValueError(f"{path}: JSON id {shard.get('id')!r} must match filename {expected_id!r}")
    for req in ("name", "publisher", "summary"):
        if not isinstance(shard.get(req), str) or not shard[req].strip():
            raise ValueError(f"{path}: missing required field {req!r}")

    owners = shard.get("owners")
    if not isinstance(owners, list) or not owners or not all(isinstance(o, str) and o.strip() for o in owners):
        raise ValueError(f"{path}: must specify non-empty 'owners' list of GitHub usernames")
    owners_lower = {o.strip().lower() for o in owners}

    base_shard = git_show_json(base_ref, path)
    if base_shard is not None:
        base_owners = {o.strip().lower() for o in (base_shard.get("owners") or []) if isinstance(o, str)}
        if not is_maintainer and pr_author.lower() not in base_owners:
            raise ValueError(
                f"{path}: @{pr_author} is not listed in existing owners ({sorted(base_owners)}). "
                "Only existing plugin owners or repo maintainers may update this plugin."
            )
    else:
        if not is_maintainer and pr_author.lower() not in owners_lower:
            raise ValueError(f"{path}: PR author @{pr_author} must be included in 'owners'")

    readme_url = (shard.get("readmeUrl") or "").strip()
    if readme_url:
        check_safe_https_url(readme_url, f"{expected_id} readmeUrl")
        if verify_downloads:
            _ = download_bounded(readme_url, 2 * 1024 * 1024)

    vers = shard.get("versions") or []
    if not isinstance(vers, list) or not vers:
        raise ValueError(f"{path}: must contain at least one version")

    base_vers_map = {}
    if base_shard is not None:
        for bv in (base_shard.get("versions") or []):
            base_vers_map[bv.get("version")] = bv

    seen_vers = set()
    summary_lines.append(f"### Plugin `{expected_id}` ({shard['name']})")
    summary_lines.append(f"- **Publisher**: `{shard['publisher']}` | **Owners**: {', '.join('`@'+o+'`' for o in owners)}")

    for v in vers:
        ver_str = (v.get("version") or "").strip()
        if not SEMVER_RE.match(ver_str):
            raise ValueError(f"{path}: invalid semver version {ver_str!r}")
        if ver_str in seen_vers:
            raise ValueError(f"{path}: duplicate version {ver_str!r}")
        seen_vers.add(ver_str)

        arts = v.get("artifacts") or {}
        if not isinstance(arts, dict) or not arts:
            raise ValueError(f"{path} v{ver_str}: missing artifacts")
        for plat, art in arts.items():
            if plat not in VALID_PLATFORMS:
                raise ValueError(f"{path} v{ver_str}: unsupported platform {plat!r}")
            check_safe_https_url(art.get("url"), f"{expected_id} v{ver_str} {plat}")
            sha = (art.get("sha256") or "").strip()
            if not HEX64_RE.match(sha):
                raise ValueError(f"{path} v{ver_str} {plat}: invalid sha256 {sha!r}")

        is_changed_ver = base_vers_map.get(ver_str) != v
        if not is_changed_ver:
            continue

        # Compute permission diff against previous latest version (if any)
        prev_perms = set()
        if base_shard and base_shard.get("versions"):
            prev_perms = set(base_shard["versions"][0].get("permissions") or [])
        cur_perms = list(v.get("permissions") or [])
        added_perms = sorted(set(cur_perms) - prev_perms)

        summary_lines.append(f"\n#### Version `v{ver_str}`")
        if cur_perms:
            perm_tags = []
            for p in cur_perms:
                flag = " ⚠️" if (p in SENSITIVE_PERMS or p.startswith("network:")) else ""
                new_mark = " **(NEW)**" if p in added_perms else ""
                perm_tags.append(f"`{p}`{flag}{new_mark}")
            summary_lines.append("- **Permissions**: " + ", ".join(perm_tags))
        else:
            summary_lines.append("- **Permissions**: _(none)_")

        if verify_downloads:
            summary_lines.append("\n| Platform | Size | SHA-256 & Manifest Parity |")
            summary_lines.append("| :--- | ---: | :--- |")
            for plat, art in sorted(arts.items()):
                url = art["url"].strip()
                want_sha = art["sha256"].strip()
                want_size = art.get("size", 0)
                data = download_bounded(url, MAX_ARCHIVE_BYTES)
                got_sha = hashlib.sha256(data).hexdigest()
                if got_sha != want_sha:
                    raise ValueError(
                        f"{expected_id} v{ver_str} {plat}: SHA-256 mismatch! "
                        f"declared={want_sha}, actual={got_sha}"
                    )
                if want_size and int(want_size) != len(data):
                    raise ValueError(
                        f"{expected_id} v{ver_str} {plat}: size mismatch! "
                        f"declared={want_size}, actual={len(data)}"
                    )
                mf = inspect_archive_and_read_manifest(data, url, plat)
                if "capabilityProfile" in v and v["capabilityProfile"] != plugin_ui.capability_profile(mf):
                    raise ValueError(f"{expected_id} v{ver_str} {plat}: capability profile mismatch")
                if mf.get("id") != expected_id:
                    raise ValueError(f"{expected_id} v{ver_str} {plat}: archive manifest id={mf.get('id')!r} != {expected_id!r}")
                if mf.get("version") != ver_str:
                    raise ValueError(f"{expected_id} v{ver_str} {plat}: archive manifest version={mf.get('version')!r} != {ver_str!r}")
                mf_perms = sorted(mf.get("permissions") or [])
                reg_perms = sorted(cur_perms)
                if mf_perms != reg_perms:
                    raise ValueError(
                        f"{expected_id} v{ver_str} {plat}: permission mismatch between registry shard and archive manifest!\n"
                        f"  registry: {reg_perms}\n  archive : {mf_perms}"
                    )
                mb = len(data) / (1024 * 1024)
                summary_lines.append(f"| `{plat}` | {mb:.2f} MiB | ✅ Verified (`{got_sha[:12]}…`) |")


def validate_source_plugin_dir(plugin_dir, pr_author, repo_owner, summary_lines):
    folder = os.path.basename(plugin_dir.rstrip("/"))
    if not PLUGIN_ID_RE.match(folder):
        raise ValueError(f"{plugin_dir}: invalid plugin directory name {folder!r}")
    is_maintainer = pr_author.lower() == repo_owner.lower()
    if folder.startswith("gode.") and not is_maintainer:
        raise ValueError(f"{plugin_dir}: 'gode.*' namespace is reserved for official plugins")

    mf_path = os.path.join(plugin_dir, "gode-plugin.json")
    if not os.path.exists(mf_path):
        raise ValueError(f"{plugin_dir}: missing gode-plugin.json")
    if not os.path.exists(os.path.join(plugin_dir, "README.md")):
        raise ValueError(f"{plugin_dir}: missing README.md")
    mf = json.load(open(mf_path, encoding="utf-8"))
    plugin_ui.stage(Path(plugin_dir))
    if mf.get("id") != folder:
        raise ValueError(f"{mf_path}: manifest id {mf.get('id')!r} must match directory {folder!r}")
    if not SEMVER_RE.match((mf.get("version") or "").strip()):
        raise ValueError(f"{mf_path}: invalid semver version {mf.get('version')!r}")

    perms = mf.get("permissions") or []
    summary_lines.append(f"### Hosted Source Plugin `{folder}` (`v{mf['version']}`)")
    summary_lines.append("- **Permissions**: " + (", ".join(f"`{p}`" for p in perms) if perms else "_(none)_"))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base-ref", required=True)
    ap.add_argument("--pr-author", required=True)
    ap.add_argument("--repo-owner", default="banmashushu")
    ap.add_argument("--verify-downloads", action="store_true")
    ap.add_argument("--summary-file", default="")
    ap.add_argument("--changed-plugins-out", default="")
    args = ap.parse_args()

    changed = git_changed_files(args.base_ref)
    if not changed:
        print("No changed files detected.")
        return

    is_maintainer = args.pr_author.lower() == args.repo_owner.lower()
    summary_lines = ["## Gode Plugin Marketplace PR Review Summary\n"]
    errors = []
    changed_shards = []
    changed_plugin_dirs = set()

    for status, path in changed:
        if path == "index.json":
            errors.append(
                "Do not edit `index.json` directly in a PR — edit `registry/<plugin-id>.json` instead; "
                "`index.json` is automatically regenerated when merged to `main`."
            )
            continue
        if path.startswith("registry/"):
            if status.startswith("D"):
                if not is_maintainer:
                    errors.append(f"Only repo maintainers may remove {path}.")
            else:
                changed_shards.append(path)
        elif path.startswith("plugins/"):
            parts = path.split("/")
            if len(parts) >= 2:
                pdir = f"plugins/{parts[1]}"
                if os.path.isdir(pdir):
                    changed_plugin_dirs.add(pdir)

    for shard_path in sorted(set(changed_shards)):
        try:
            validate_registry_shard(
                shard_path,
                args.base_ref,
                args.pr_author,
                args.repo_owner,
                args.verify_downloads,
                summary_lines,
            )
        except Exception as e:
            errors.append(str(e))

    for pdir in sorted(changed_plugin_dirs):
        try:
            validate_source_plugin_dir(pdir, args.pr_author, args.repo_owner, summary_lines)
        except Exception as e:
            errors.append(str(e))

    if args.changed_plugins_out:
        with open(args.changed_plugins_out, "w", encoding="utf-8") as f:
            for d in sorted(changed_plugin_dirs):
                f.write(d + "\n")

    if errors:
        summary_lines.append("\n### ❌ Validation Errors")
        for err in errors:
            summary_lines.append(f"- {err}")
    else:
        summary_lines.append("\n### ✅ All Automated Checks Passed")

    summary_md = "\n".join(summary_lines) + "\n"
    if args.summary_file:
        with open(args.summary_file, "a", encoding="utf-8") as f:
            f.write(summary_md)
    print(summary_md)

    if errors:
        sys.exit(1)


if __name__ == "__main__":
    main()
