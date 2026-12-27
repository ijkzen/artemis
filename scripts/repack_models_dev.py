#!/usr/bin/env python3
"""Repack the embedded models.dev snapshot with only Artemis-parsed fields.

Keeps the exact fields decoded by internal/catalog/snapshot.go
(rawProvider, rawModel, rawCost, rawReasoningOption, rawExperimental, rawMode)
and drops upstream fields Artemis never reads (description, knowledge,
open_weights, ...), shrinking the embedded gzip blob by ~half.

Usage:
  python3 scripts/repack_models_dev.py                 # compact current embedded .gz
  python3 scripts/repack_models_dev.py /path/to/api.json  # repack a freshly fetched api.json

Writes internal/catalog/models.dev.json.gz deterministically (mtime=0) and
refreshes models.dev.json.gz.sha256.
"""

import gzip
import hashlib
import json
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
OUT_GZ = ROOT / "internal" / "catalog" / "models.dev.json.gz"
OUT_SHA = ROOT / "internal" / "catalog" / "models.dev.json.gz.sha256"

PROVIDER_KEYS = ("id", "env", "npm", "name", "api", "models")
MODEL_KEYS = (
    "id", "name", "family", "status", "release_date", "tool_call", "attachment",
    "reasoning", "reasoning_options", "modalities", "limit", "cost", "experimental",
)
REASONING_OPTION_KEYS = ("type", "values", "min", "max")
COST_KEYS = ("input", "output", "cache_read", "cache_write", "tiers", "context_over_200k")
TIER_COST_KEYS = ("input", "output", "cache_read", "cache_write", "tier")
TIER_KEYS = ("type", "size")
LIMIT_KEYS = ("context", "input", "output")
MODALITY_KEYS = ("input", "output")


def pick(d, keys):
    if not isinstance(d, dict):
        return d
    return {k: d[k] for k in keys if k in d}


def filter_cost(cost):
    if not isinstance(cost, dict):
        return cost
    out = pick(cost, COST_KEYS)
    if "tiers" in out and isinstance(out["tiers"], list):
        tiers = []
        for t in out["tiers"]:
            tc = pick(t, TIER_COST_KEYS)
            if isinstance(tc, dict) and isinstance(tc.get("tier"), dict):
                tc["tier"] = pick(tc["tier"], TIER_KEYS)
            tiers.append(tc)
        out["tiers"] = tiers
    if "context_over_200k" in out:
        out["context_over_200k"] = filter_cost(out["context_over_200k"])
    return out


def filter_model(m):
    out = pick(m, MODEL_KEYS)
    if isinstance(out.get("modalities"), dict):
        out["modalities"] = pick(out["modalities"], MODALITY_KEYS)
    if isinstance(out.get("limit"), dict):
        out["limit"] = pick(out["limit"], LIMIT_KEYS)
    if isinstance(out.get("reasoning_options"), list):
        out["reasoning_options"] = [pick(o, REASONING_OPTION_KEYS) for o in out["reasoning_options"]]
    if isinstance(out.get("cost"), dict):
        out["cost"] = filter_cost(out["cost"])
    exp = out.get("experimental")
    if isinstance(exp, dict):
        exp_out = {}
        modes = exp.get("modes")
        if isinstance(modes, dict):
            exp_out["modes"] = {
                name: {
                    k: (filter_cost(v[k]) if k == "cost" else v[k])
                    for k in ("cost", "provider") if k in v and isinstance(v, dict)
                }
                for name, v in modes.items() if isinstance(v, dict)
            }
        out["experimental"] = exp_out
    return out


def filter_catalog(doc):
    out = {}
    for pid, p in doc.items():
        if not isinstance(p, dict):
            continue
        fp = pick(p, PROVIDER_KEYS)
        models = p.get("models")
        if isinstance(models, dict):
            fp["models"] = {mid: filter_model(m) for mid, m in models.items()}
        out[pid] = fp
    return out


def load_input(path):
    raw = path.read_bytes()
    if raw[:2] == b"\x1f\x8b":
        raw = gzip.decompress(raw)
    return json.loads(raw)


def main():
    src = pathlib.Path(sys.argv[1]) if len(sys.argv) > 1 else OUT_GZ
    filtered = filter_catalog(load_input(src))
    raw_json = json.dumps(filtered, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    blob = gzip.compress(raw_json, compresslevel=9, mtime=0)
    OUT_GZ.write_bytes(blob)
    digest = hashlib.sha256(blob).hexdigest()
    OUT_SHA.write_text(f"{digest}  models.dev.json.gz\n", encoding="utf-8")
    print(f"wrote {OUT_GZ} ({len(blob)} bytes) and updated sha256 pin")


if __name__ == "__main__":
    main()
