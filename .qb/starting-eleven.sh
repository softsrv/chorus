#!/usr/bin/env bash
# Resolve the event base, then judge with the evaluator from that base.
set -euo pipefail

# Event-specific inputs are optional; the resolver rejects missing required inputs.
EVENT_NAME=${EVENT_NAME:-}
PR_HEAD=${PR_HEAD:-}
MG_BASE=${MG_BASE:-}
BEFORE=${BEFORE:-}
DEFAULT_BRANCH=${DEFAULT_BRANCH:-}

        # >>> diff-base twin
        # The rules of QB's diff base (scripts/ci/lib/pr-base.mjs), in bash: this action runs in your
        # repository, where that script is not. A parity test runs both over the same repositories.
        #   pull_request  HEAD^1, once HEAD^2 is the pull request's head
        #   merge_group   merge_group.base_sha, which must be an ancestor of HEAD
        #   push          before when an ancestor; merge-base after a force push; a new branch as below
        #   otherwise     merge-base with a freshly fetched origin/<default branch>
        qb_diff_base() {
          local head first="" second="" sha="" n branch ref
          head=$(git rev-parse --verify 'HEAD^{commit}') || return 1
          qb_err() { echo "::error title=diff base::$1" >&2; }
          qb_shallow() { [ "$(git rev-parse --is-shallow-repository)" = true ]; }
          qb_commit() { git rev-parse --verify -q "$1^{commit}" 2>/dev/null; }
          qb_anc() { git merge-base --is-ancestor "$1" "$2" 2>/dev/null; }
          qb_parents() {
            if ! qb_commit HEAD^1 >/dev/null && qb_shallow; then
              git fetch --no-tags -q --deepen=1 origin "$head" 2>/dev/null || true
            fi
            first=$(qb_commit HEAD^1 || true)
            second=$(qb_commit HEAD^2 || true)
          }
          qb_deepen_to() { # deepen HEAD's history until $1 is an ancestor, or the history is whole
            for n in 8 64 512; do
              if qb_anc "$1" "$head" || ! qb_shallow; then break; fi
              git fetch --no-tags -q --deepen=$n origin "$head" 2>/dev/null || true
            done
            if ! qb_anc "$1" "$head" && qb_shallow; then
              git fetch --no-tags -q --unshallow origin "$head" 2>/dev/null || true
            fi
            qb_anc "$1" "$head"
          }
          qb_have() {
            qb_commit "$1" >/dev/null \
              || { git fetch --no-tags -q --depth=1 origin "$1" 2>/dev/null && qb_commit "$1" >/dev/null; }
          }
          qb_default() {
            branch=${DEFAULT_BRANCH:-main}
            ref="refs/remotes/origin/$branch"
            if qb_shallow; then git fetch --no-tags -q --unshallow origin "$head" || return 1; fi
            git fetch --no-tags -q origin "+refs/heads/$branch:$ref" || return 1
            git merge-base "$ref" "$head" || { qb_err "HEAD shares no history with origin/$branch."; return 1; }
          }
          case "$EVENT_NAME" in
            pull_request | pull_request_target)
              qb_parents
              if [ -z "$second" ]; then qb_err "HEAD $head is not a merge commit."; return 1; fi
              if [ -z "$PR_HEAD" ] || [ "$second" != "$PR_HEAD" ]; then
                qb_err "HEAD^2 is $second but pull_request.head.sha is ${PR_HEAD:-(absent)}."; return 1
              fi
              sha=$first ;;
            merge_group)
              if [ -z "$MG_BASE" ]; then qb_err "merge_group.base_sha is absent from the event."; return 1; fi
              if ! qb_have "$MG_BASE"; then qb_err "merge_group.base_sha $MG_BASE cannot be fetched."; return 1; fi
              if qb_deepen_to "$MG_BASE"; then
                sha=$(qb_commit "$MG_BASE")
              elif qb_shallow; then
                qb_err "could not fetch enough history to tell whether merge_group.base_sha $MG_BASE is an ancestor of HEAD."; return 1
              else
                qb_err "merge_group.base_sha $MG_BASE is not an ancestor of HEAD $head."; return 1
              fi ;;
            push)
              if [ -z "$BEFORE" ] || [ -z "${BEFORE//0/}" ]; then
                sha=$(qb_default) || return 1
              elif ! qb_have "$BEFORE"; then
                qb_err "the push's before $BEFORE cannot be fetched."; return 1
              else
                if qb_deepen_to "$BEFORE"; then
                  sha=$(qb_commit "$BEFORE")
                elif qb_shallow; then
                  qb_err "could not fetch enough history to tell whether before $BEFORE is an ancestor of HEAD."; return 1
                else
                  sha=$(git merge-base "$BEFORE" "$head") || { qb_err "before $BEFORE shares no history with HEAD $head."; return 1; }
                  echo "::warning title=diff base::before $BEFORE is not an ancestor of HEAD (a force push); diffing against their merge-base $sha." >&2
                fi
              fi ;;
            *)
              sha=$(qb_default) || return 1 ;;
          esac
          if [ -z "$sha" ] || ! qb_commit "$sha" >/dev/null; then qb_err "the base (${sha:-none}) is not a commit in this checkout."; return 1; fi
          if ! qb_anc "$sha" "$head"; then qb_err "the base $sha is not an ancestor of HEAD $head."; return 1; fi
          qb_commit "$sha"
        }
        # <<< diff-base twin

if ! BASE=$(qb_diff_base) || [ -z "$BASE" ]; then
  echo "::error::No base commit was resolved, so nothing can be judged: this is red rather than a pass." >&2
  exit 1
fi
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "sha=$BASE" >>"$GITHUB_OUTPUT"
fi

scratch=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/qb-starting-eleven.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
tool="$scratch/qb-ai-readiness.mjs"
if git cat-file -e "$BASE:.qb/ai-readiness.mjs" 2>/dev/null; then
  git show "$BASE:.qb/ai-readiness.mjs" >"$tool"
elif git cat-file -e "$BASE:.qb/principles.json" 2>/dev/null; then
  echo "::error::.qb/principles.json is on the base branch without .qb/ai-readiness.mjs: nothing can judge this pull request." >&2
  exit 1
else
  # The pull request that installs this: nothing is held yet, and this reports.
  cp -- "$(dirname -- "${BASH_SOURCE[0]}")/ai-readiness.mjs" "$tool"
fi
node "$tool" . --eval "$BASE" --block
