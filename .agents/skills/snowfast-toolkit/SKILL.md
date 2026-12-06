---
name: snowfast-toolkit
description: >-
  Use when an agent needs to navigate or drive the SnowFast toolkit
  (sfu/sfl/sfs/sfx/sfs-mcp/SnowFastPost/ULP docs) — which tool for which job,
  cross-tool contracts, agent-facing gotchas, and where the canonical
  documentation lives.
---

# SnowFast toolkit navigation

SnowFastULP is a toolkit for cleaning, indexing, and searching large ULP/LPU
line dumps and stealer-log trees. This file is the repo-shipped map of the
WHOLE toolkit — the three core binaries built here (sfu, sfl, sfs) plus the
satellite tools that operate on their outputs. It links the canonical
documentation instead of restating it, and owns the cross-tool contracts and
agent-facing gotchas the docs do not cover.

All paths below are repo-relative to a checkout of this repository. Host
prefixes (home directories, scratch locations) are host-specific — translate
them to the machine you are on; never copy a path from another host.

## When to Use

- Pick the tool by job:
  - `sfu` — clean + deduplicate ULP/LPU `.txt` dumps into flat output or a
    searchable library (`-od`).
  - `sfl` — ingest stealer-log folders and password-protected archives into
    the same library; live watch mode (`-monitor`), env/cookie capture.
  - `sfs` — search the library (plain or `.zst` archives) without
    decompressing.
  - `sfx` — standalone library examiner (separate repo): dashboard, undo an
    ingest, repair sidecar indexes. Read-only by default; the library is
    sacred.
  - `sfp` (SnowFastPost, separate repo) — post-extract analytics over the
    library's extracts: domains, secrets, Telegram `tdata` sessions.
  - `sfs-mcp` (separate repo) — MCP server surface over sfs. SCAFFOLD ONLY —
    no shipped server yet (2026-12-04). Do not promise MCP integration to a
    user before verifying the repo state.
- This repo (SnowFastMerge) builds the trio: `cmd/sfu`, `cmd/sfl`, `cmd/sfs`
  share `internal/` packages; `make build` writes `bin/sfu`, `bin/sfl`,
  `bin/sfs`.
- Install and first run: see
  [quickstart](https://snowfast.snowx.dev/docs/getting-started/quickstart) and
  [install](https://snowfast.snowx.dev/docs/getting-started/install). Windows
  walkthrough:
  [windows](https://snowfast.snowx.dev/docs/getting-started/windows).
- Agent-first entry to the whole docs corpus:
  [llms.txt](https://snowfast.snowx.dev/llms.txt) (index) and
  [llms-full.txt](https://snowfast.snowx.dev/llms-full.txt) (full content).

## Live-data discipline (LOCKED — do not relax)

- Any library, input directory, or run data found on a host is LIVE
  production data: never probe it, never delete or modify it (no `-del`
  against it, ever), never run experiments that write into it.
- Every test, probe, or reproduction runs against SYNTHETIC scratch fixtures
  you generate yourself (temp dirs, tiny synthetic dumps), never against a
  real corpus.
- `-del` (sfl; also sfu where offered) deletes discovered sources after a
  successful run — it is a destructive production flag, not a test aid.
- If a task seems to require touching real data, stop and ask the operator
  instead of improvising.

## Agent-facing gotchas (verified 2026-12-04)

- Config override is real but help-hidden: `-config PATH` / `--config PATH`
  / `SNOWFAST_CONFIG` select the config file (resolution order: argv flag,
  then env, then platform default; an explicitly named missing file is an
  error). None of the three `-h` outputs mention it — implementation at
  internal/config/path.go (`PathFromArgv`, `PathFromEnv`).
- Output mode: when a config sets both `o` and `od` and no CLI output flag
  is given, `-od` (library mode) wins and `o` is ignored —
  internal/config/merge.go:162. A CLI `-o`/`-od`/`-odr` overrides both.
- Badges: sfu/sfl write `badge-<tool>-<stamp>.png` plus an 8-bit star GIF
  beside it (internal/badge/guard.go:16, internal/badge — `MaybeWriteShiny`
  is PNG-only). `[sfu]`/`[sfl]` take `badge = true` + `badge_dir`
  (config.toml.example:63). `[sfs]` badge is DIFFERENT: it must stay a
  string path — `badge = true` under `[sfs]` decode-errors the whole config
  file (config.toml.example:88); a `.svg` path there keeps the SVG master.
- First-run config migration rewrites an old config in place and keeps a
  timestamped backup `<config>.<UTC-stamp>.bak` (with `-2`, `-3`… on
  collision) — internal/config/migrate.go:386. Do not treat those `.bak`
  files as junk.
- The full config precedence/keys live in the
  [configuration guide](https://snowfast.snowx.dev/docs/guides/configuration);
  per-binary flag tables:
  [flags](https://snowfast.snowx.dev/docs/reference/flags).

## Tips and tricks

- Watch loop: `sfu -monitor` / `sfl -monitor` poll the input directory
  forever and ingest new matches as they appear (default 30s; config
  `[sfu]/[sfl] monitor` seeds the interval; `-monitor` implies
  `-history`). Headless: `-silent` suppresses the live TUI and recaps
  (usage errors and `-json` still print); `-bell` plays a sound at run end.
- Scripted runs: `-json` streams live NDJSON stats to stdout (or a file
  with `-json FILE`); branch on documented exit codes instead of parsing
  prose —
  [json-out](https://snowfast.snowx.dev/docs/guides/json-out) and
  [exit-codes](https://snowfast.snowx.dev/docs/reference/exit-codes).
  `sfs -json` requires `-o FILE`.
- History: `-history` skips sources already completed in the shared SQLite
  database; `-history-path PATH` points it elsewhere (does not enable it).
  Keep the history DB next to the data it guards on shared disks —
  [history](https://snowfast.snowx.dev/docs/reference/history).
- `-j N` is an alias for `-workers` on sfu and sfl (cmd/sfu/help.go:53,
  cmd/sfl/help.go:44).
- Big libraries: ingest with `-od`; the sidecar dedup/search indexes are
  safe to delete and regenerate —
  [sidecar-indexes](https://snowfast.snowx.dev/docs/reference/sidecar-indexes).
- Compressed output sizing: `-split-zst N` rolls a new `.zst` OUTPUT part
  every N unique lines (sfu); split archives as INPUT are sfl territory —
  [sfl](https://snowfast.snowx.dev/docs/tools/sfl).
- Stealer-log capture of env files, key files, and `tdata` is `sfl -env`;
  cookie-session extraction is `sfl -cookies FILE` (one domain per line).
  See [env-copy](https://snowfast.snowx.dev/docs/guides/env-copy).
- Non-default formats: `-loose` accepts more input formats with looser
  parsing; fully custom formats via `-parse-delims` / `-parse-rules` —
  [parsing](https://snowfast.snowx.dev/docs/guides/parsing) and
  [custom-parsing](https://snowfast.snowx.dev/docs/guides/custom-parsing).

## Cross-tool contracts

- The library (`-od` tree) plus its sidecar indexes and the shared history
  database are the contract between tools: sfl ingests what sfu cleans,
  sfs searches the result, sfx audits/repairs it, sfp reads the extracts.
- sfx verbs (separate repo, README): `sfx` / `sfx map` (dashboard), `sfx
  undo <stamp|digest>` (remove a run's archive + both sidecars + history
  row), `sfx clear` (history rows only), `sfx prune` (orphaned archives),
  `sfx fix` (sidecar repair). Committing repairs needs `-lib DIR` and
  `-yes`; without them it is a dry-run preview.
- sfp consumes the library's extracts (config Library): `sfp domains`,
  `sfp secrets`, `sfp tdata`; `--backfill` reprocesses unparsed extracts.
- Never edit the library tree or sidecars by hand — route repairs through
  sfx, and history changes through sfx or a re-ingest.

## Canonical documentation (link, never restate)

- Landing / pick-a-path: [docs](https://snowfast.snowx.dev/docs)
- Getting started:
  [quickstart](https://snowfast.snowx.dev/docs/getting-started/quickstart) ·
  [windows](https://snowfast.snowx.dev/docs/getting-started/windows) ·
  [install](https://snowfast.snowx.dev/docs/getting-started/install) ·
  [path-and-defaults](https://snowfast.snowx.dev/docs/getting-started/path-and-defaults) ·
  [concepts](https://snowfast.snowx.dev/docs/getting-started/concepts)
- Per-tool pages:
  [sfu](https://snowfast.snowx.dev/docs/tools/sfu) ·
  [sfl](https://snowfast.snowx.dev/docs/tools/sfl) ·
  [sfs](https://snowfast.snowx.dev/docs/tools/sfs)
- Guides:
  [library](https://snowfast.snowx.dev/docs/guides/library) ·
  [env-copy](https://snowfast.snowx.dev/docs/guides/env-copy) ·
  [parsing](https://snowfast.snowx.dev/docs/guides/parsing) ·
  [custom-parsing](https://snowfast.snowx.dev/docs/guides/custom-parsing) ·
  [json-out](https://snowfast.snowx.dev/docs/guides/json-out) ·
  [configuration](https://snowfast.snowx.dev/docs/guides/configuration) ·
  [migrate-from-0.2](https://snowfast.snowx.dev/docs/guides/migrate-from-0.2)
- Reference:
  [flags](https://snowfast.snowx.dev/docs/reference/flags) ·
  [history](https://snowfast.snowx.dev/docs/reference/history) ·
  [exit-codes](https://snowfast.snowx.dev/docs/reference/exit-codes) ·
  [sidecar-indexes](https://snowfast.snowx.dev/docs/reference/sidecar-indexes) ·
  [update](https://snowfast.snowx.dev/docs/reference/update) ·
  [faq](https://snowfast.snowx.dev/docs/reference/faq)

## Docs drift (verified 2026-12-04 — fix upstream, shrink this list)

1. Flag tables say `-badge` writes SVG (`badge-sfu.svg`);
   internal/badge/guard.go:16 writes `badge-<tool>-<stamp>.png` (+ star
   GIF). The SVG wording is stale for sfu/sfl.
2. `badge_dir` and the `[sfs]` badge string-only rule (config.toml.example:64,
   config.toml.example:88) appear in no docs page.
3. `sfl -cookies FILE` (cmd/sfl/help.go:53, config.toml.example:112) is
   absent from every docs page.
4. The `-j` alias (cmd/sfu/help.go:53, cmd/sfl/help.go:44) is missing from
   the docs sfu/sfl flag tables.
5. Wording drift: docs call sfs `-s`/`-silent` "Ignored (kept for old
   scripts)"; `-h` says "Deprecated, use default." Semantics match.
6. Version framing: `-h` opens with "SnowFastULP 0.4"; the migration story
   stops at 0.2→0.3 (no 0.3→0.4 page yet).

Keep this list at 3-6 items; when the docs land a fix, drop the entry here
instead of growing the file — this file must not become a shadow doc.

## Deeper per-repo skills and machine-specific detail

- Per-repo agent skills (sfx, sfs-mcp, SnowFastPost, the docs site, release
  ops) exist in their own checkouts / agent skill stores; they carry
  host-specific paths and operational detail ON PURPOSE. This public file
  must never absorb them.
- Harness discovery: agents can load this skill directly from the repo via
  their harness's external-skill-directory mechanism (e.g. Hermes
  `skills.external_dirs`), or by reading this file after cloning. Nothing
  auto-reads repo skill files today — wire one of the two.
- Public-tree rule: this file ships in release archives (`make release` /
  `make release-zip` include `.agents/`) and is linted by
  scripts/tests/check-skill.sh (frontmatter, cited paths, machine-path and
  secret scrub, URL allowlist, docs parity). Keep edits inside those gates.

## Maintenance

- This repo copy is CANONICAL for toolkit navigation; any agent-side copy
  loaded via an external-dir mechanism is read-only and drifts are fixed
  here, not there.
- Budget: keep SKILL.md at roughly 20-25 KB; a topic that outgrows a
  section goes to a one-topic `references/<file>.md` (one level deep, no
  chaining) with a one-line pointer here. Ship ZERO scripts in this repo
  copy — anything runnable belongs in the private per-repo skills.
- Dated stamps mark verified volatile facts; re-verify against the tree
  before trusting a date older than your checkout.
