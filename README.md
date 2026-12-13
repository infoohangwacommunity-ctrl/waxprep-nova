# WaxPrep Nova — Stage 00 governance bootstrap

WaxPrep is planned as an AI-supported conversational learning system: Context Intelligence investigates relevant evidence, the Teacher teaches, and an independent Judge evaluates. The authoritative construction sequence is Stage 00–19 (one integrated engineering system per stage).

This repository is currently an empty-repo bootstrap. The redesigned roadmap is authoritative, but its source file is not present in this checkout; this README and `docs/roadmap-index.json` are a traceable working index, not a substitute for the full roadmap. No application language, runtime, database, cloud, AI provider, or messaging provider is approved here.

## What is implemented

A small, dependency-free Stage 00 governance validator checks the roadmap index for the canonical sequence and stage names, and checks decision records for minimum traceability fields. It does not implement learning/product behavior and does not claim Stages 01–19 complete. Python is used only as a provisional repository governance utility, not a final product-stack decision.

## Run

Requires Python 3 (standard library only):

```sh
python3 -m unittest discover -s tests -v
python3 tools/waxprep_governance.py validate
python3 tools/waxprep_governance.py roadmap
```

## Construction controls

Before starting a stage: inspect roadmap/source specifications; record evidence and decisions; identify dependencies/contracts; plan tests and security/privacy; implement the integrated system; run tests; record independent verification and gate result. Never mark a stage complete just because a folder or plan exists. Record unverified proposals as proposals. Production deployment is Stage 19; do not select hosting as a bootstrap shortcut.
