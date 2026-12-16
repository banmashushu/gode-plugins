"""Run the optional archive upgrade regression against a Stage C Gode checkout."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile


HERE = Path(__file__).resolve().parent
PLUGIN = HERE.parent.parent
DIST = PLUGIN.parent.parent / "dist"
BASELINE = "8ebb53a4b78b49c2a71fb56af567f89051315a49e8f89e8e44f796f71092bd61"


def check(path, digest):
    if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
        raise SystemExit(f"SHA-256 mismatch: {path}")


def sums(path):
    return {name: digest for digest, name in
            (line.split("  ", 1) for line in path.read_text().splitlines())}


def verify_host(host):
    folder = host / "dist/plugin-platform-v2-c"
    manifest = folder / "SHA256SUMS"
    check(host / "docs/plugin-extension/stage-c-host.sha256", BASELINE)
    check(manifest, BASELINE)
    for name, digest in sums(manifest).items():
        check(folder / name, digest)
    print("Verified Stage C", BASELINE, flush=True)


def archive(folder, version, target):
    ext = "zip" if target.startswith("windows-") else "tar.gz"
    name = f"gode-plugin-spreadsheet_{version}_{target}.{ext}"
    path = DIST / folder / name
    check(path, sums(path.parent / "SHA256SUMS.txt")[name])
    return str(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("host", type=Path, help="Gode checkout with the frozen Stage C build")
    parser.add_argument("--scroll", action="store_true", help="include sparse CSV and XLSX scroll tests")
    args = parser.parse_args()
    host = args.host.resolve()
    verify_host(host)
    target = "-".join(subprocess.check_output(
        ["go", "env", "GOHOSTOS", "GOHOSTARCH"], cwd=host, text=True).split())
    env = dict(os.environ, CGO_ENABLED="0",
               GODE_TEST_GRID_PLUGIN=archive("workbook", "0.2.0", target),
               GODE_TEST_GRID_BASE=archive("spreadsheet", "0.1.0", target),
               GODE_TEST_XLSX_SAMPLE=str(PLUGIN / "sample.xlsx"),
               GODE_TEST_GRID_PERF="1" if args.scroll else "0")
    # Add just a _test.go file to the test build. Never mask existing code
    # or write a file into the other checkout.
    virtual = host / "internal/ui/zz_spreadsheet_upgrade_test.go"
    if virtual.exists() or virtual.is_symlink():
        raise SystemExit(f"Test name already used: {virtual}")
    try:
        with tempfile.TemporaryDirectory() as temp:
            overlay = Path(temp) / "overlay.json"
            overlay.write_text(json.dumps({"Replace": {str(virtual): str(HERE / "upgrade_test.go")}}))
            subprocess.run(
                ["go", "test", "-count=1", "-v", f"-overlay={overlay}",
                 "-run", "^Test(SpreadsheetArchive|StageDWorkbook)", "./internal/ui"],
                cwd=host, env=env, check=True)
    finally:
        verify_host(host)


if __name__ == "__main__":
    main()
