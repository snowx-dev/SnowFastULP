
<p align="center">
  <img src="https://i.ibb.co/MDLkCcrf/snowfast-v9-snowflake-white-darffk.jpg" alt="SnowFastULP" width="500" />
</p>

<h1 align="center">SnowFastULP</h1>

[![GitHub](https://img.shields.io/badge/GitHub-snowx--dev%2FSnowFastULP-181717?style=for-the-badge&logo=github&logoColor=white)](https://github.com/snowx-dev/SnowFastULP)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?style=for-the-badge&logo=go&logoColor=white)](https://go.dev/)
[![Platforms](https://img.shields.io/badge/Platforms-linux%20%7C%20macos%20%7C%20windows%20%7C%20android-2ea043?style=for-the-badge)](#try-it)
[![Docker](https://img.shields.io/badge/Docker-supported-2496ED?style=for-the-badge&logo=docker&logoColor=white)](https://snowfast.snowx.dev/docs)
[![CI](https://img.shields.io/github/actions/workflow/status/snowx-dev/SnowFastULP/ci.yml?branch=main&label=CI&style=for-the-badge&logo=githubactions&logoColor=white)](https://github.com/snowx-dev/SnowFastULP/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/snowx-dev/SnowFastULP?display_name=tag&sort=date&style=for-the-badge&logo=github&logoColor=white)](https://github.com/snowx-dev/SnowFastULP/releases/latest)

SnowFastULP cleans big ULP `.txt` dumps and logs fast, without filling your RAM.

Three commands:

- `sfu`: clean and deduplicate ULP/LPU `.txt` files.
- `sfs`: search plain text or `.zst` archives.
- `sfl`: pull ULP lines out of stealer log folders and archives, including the password-protected ones.

Agent skill: see [`.agents/skills/snowfast-toolkit/SKILL.md`](.agents/skills/snowfast-toolkit/SKILL.md) — a map of the whole SnowFast toolkit (tools, contracts, gotchas, docs links) written for agents.

<p align="center">
  <img src="demo/sfu-complete.gif" alt="sfu cleaning a dump" width="700" />
</p>

## Try it

**Linux amd64 / macOS arm64:**

```bash
curl -fsSL https://raw.githubusercontent.com/snowx-dev/SnowFastULP/main/scripts/install.sh | bash
sfu ./dump.txt -o ./cleaned/
```

**Windows amd64 (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/snowx-dev/SnowFastULP/main/scripts/install.ps1 | iex
sfu .\dump.txt -o .\cleaned\
```

**Android (Termux) / linux arm64:** the installer works on-device too
(Termux, proot-distro, `adb shell`):

```bash
curl -fsSL https://raw.githubusercontent.com/snowx-dev/SnowFastULP/main/scripts/install.sh | bash
sfu ./dump.txt -o ./cleaned/
```

Or download the `SnowFastULP-<version>-android-arm64` assets (plus
`-Search-`/`-Log-`) straight from the Releases page — they are static
binaries, no dependencies. In Termux, install them into
`$HOME/.local/bin` or `$PREFIX/bin`.

After installing, open a new terminal so PATH is updated. Point `sfu` at a file or folder, keep the result somewhere useful. That is the whole first run.

```bash
sfu ./path-to-ulp-dumps/ -od ./library/          # clean + dedup into a searchable library
sfs ./library "facebook.com:"       # search .zst archives without decompressing
sfl ./path-to-logs/ -od ./library/  # extract ULP from folders and archives
```

## Notes on error handling and platforms

- **Fail-open history.** A corrupt or read-only history database never fails a run: sfu and sfl continue with history disabled for that run (no dedup, no record; the database file itself is never touched) and report it with a one-line warning plus a `history-disabled` issue row. A dangling symlink in the input directory is skipped with a warning (other files still ingest); an output directory that would nest inside the input tree is refused as a usage error (exit 2).
- **Windows carve-out.** The fail-open and symlink behaviors above are verified on Unix (POSIX symlink and permission semantics). Windows gets the same `GOOS=windows` build and vet gates, but its runtime behavior for symlink loops, ACL-denied paths, and directory-as-database spellings may differ.

## Sharing libraries between users

A library's `.zst` ingest files are portable: hand them to another `sfu`
user and they drop straight into an input folder — no sidecars required.
This is opt-in per run with `-shared-zst`:

```bash
sfu -shared-zst ./shared-dumps/ -od ./library/
```

Everything that made the run keep its own data still applies: the shared
archive is deduped against your local library, so only what you are
missing is added. A file that is not a valid `sfu` ingest archive is
refused with a one-line error rather than ignored. A share torn in
transit (truncated or unreadable archive) refuses too, and under
`-monitor` it stays in the retry class — a completed re-download is a
new file identity and ingests on a later poll. An archive that decodes
fully but parses to nothing is parked as a deterministic format
rejection.

Two settings control it:

- `-shared-zst` (pro param) enables shared `.zst` ingest for that run.
- `shared_zst_ingest` under `[sfu]` in `config.toml` is the persistent
  switch: `true` enables it for every run, `false` is the kill switch and
  overrides the pro param. Omitted (the default) keeps it off.


Curious for more? Check out the online page and docs, take it to the next level.

<p align="center">
  <a href="https://snowfast.snowx.dev" target="_blank" rel="noopener">
    <img src="demo/button.png" alt="Link to online docs" width="300" />
  </a>
</p>


## Why use it

- **Build an antipublic.** `sfu -od ./library/` turns repeat log and ulp dumps into one compressed, deduped, searchable ulp archive. Later runs skip lines already in the library.
- **Search compressed archives.** `sfs ./library "facebook.com:"` queries `.zst` without decompressing first.
- **Stealer logs in, ULP out.** `sfl` walks extracted folders and passworded zip/rar/7z archives, recurses nested archives, and merges into your library.
- **Cookie sessions.** `sfl -cookies domains.txt` extracts matching browser cookies to `sfl_<stamp>_cookies.txt`, with a victims sheet and a per-domain fold-up beside it. One entry means this domain AND all its subdomains; separate TLDs are separate entries (`claude.ai` does not cover `claude.com`).
- **Cookie sidecar schema (12 columns).** The cookies TSV is tab-separated: `victim, domain, browser, profile, name, value, expiry, path, secure, httpOnly, host_only, capture`. The first 7 columns are byte-identical to the pre-item-92 shape — any consumer that splits on tabs and reads the first 7 fields (the `replay.py` shape) keeps working unchanged. Booleans render lowercase `true`/`false`. `path` is verbatim (empty stays empty); `httpOnly` = the source row carried the `#HttpOnly_` prefix (the name is kept verbatim); `host_only` is best-effort (the source domain column had no leading dot — a bare domain MAY be a dot-dropping family, treat as advisory); `capture` is the archive member's declared mtime as unix seconds (empty when the archive omitted it).
- **Expiry semantics.** `0` = session cookie; absurd values pass verbatim (no clamping — sfl never validates expiry); expired cookies are KEPT by design; consumers clamp (e.g. the browser 400-day cap is the consumer's job).
- **One jar per machine (opt-in).** `sfl -cookies domains.txt -cookie-jar` additionally writes `sfl_<stamp>_cookie_jar.txt`: one latest-capture-wins row per (victim, browser, profile, domain, name) key. Winner ladder (deterministic total order, same input → byte-identical file): greater capture mtime, present beats absent → greater per-archive member ordinal (later member in the same archive) → cross-archive: greater (archive display path, member path) byte-lex → greater value byte-lex. The raw sidecar is untouched either way. Consumers: `replay.py` + any 7-column-prefix parser.
- **sfl recap card width floor.** The sfl summary/recap box has a 24-cell inner-text floor (`boxInner`); with padding and borders the card needs a terminal at least 34 columns wide. On narrower terminals the card overflows and is clipped — layout-only, a known shape that must not regress wider.
- **Low RAM, big inputs.** Two-pass disk bucketing keeps memory flat on huge dumps.
- **UNIX philosophy.** Focused, efficient tools that excel at one job each. No bloated all-in-one programs, just clean work.



## Shoutouts

- [vulnerose](https://t.me/aeryals) // Parser inspo
- [Prequel](https://eternally.blue) // Search inspo
- [lateralmovement](https://guns.lol/lateralmovement) // Cleaner inspo + data golbin
- Duckyhax // Beta testing
- [Logstester](https://t.me/logstester2) com // Excellent peers & feedbacks

## License

SnowFastULP is licensed under the [GNU Affero General Public License v3.0](LICENSE) (AGPL-3.0). Copyright (C) 2026 Snow Dev. Use it only with data you are allowed to process. No warranty.



---
<p align="center">
  <a href="https://snowfast.snowx.dev" target="_blank" rel="noopener">
    <img src="demo/button.png" alt="Link to online docs" width="300" />
  </a>
</p>

