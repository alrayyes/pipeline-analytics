#!/usr/bin/env bash
# The `changes` job's filter step, run against a stub `git`. In a pipe a failed
# `git diff` reads as "nothing changed": every gated job skips and its required
# check passes. Runs in the `changes` job, after changes.test.sh.
set -euo pipefail
cd "$(dirname "$0")/../.."

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# The step's script, taken from ci.yml as it stands.
script=$(awk '/- id: filter$/ { step = 1; next }
  step && /run: \|$/ { body = 1; next }
  body && /^ {0,9}[^ ]/ { exit }
  body { sub(/^ {10}/, ""); print }' .github/workflows/ci.yml)
[[ $script == *'git diff'* ]] || { echo "no diff step found in ci.yml" >&2; exit 1; }

# Runs the step as GitHub would, with `bash -e`, on a pull request.
run_step() {
  printf '#!/bin/sh\n%s\n' "$1" >"$tmp/git"
  chmod +x "$tmp/git"
  : >"$tmp/output"
  : >"$tmp/summary"
  EVENT=pull_request PR_BASE=base PUSH_BEFORE= PATH="$tmp:$PATH" \
    GITHUB_OUTPUT="$tmp/output" GITHUB_STEP_SUMMARY="$tmp/summary" bash -e -c "$script"
}

if run_step '[ "$1" != diff ]'; then
  echo "FAIL: a failed git diff didn't fail the step" >&2
  exit 1
fi

# Everything but `diff` succeeds, so the base counts as usable.
for case in internal/server.go:go=true README.md:go=false; do
  run_step "[ \"\$1\" != diff ] || echo ${case%:*}"
  grep -qx "${case#*:}" "$tmp/output" || {
    echo "FAIL: ${case%:*} should give ${case#*:}" >&2
    exit 1
  }
  cmp -s "$tmp/output" "$tmp/summary" || {
    echo "FAIL: the step summary should match its outputs" >&2
    exit 1
  }
done
echo "ok: the changes job's filter step"
