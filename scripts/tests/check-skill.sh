#!/usr/bin/env bash
# check-skill — lint gate for the repo-shipped agent skill(s).
#
# Target of record: .agents/skills/<name>/SKILL.md (pass a different skill dir
# as $1 to lint another one, or to demonstrate a RED arm against a fixture).
#
# Gates (all RED-armable, house RED-first style):
#   1. Frontmatter lint: file starts `---`; `name:` equals the directory name;
#      description present, single paragraph, opens "Use when"/"Use for".
#   2. Path existence: every repo-relative path named in the skill tree
#      resolves (tracked in the repo, or inside the skill dir itself).
#      RED arm: a dangling path fails.
#   3. Secrets/machine-path scan: no /home/<user> paths, no usernames, no
#      private hostnames/IPS, no token-shaped secrets in the shipped skill.
#      This tree is public — the scan is the opsec gate, not a courtesy.
#   4. URL allowlist: every URL is on snowfast.snowx.dev or github.com/snowx-dev.
#      RED arm: a foreign URL fails.
#   5. Docs-parity (LOCAL gate, not CI — CI cannot see the docs repo): every
#      snowfast.snowx.dev/<slug> cited by the skill exists as content/<path>.mdx
#      in the SnowFastULPDocs checkout. When the docs move a page, this gate
#      reds — that IS the sync mechanism; no cron. Skipped with a notice when
#      no docs checkout is found (CI); force with SNOWFAST_DOCS_REPO=<path>.
set -u

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SKILL_DIR="${1:-.agents/skills/snowfast-toolkit}"
case "$SKILL_DIR" in
  /*) ;;
  *) SKILL_DIR="$REPO_ROOT/$SKILL_DIR" ;;
esac
SKILL="$SKILL_DIR/SKILL.md"

FAILURES=0
fail() { echo "check-skill: FAIL: $*" >&2; FAILURES=$((FAILURES + 1)); }
pass() { echo "check-skill: ok: $*"; }

# ── Gate 0: the skill exists ────────────────────────────────────────────────
if [ ! -f "$SKILL" ]; then
  fail "no SKILL.md at $SKILL_DIR/SKILL.md (expected path? run with: $0 <skill-dir>)"
  echo "check-skill: ${FAILURES} failure(s)" >&2
  exit 1
fi

# ── collect the skill tree ──────────────────────────────────────────────────
SKILL_FILES="$(find "$SKILL_DIR" -type f -name '*.md' | sort)"

# ── Gate 1: frontmatter lint ────────────────────────────────────────────────
first_line="$(head -n 1 "$SKILL")"
if [ "$first_line" != "---" ]; then
  fail "frontmatter: SKILL.md must start with '---' (got: $first_line)"
fi
fm_body="$(awk 'NR==1{next} /^---$/{exit} {print}' "$SKILL")"
if [ -z "$fm_body" ]; then
  fail "frontmatter: empty frontmatter block (no closing '---' before content?)"
fi
fm_name="$(sed -n 's/^name:[[:space:]]*//p' <<<"$fm_body" | head -n 1 | tr -d '[:space:]')"
dir_name="$(basename "$SKILL_DIR")"
if [ -z "$fm_name" ]; then
  fail "frontmatter: missing 'name:'"
elif [ "$fm_name" != "$dir_name" ]; then
  fail "frontmatter: name '$fm_name' != directory name '$dir_name'"
fi
if ! [[ "$fm_name" =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
  fail "frontmatter: name '$fm_name' is not lowercase/hyphen form"
fi
desc="$(awk '/^description:/ {flag=1; sub(/^description:[[:space:]]*/, ""); \
  sub(/[[:space:]]*>-?[[:space:]]*$/, ""); if ($0 != "") printf "%s ", $0; next} \
  flag && /^[a-z_]+:/ {flag=0} flag && NF {sub(/^[[:space:]]+/, ""); printf "%s ", $0} flag && /^[[:space:]]*$/ {flag=0}' <<<"$fm_body" \
  | sed 's/[[:space:]]*$//')"
case "$desc" in
  "") fail "frontmatter: missing 'description:'" ;;
  *) case "$desc" in
       "Use when "*|"Use for "*) pass "frontmatter: description trigger phrasing ok" ;;
       *) fail "frontmatter: description must open 'Use when'/'Use for' (got: ${desc:0:60}...)" ;;
     esac ;;
esac
if [ "$fm_name" = "$dir_name" ]; then
  pass "frontmatter: name == dirname ($dir_name)"
fi

# ── Gate 2: path existence ──────────────────────────────────────────────────
# Strip URLs first so their path components are not mistaken for repo paths.
# Then extract slash-tokens that contain a dot (a directory-less token like
# `sfu/sfl/sfs` is prose, not a path) plus bare filenames with a known
# extension (config.toml.example, README.md, *.go, *.sh …). Strip :NNN line
# refs and trailing punctuation. A cited path must either exist inside the
# skill dir (references) or be TRACKED at the repo root (git ls-files) —
# citing an untracked build artifact (bin/, Agent/, docs/) fails, by design.
strip_urls='s#https?://[^[:space:])>]+#URL#g'
path_tokens="$(for f in $SKILL_FILES; do
  sed -E "$strip_urls" "$f"
done | grep -ohE '(/[A-Za-z0-9_.][A-Za-z0-9_.@/-]*|[A-Za-z0-9_.][A-Za-z0-9_.+-]*/[A-Za-z0-9_.@/-]+|[A-Za-z0-9_-]+\.[A-Za-z0-9]+\.(toml|example|go|md|sh|txt|yml|yaml|py|json)|[A-Za-z0-9_-]+\.(toml|example|go|md|sh|txt|yml|yaml|py|json))' | sort -u || true)"
bad_paths=0
scanned=0
while IFS= read -r tok; do
  [ -n "$tok" ] || continue
  tok="${tok%%+}"
  tok="${tok%,}"
  tok="${tok%.}"
  tok="${tok%;}"
  tok="${tok%:}"
  # drop a :NNN line reference (but keep .bak timestamps etc. — digits after a DOT, not a colon)
  while [[ "$tok" =~ :[0-9]+(-[0-9]+)?$ ]]; do tok="${tok%:*}"; done
  tok="${tok#/}"   # absolute doc slugs are URL-owned; skip stray ones
  case "$tok" in
    ""|URL*|http*) continue ;;
    # docs-site route names — bare link TEXT in the skill; the URL itself is
    # already validated by url-allowlist + docs-parity
    llms.txt|llms-full.txt) continue ;;
    # the user's RUNTIME config filename, not a repo path (only
    # config.toml.example is tracked); citing it in prose is not a tree claim
    config.toml) continue ;;
    # version numbers / prose that merely contains dots and slashes ("sfu/sfl/sfs")
    *.*) ;;
    *) continue ;;
  esac
  case "$tok" in [0-9]*.[0-9]*) continue ;; esac
  scanned=$((scanned + 1))
  if [ -e "$SKILL_DIR/$tok" ]; then continue; fi
  if [ -e "$REPO_ROOT/$tok" ] && git -C "$REPO_ROOT" ls-files --error-unmatch -- "$tok" >/dev/null 2>&1; then
    continue
  fi
  fail "path-existence: '$tok' does not resolve (tracked tree or skill dir)"
  bad_paths=$((bad_paths + 1))
done <<<"$path_tokens"
if [ "$bad_paths" -eq 0 ]; then
  pass "path-existence: $scanned cited path token(s) resolve"
fi

# ── Gate 3: secrets / machine-path scan ─────────────────────────────────────
scan_out="$(cat $SKILL_FILES | grep -nE \
  -e '/home/[A-Za-z0-9_]+' \
  -e 'debuser' \
  -e '(^|[^a-z0-9-])[a-z0-9][a-z0-9-]*\.(local|lan|home\.arpa|internal)([^a-z0-9-]|$)' \
  -e '(^|[^a-zA-Z0-9.-])localhost([^a-zA-Z0-9.-]|$)' \
  -e '(^|[^0-9.])192\.168\.[0-9]+\.[0-9]+' \
  -e '(^|[^0-9.])10\.[0-9]+\.[0-9]+\.[0-9]+' \
  -e '(^|[^0-9.])0\.0\.0\.0([^0-9.]|$)' \
  -e '127\.0\.0\.1' -e '(^|[^0-9a-f:])::1([^0-9a-f:]|$)' \
  -e 'ghp_[A-Za-z0-9]{20,}' -e 'gho_[A-Za-z0-9]{20,}' -e 'github_pat_[A-Za-z0-9_]{20,}' \
  -e 'AKIA[0-9A-Z]{16}' -e 'sk-[A-Za-z0-9]{20,}' -e 'xox[bap]-[A-Za-z0-9-]{10,}' \
  -e 'BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY' \
  -e '(bearer|Authorization:)[[:space:]]+[A-Za-z0-9_.-]{20,}' \
  || true)"
if [ -n "$scan_out" ]; then
  fail "secrets/machine-path scan hit:"
  echo "$scan_out" >&2
else
  pass "secrets/machine-path: clean"
fi

# ── Gate 4: URL allowlist ───────────────────────────────────────────────────
urls="$(cat $SKILL_FILES | grep -ohE 'https?://[^[:space:])>]+' | sed 's/[.,;]$//' | sort -u || true)"
bad_urls=0
while IFS= read -r u; do
  [ -n "$u" ] || continue
  case "$u" in
    https://snowfast.snowx.dev/*|https://snowfast.snowx.dev|\
https://github.com/snowx-dev/*|https://github.com/snowx-dev) continue ;;
  esac
  fail "url-allowlist: '$u' is not on snowfast.snowx.dev or github.com/snowx-dev"
  bad_urls=$((bad_urls + 1))
done <<<"$urls"
if [ "$bad_urls" -eq 0 ]; then
  pass "url-allowlist: $(grep -c . <<<"$urls") URL(s) on allowlist"
fi

# ── Gate 5: docs-parity (local; skipped when the docs repo is absent) ──────
DOCS_REPO="${SNOWFAST_DOCS_REPO:-}"
if [ -z "$DOCS_REPO" ]; then
  for cand in "$REPO_ROOT/../SnowFastULPDocs" "$REPO_ROOT/../../Work/SnowFastULPDocs"; do
    if [ -d "$cand/content/docs" ]; then DOCS_REPO="$cand"; break; fi
  done
fi
if [ -n "$DOCS_REPO" ] && [ ! -d "$DOCS_REPO/content/docs" ]; then
  echo "check-skill: notice: SNOWFAST_DOCS_REPO=$DOCS_REPO has no content/docs; docs-parity SKIPPED" >&2
  DOCS_REPO=""
fi
if [ -z "$DOCS_REPO" ]; then
  echo "check-skill: notice: no SnowFastULPDocs checkout found — docs-parity gate SKIPPED (local-only gate; CI never sees the docs repo)"
else
  parity_bad=0
  parity_n=0
  while IFS= read -r u; do
    [ -n "$u" ] || continue
    case "$u" in
      https://snowfast.snowx.dev*) ;;
      *) continue ;;
    esac
    path="${u#https://snowfast.snowx.dev}"
    path="${path%%\#*}"
    path="${path%\?*}"
    case "$path" in
      ""|/) target="$DOCS_REPO/content/docs/index.mdx" ;;
      /llms.txt|/llms-full.txt)
        route="$DOCS_REPO/app/${path#/}/route.ts"
        target="$route"
        ;;
      /docs) target="$DOCS_REPO/content/docs/index.mdx" ;;
      /docs/*) target="$DOCS_REPO/content/${path#/}.mdx" ;;
      *) target="" ;;
    esac
    if [ -z "$target" ]; then
      fail "docs-parity: unhandled docs URL '$u' (extend the mapping or drop the link)"
      parity_bad=$((parity_bad + 1))
      continue
    fi
    parity_n=$((parity_n + 1))
    if [ ! -f "$target" ]; then
      fail "docs-parity: '$u' does not resolve in the docs repo (expected $target)"
      parity_bad=$((parity_bad + 1))
    fi
  done <<<"$(echo "$urls" | grep '^https://snowfast\.snowx\.dev' || true)"
  if [ "$parity_bad" -eq 0 ]; then
    pass "docs-parity: $parity_n docs URL(s) resolve in $DOCS_REPO"
  fi
fi

# ── verdict ─────────────────────────────────────────────────────────────────
if [ "$FAILURES" -gt 0 ]; then
  echo "check-skill: ${FAILURES} failure(s)" >&2
  exit 1
fi
pass "all gates green for $SKILL_DIR"
