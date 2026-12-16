"""Collect the exact offline assets of a plugin. No recursive folder copies."""

import json
from pathlib import Path, PurePosixPath
import re
import sys

ENTRY = re.compile(r"ui/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+\.html")
ASSET = re.compile(r"ui/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+(?:[.][A-Za-z0-9_-]+)*[.](?:css|js|mjs|json|png|jpe?g|webp|gif|woff2)")


def build_entry(manifest, platform):
    """Validate every name used for a build output before creating files."""
    if (not re.fullmatch(r"[a-z0-9][a-z0-9._-]{1,63}", manifest["id"])
            or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}", manifest["version"])):
        raise ValueError("invalid package ID or version")
    runtime = manifest["runtime"]
    if runtime.get("kind") != "stdio-rpc":
        raise ValueError("expected a process plugin")
    entries = runtime["entry"]
    value = entries.get(platform, entries.get("any", ""))
    rel = PurePosixPath(value)
    if (not rel.parts or rel.is_absolute() or ".." in rel.parts or str(rel) != value
            or value != value.strip() or not value.isprintable()
            or "\\" in value or ":" in value or rel.parts[0].lower() == "ui"
            or value.startswith(".") or value.lower() in ("gode-plugin.json", "gode-plugin.test.json", "readme.md")):
        raise ValueError("invalid runtime entry for " + platform)
    return value


def capability_profile(manifest):
    """Mirror Manifest.CapabilityProfile and preserve renderer preference."""
    spec = manifest.get("contributes") or {}
    entries = []
    for kind in ("editor", "panel"):
        for item in spec.get(kind + "s") or []:
            options = []
            for renderer in item["renderers"]:
                caps = {"surface/1", kind + "/1", "ui." + renderer["kind"] + "/1"}
                caps.update(renderer.get("requires") or [])
                options.append(sorted(caps))
            entries.append({"point": kind, "id": item["id"], "alternatives": options})
    if not entries:
        return None
    result = {"providers": entries}
    bound = {item["command"] for kind in ("menus", "keybindings") for item in spec.get(kind) or []}
    independent = any(cmd.get("id") and cmd["id"] not in bound for cmd in spec.get("commands") or [])
    if independent or any(spec.get(k) for k in ("sidebarViews", "statusBar", "urlHosts", "settingsActions")):
        result["legacy"] = True
    return result


def resources(manifest):
    spec = manifest.get("contributes") or {}
    names = set()
    for provider in (spec.get("editors") or []) + (spec.get("panels") or []):
        for r in provider.get("renderers", []):
            if r.get("kind") != "webview":
                continue
            if "ui:webview" not in manifest.get("permissions", []):
                raise ValueError("webview renderer requires ui:webview")
            entry = r.get("entry", "")
            if not ENTRY.fullmatch(entry) or len(entry) > 256:
                raise ValueError("invalid webview entry")
            names.add(entry)
            seen = set()
            for name in r.get("resources", []):
                if not ASSET.fullmatch(name) or len(name) > 256 or name.lower() in seen:
                    raise ValueError(f"invalid or duplicate UI resource {name!r}")
                seen.add(name.lower())
                names.add(name)
    if len(names) > 128 or len({name.lower() for name in names}) != len(names):
        raise ValueError("ambiguous or excessive webview resources")
    return names


def stage(source, destination=None):
    manifest = json.loads((source / "gode-plugin.json").read_text(encoding="utf-8"))
    remaining = 16 << 20
    assets = {}
    for name in sorted(resources(manifest)):
        path = source
        for component in name.split("/"):
            path = path / component
            if path.is_symlink():
                raise ValueError(f"symbolic link not allowed in UI resource {name}")
        if not path.is_file():
            raise ValueError(f"missing webview resource {name}")
        with path.open("rb") as fp:
            limit = min(4 << 20, remaining)
            data = fp.read(limit + 1)
        if len(data) > limit:
            raise ValueError(f"webview resource exceeds limit {name}")
        remaining -= len(data)
        if path.suffix in {".html", ".css", ".js", ".mjs"}:
            data.decode("utf-8")
        assets[name] = data
    if destination is not None:
        for name, data in assets.items():
            target = destination / name
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open("xb") as fp:
                fp.write(data)


if __name__ == "__main__":
    stage(Path(sys.argv[1]), Path(sys.argv[2]))
