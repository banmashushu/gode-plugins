#!/usr/bin/env bash
set -euo pipefail

# Package a Go plugin directory (e.g. plugins/gode.atlassian) into multi-platform
# archives, compute SHA-256 checksums, emit SHA256SUMS.txt, and write (or merge into)
# the repository's Marketplace index.json.
#
# Usage:
#   ./scripts/package-plugin.sh [plugins/gode.atlassian] [dist/plugin-release] [BASE_URL] [README_URL]
#
# Optional env vars:
#   MERGE_INDEX=/path/to/index.json   Merge into an existing registry index.json
#   CHANGELOG="Release highlights..." Optional version changelog text

PLUGIN_SRC="${1:-plugins/gode.atlassian}"
OUT_DIR="${2:-dist/plugin-release}"
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"
BASE_URL="${3:-file://${OUT_DIR}}"
README_URL="${4:-}"

MANIFEST="${PLUGIN_SRC}/gode-plugin.json"
if [[ ! -f "$MANIFEST" ]]; then
  echo "error: manifest not found at $MANIFEST" >&2
  exit 1
fi

ID="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["id"])' "$MANIFEST")"
VERSION="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$MANIFEST")"
SLUG="${ID#gode.}"
ARCHIVE_PREFIX="gode-plugin-${SLUG}"

if [[ -f "${PLUGIN_SRC}/README.md" ]]; then
  cp "${PLUGIN_SRC}/README.md" "${OUT_DIR}/README.md"
  if [[ -z "$README_URL" ]]; then
    README_URL="${BASE_URL%/}/README.md"
  fi
fi

TARGETS=("darwin/arm64" "darwin/amd64" "linux/amd64" "linux/arm64" "windows/amd64")

ARTIFACTS_JSON="{}"
SUMS_FILE="${OUT_DIR}/SHA256SUMS.txt"
: > "$SUMS_FILE"

for target in "${TARGETS[@]}"; do
  GOOS="${target%/*}"
  GOARCH="${target#*/}"
  PLAT="${GOOS}-${GOARCH}"
  ARCHIVE_EXT="tar.gz"
  if [[ "$GOOS" == "windows" ]]; then
    ARCHIVE_EXT="zip"
  fi

  ENTRY_REL="$(PYTHONPATH="$(dirname "$0")" python3 -B -c '
import json, sys, plugin_ui
with open(sys.argv[1], encoding="utf-8") as manifest:
    print(plugin_ui.build_entry(json.load(manifest), sys.argv[2]))
' "$MANIFEST" "$PLAT")"

  STAGE="$(mktemp -d)"
  mkdir -p "${STAGE}/$(dirname "$ENTRY_REL")"
  cp "$MANIFEST" "${STAGE}/gode-plugin.json"
  python3 -B "$(dirname "$0")/plugin_ui.py" "$PLUGIN_SRC" "$STAGE"
  if [[ -f "${PLUGIN_SRC}/README.md" ]]; then
    cp "${PLUGIN_SRC}/README.md" "${STAGE}/README.md"
  fi

  echo "Building ${ID} v${VERSION} for ${PLAT} -> ${ENTRY_REL}..."
  CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
    go build -buildvcs=false -trimpath -ldflags="-s -w" -o "${STAGE}/${ENTRY_REL}" "./${PLUGIN_SRC}"

  ARCHIVE_NAME="${ARCHIVE_PREFIX}_${VERSION}_${PLAT}.${ARCHIVE_EXT}"
  ARCHIVE_PATH="${OUT_DIR}/${ARCHIVE_NAME}"
  rm -f "$ARCHIVE_PATH"
  if [[ "$ARCHIVE_EXT" == "zip" ]]; then
    (cd "$STAGE" && zip -qr "$ARCHIVE_PATH" .)
  else
    COPYFILE_DISABLE=1 tar -czf "$ARCHIVE_PATH" -C "$STAGE" .
  fi
  rm -rf "$STAGE"

  if command -v sha256sum >/dev/null 2>&1; then
    SHA="$(sha256sum "$ARCHIVE_PATH" | awk '{print $1}')"
  else
    SHA="$(shasum -a 256 "$ARCHIVE_PATH" | awk '{print $1}')"
  fi
  SIZE="$(wc -c < "$ARCHIVE_PATH" | tr -d ' ')"
  printf '%s  %s\n' "$SHA" "$ARCHIVE_NAME" >> "$SUMS_FILE"
  echo "  -> ${ARCHIVE_PATH} (sha256=${SHA}, size=${SIZE})"

  ARTIFACTS_JSON="$(python3 - "$ARTIFACTS_JSON" "$PLAT" "${BASE_URL%/}/${ARCHIVE_NAME}" "$SHA" "$SIZE" <<'PY'
import json, sys
arts = json.loads(sys.argv[1])
arts[sys.argv[2]] = {"url": sys.argv[3], "sha256": sys.argv[4], "size": int(sys.argv[5])}
print(json.dumps(arts))
PY
)"
done

PYTHONPATH="$(dirname "$0")" python3 -B - "$MANIFEST" "$ARTIFACTS_JSON" "${OUT_DIR}/index.json" "$README_URL" "${CHANGELOG:-}" "${MERGE_INDEX:-}" <<'PY'
import datetime, json, os, sys
import plugin_ui

mf_path, arts_json, out_index, readme_url, changelog, merge_path = sys.argv[1:7]
mf = json.load(open(mf_path, encoding="utf-8"))
arts = json.loads(arts_json)
now_iso = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

def semver_key(v):
    v = (v or "").lstrip("v")
    main, _, pre = v.partition("-")
    parts = [int(x) if x.isdigit() else 0 for x in (main.split(".") + ["0", "0", "0"])[:3]]
    return (parts[0], parts[1], parts[2], 1 if not pre else 0, pre)

ver_entry = {
    "version": mf["version"],
    "protocolVersion": mf.get("engines", {}).get("protocol", 1),
    "permissions": mf.get("permissions", []),
    "artifacts": arts,
}
profile = plugin_ui.capability_profile(mf)
if profile:
    ver_entry["capabilityProfile"] = profile
# Keep the original minimum for legacy plugins. Experimental editors may
# predate the first public host release that implements their capabilities.
minimum = mf.get("engines", {}).get("gode")
if minimum:
    ver_entry["minGodeVersion"] = minimum
elif not profile:
    ver_entry["minGodeVersion"] = ">=0.6.13"
if changelog.strip():
    ver_entry["changelog"] = changelog.strip()

plugin_entry = {
    "id": mf["id"],
    "name": mf["name"],
    "publisher": mf.get("publisher", ""),
    "category": mf.get("category", "collaboration"),
    "tags": mf.get("tags", []),
    "summary": mf.get("description", ""),
    "homepage": mf.get("homepage", ""),
    "latest": mf["version"],
    "versions": [ver_entry],
}
if readme_url.strip():
    plugin_entry["readmeUrl"] = readme_url.strip()

standalone = {
    "schemaVersion": 1,
    "generatedAt": now_iso,
    "plugins": [plugin_entry],
}
with open(out_index, "w", encoding="utf-8") as f:
    json.dump(standalone, f, indent=2, ensure_ascii=False)
    f.write("\n")
print("Wrote marketplace index:", out_index)

if merge_path:
    if os.path.exists(merge_path):
        merged = json.load(open(merge_path, encoding="utf-8"))
    else:
        merged = {"schemaVersion": 1, "generatedAt": now_iso, "plugins": []}
    merged["schemaVersion"] = 1
    merged["generatedAt"] = now_iso
    plugins = merged.get("plugins") or []
    found = None
    for p in plugins:
        if p.get("id") == plugin_entry["id"]:
            found = p
            break
    if found is None:
        plugins.append(plugin_entry)
    else:
        for k in ("name", "publisher", "category", "tags", "summary", "homepage"):
            found[k] = plugin_entry[k]
        if "readmeUrl" in plugin_entry:
            found["readmeUrl"] = plugin_entry["readmeUrl"]
        existing_vers = [v for v in (found.get("versions") or []) if v.get("version") != ver_entry["version"]]
        existing_vers.append(ver_entry)
        existing_vers.sort(key=lambda x: semver_key(x.get("version", "")), reverse=True)
        found["versions"] = existing_vers
        found["latest"] = existing_vers[0]["version"]
    plugins.sort(key=lambda x: (x.get("id") or "").lower())
    merged["plugins"] = plugins
    os.makedirs(os.path.dirname(os.path.abspath(merge_path)), exist_ok=True)
    with open(merge_path, "w", encoding="utf-8") as f:
        json.dump(merged, f, indent=2, ensure_ascii=False)
        f.write("\n")
    print("Merged into registry index:", merge_path)
PY
