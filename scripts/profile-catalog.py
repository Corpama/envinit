"""Render the live menu from profiles.json and a release's prepared metadata."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import sys
from urllib.request import urlopen


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", help="compatible release tag")
    parser.add_argument("ids", nargs="*", help="optionally select specific profile IDs")
    parser.add_argument("--staged", type=Path, help="read build outputs rather than published COS metadata")
    args = parser.parse_args()
    if not re.fullmatch(r"v[0-9A-Za-z._-]+", args.version):
        parser.error("invalid release tag")
    source = Path(__file__).resolve().parents[1] / "profiles.json"
    definitions = json.loads(source.read_text(encoding="utf-8"))["profiles"]
    by_id = {p["id"]: p for p in definitions}
    test_release = args.version == "v0.4.5.1" or re.fullmatch(r"v\d+\.\d+\.\d+\.0", args.version)
    ids = args.ids or [p["id"] for p in definitions if test_release or not p.get("test_only")]
    if not ids or len(by_id) != len(definitions) or len(set(ids)) != len(ids):
        parser.error("empty selection or duplicate profile ID")

    release_root = os.getenv("COS_RELEASE_PREFIX", "env_init/releases").rstrip("/") + "/" + args.version
    material_root = os.getenv("COS_PROFILE_PREFIX", "env_init/data/profiles").rstrip("/")
    bucket = os.getenv("COS_BUCKET", "wxq-1318169049")
    region = os.getenv("COS_REGION", "ap-guangzhou")
    endpoint = os.getenv("COS_ENDPOINT", f"cos.{region}.myqcloud.com")

    def asset(relative, staged_name):
        key = f"{release_root}/{relative}"
        if args.staged:
            content = (args.staged / staged_name).read_bytes()
        else:
            with urlopen(f"https://{bucket}.{endpoint}/{key}", timeout=30) as response:
                content = response.read()
        if not content:
            raise ValueError(f"empty asset: {key}")
        return {"path": key, "sha256": hashlib.sha256(content).hexdigest()}

    inventory = {"name": "planning/inventory.csv", **asset("inventory.csv", "inventory.csv")}
    profiles = []
    for ident in ids:
        if ident not in by_id or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", ident):
            parser.error(f"unknown or invalid profile: {ident}")
        definition = by_id[ident]
        if not definition["model"].strip() or not definition["name"].strip():
            parser.error(f"missing model or name for {ident}")
        profiles.append({
            "id": ident, "model": definition["model"], "name": definition["name"],
            "description": definition.get("description", ""), "material_root": f"{material_root}/{ident}",
            "material_index": asset(f"{ident}/materials.json", f"materials-{ident}.json"),
            "bundle": {"name": "planning/bundle.json", **asset(f"{ident}/bundle.json", f"bundle-{ident}.json")},
            "inventory": inventory,
        })
    print(json.dumps({"version": args.version, "profiles": profiles}, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    try:
        main()
    except (KeyError, OSError, ValueError) as exc:
        sys.exit(f"profile catalog: {exc}")
