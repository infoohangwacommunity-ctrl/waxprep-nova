#!/usr/bin/env python3
"""Dependency-free Stage 00 checks for the roadmap index and ADR register."""
from __future__ import annotations
import argparse
import json
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parents[1]
ROADMAP = ROOT / "docs/roadmap-index.json"
DECISIONS = ROOT / "docs/architecture/decisions.json"
REQUIRED_ADR = {"id", "title", "status", "date", "context", "decision", "consequences", "evidence", "owner"}

class GovernanceError(ValueError):
    pass

def load_json(path: Path):
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise GovernanceError(f"{path.relative_to(ROOT)}: cannot read valid UTF-8 JSON ({exc})") from exc

def validate_roadmap(data):
    stages = data.get("stages")
    if not isinstance(stages, list) or len(stages) != 20:
        raise GovernanceError("roadmap must contain exactly 20 stages (00–19)")
    seen = set()
    for index, stage in enumerate(stages):
        if not isinstance(stage, dict):
            raise GovernanceError(f"stage at position {index} must be an object")
        expected = f"{index:02d}"
        if stage.get("id") != expected:
            raise GovernanceError(f"stage at position {index} must have id {expected}")
        if stage["id"] in seen:
            raise GovernanceError(f"duplicate stage id {stage['id']}")
        seen.add(stage["id"])
        for field in ("name", "purpose"):
            if not isinstance(stage.get(field), str) or not stage[field].strip():
                raise GovernanceError(f"stage {expected} requires non-empty {field}")
    if data.get("source") != "waxprep_redesigned_construction_roadmap.md":
        raise GovernanceError("roadmap source must identify the authoritative redesigned roadmap")
    if data.get("source_available_in_checkout") is not False:
        raise GovernanceError("source availability must be explicit; current bootstrap expects false")
    return len(stages)

def validate_decisions(data):
    records = data.get("decisions")
    if not isinstance(records, list):
        raise GovernanceError("decisions must be a list")
    ids = set()
    allowed = {"accepted", "provisional", "superseded", "rejected"}
    for i, record in enumerate(records):
        if not isinstance(record, dict):
            raise GovernanceError(f"decision at position {i} must be an object")
        missing = REQUIRED_ADR - record.keys()
        if missing:
            raise GovernanceError(f"decision at position {i} missing: {', '.join(sorted(missing))}")
        if record["id"] in ids:
            raise GovernanceError(f"duplicate decision id {record['id']}")
        ids.add(record["id"])
        if record["status"] not in allowed:
            raise GovernanceError(f"decision {record['id']} has invalid status {record['status']!r}")
        for field in REQUIRED_ADR:
            if not isinstance(record[field], str) or not record[field].strip():
                raise GovernanceError(f"decision {record['id']} requires non-empty {field}")
    return len(records)

def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("validate", "roadmap"))
    args = parser.parse_args(argv)
    try:
        roadmap = load_json(ROADMAP)
        if args.command == "roadmap":
            for stage in roadmap["stages"]:
                print(f"{stage['id']}  {stage['name']} — {stage['purpose']}")
            return 0
        stages = validate_roadmap(roadmap)
        decisions = validate_decisions(load_json(DECISIONS))
    except (GovernanceError, KeyError, TypeError) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1
    print(f"PASS: {stages} ordered roadmap stages; {decisions} traceable decisions")
    print("NOTE: structural validation only; not roadmap-source or stage-completion verification")
    return 0

if __name__ == "__main__":
    raise SystemExit(main())
