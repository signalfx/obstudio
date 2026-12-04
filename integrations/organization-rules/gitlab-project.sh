#!/usr/bin/env bash
# Run only from organization-owned CI configuration on its dedicated runner.
set -euo pipefail

fail() {
  printf '%s\n' "$1" >&2
  if [[ -d "${artifacts:-}" ]]; then
    printf '# Organization rules CI\n\nResult: BLOCKED\n\n%s\n' "$1" > "$artifacts/organization-rules-ci.md"
    jq -n --arg message "$1" --arg revision "${CI_COMMIT_SHA:-}" \
      '{mode:"configuration",status:"BLOCKED",revision:$revision,issues:[{code:"ci_configuration",message:$message}]}' > "$artifacts/organization-rules-ci.json"
  fi
  exit 1
}

: "${CI_PROJECT_DIR:?Missing GitLab job directory}"
[[ "$CI_PROJECT_DIR" = /* && "$CI_PROJECT_DIR" != / ]] || fail "Invalid job directory"
artifacts="$CI_PROJECT_DIR/organization-rules-artifacts"
rm -rf "$artifacts"
mkdir -p "$artifacts"

: "${APPROVED_PROJECT_ID:?Set the application project ID on the runner}"
: "${APPROVED_REPOSITORY_URL:?Set the application's credential-free Git URL}"
: "${SOURCE_READ_TOKEN:?Provide read_api and read_repository access}"
: "${ORG_RULES_JOB_ROOT:?Set the runner's shared job directory}"
[[ "$APPROVED_PROJECT_ID" =~ ^[0-9]+$ ]] || fail "Invalid approved project ID"
[[ "${CI_PROJECT_ID:-}" = "$APPROVED_PROJECT_ID" ]] || fail "Unapproved application project"
[[ "${CI_MERGE_REQUEST_SOURCE_PROJECT_ID:-}" = "$APPROVED_PROJECT_ID" ]] || fail "This workflow requires a same-project merge request"
[[ "${CI_PIPELINE_SOURCE:-}" = merge_request_event ]] || fail "This workflow requires a merge-request pipeline"
[[ "${CI_COMMIT_SHA:-}" =~ ^[0-9a-f]{40,64}$ ]] || fail "Invalid candidate commit"
[[ "${CI_PIPELINE_ID:-}" =~ ^[0-9]+$ ]] || fail "Invalid pipeline ID"
[[ "$ORG_RULES_JOB_ROOT" = /* && -d "$ORG_RULES_JOB_ROOT" ]] || fail "Job root must be an existing absolute directory"

CANDIDATE=$(mktemp -d "$ORG_RULES_JOB_ROOT/candidate.XXXXXXXX")
export CANDIDATE
trap 'rm -rf "$CANDIDATE"; if [[ -n "${PROTECTED_ROOT:-}" ]]; then rm -rf "$PROTECTED_ROOT"; fi; if [[ -n "${RULES_SOURCE:-}" ]]; then rm -rf "$RULES_SOURCE"; fi' EXIT
PROTECTED_ROOT=$(mktemp -d "$ORG_RULES_JOB_ROOT/policy.XXXXXXXX")
export PROTECTED_ROOT

pipeline=$(curl --fail --silent --show-error \
  --header "PRIVATE-TOKEN: $SOURCE_READ_TOKEN" \
  "$CI_API_V4_URL/projects/$APPROVED_PROJECT_ID/pipelines/$CI_PIPELINE_ID") || fail "Cannot read the merge-request pipeline from GitLab"
[[ "$(printf '%s' "$pipeline" | jq -r .project_id)" = "$APPROVED_PROJECT_ID" ]] || fail "Pipeline belongs to another project"
[[ "$(printf '%s' "$pipeline" | jq -r .sha)" = "$CI_COMMIT_SHA" ]] || fail "Pipeline commit differs from the candidate"
[[ "$(printf '%s' "$pipeline" | jq -r .source)" = merge_request_event ]] || fail "Pipeline is not a merge-request pipeline"

export CANDIDATE_SHA="$CI_COMMIT_SHA"
install_root="${OBSTUDIO_CI_ROOT:-/opt/organization-rules}"
[[ "$install_root" = /* && "$install_root" != / ]] || fail "Studio CI installation must be an absolute directory"
export GIT_ASKPASS="$install_root/git-askpass"
export GIT_TERMINAL_PROMPT=0
git -C "$CANDIDATE" init --quiet
git -C "$CANDIDATE" remote add origin "$APPROVED_REPOSITORY_URL"
git -C "$CANDIDATE" fetch --quiet --depth=1 origin "$CANDIDATE_SHA" || fail "Cannot fetch the candidate source revision"
git -C "$CANDIDATE" checkout --quiet --detach FETCH_HEAD
chmod 755 "$CANDIDATE"

cp -a "$install_root/policy/." "$PROTECTED_ROOT/"
rules_mode="${APPROVED_RULES_MODE:-}"
[[ -z "$rules_mode" || "$rules_mode" = local || "$rules_mode" = remote ]] || fail "Rules mode must be local or remote"
if [[ -n "${APPROVED_RULES_URL:-}" ]]; then
  [[ "$rules_mode" != local ]] || fail "Choose local rules or a remote link"
  export OBSTUDIO_RULES_PROVIDER="${RULES_PROVIDER:-gitlab}"
  export OBSTUDIO_RULES_SERVER_URL="${RULES_SERVER_URL:-$CI_SERVER_URL}"
  if [[ -n "${RULES_READ_TOKEN:-}" ]]; then
    export OBSTUDIO_RULES_TOKEN="$RULES_READ_TOKEN"
    export OBSTUDIO_RULES_TOKEN_TYPE="${RULES_TOKEN_TYPE:-}"
  else
    : "${CI_JOB_TOKEN:?Provide RULES_READ_TOKEN or a GitLab job token with rules-project access}"
    export OBSTUDIO_RULES_TOKEN="$CI_JOB_TOKEN"
    export OBSTUDIO_RULES_TOKEN_TYPE=job-token
  fi
elif [[ "$rules_mode" = remote || -n "${APPROVED_RULES_BRANCH:-}" ]]; then
  [[ "$rules_mode" != local && -z "${APPROVED_RULES_COMMIT:-}" ]] || fail "Choose a rules branch or a fixed commit"
  [[ -n "${APPROVED_RULES_REPOSITORY_URL:-}" && -n "${APPROVED_RULES_BRANCH:-}" && -n "${APPROVED_RULES_PATH:-}" ]] || fail "Remote rules need repository, branch, and file path"
  RULES_SOURCE=$(mktemp -d "$ORG_RULES_JOB_ROOT/rules.XXXXXXXX")
  "$install_root/bin/obstudio" rules source --project "$RULES_SOURCE" --mode remote --repository "$APPROVED_RULES_REPOSITORY_URL" --branch "$APPROVED_RULES_BRANCH" --path "$APPROVED_RULES_PATH" >/dev/null
  "$install_root/bin/obstudio" rules resolve --project "$RULES_SOURCE" > "$RULES_SOURCE/resolved.json" || fail "Cannot load approved remote rules"
  jq -j '.yaml' "$RULES_SOURCE/resolved.json" > "$PROTECTED_ROOT/rules.yaml"
  jq '.rulesSource' "$RULES_SOURCE/resolved.json" > "$PROTECTED_ROOT/rules.yaml.source.json"
  rm -rf "$RULES_SOURCE"
  RULES_SOURCE=""
elif [[ "$rules_mode" != local && -n "${APPROVED_RULES_REPOSITORY_URL:-}${APPROVED_RULES_COMMIT:-}${APPROVED_RULES_PATH:-}" ]]; then
  [[ -n "${APPROVED_RULES_REPOSITORY_URL:-}" && -n "${APPROVED_RULES_COMMIT:-}" && -n "${APPROVED_RULES_PATH:-}" ]] || fail "Set all three approved rules repository settings"
  [[ "$APPROVED_RULES_COMMIT" =~ ^[0-9a-f]{40,64}$ ]] || fail "Approved rules require an exact repository commit"
  [[ "$APPROVED_RULES_PATH" != /* && "/$APPROVED_RULES_PATH/" != *"/../"* ]] || fail "Approved rules path must stay inside the repository"
  RULES_SOURCE=$(mktemp -d "$ORG_RULES_JOB_ROOT/rules.XXXXXXXX")
  git -C "$RULES_SOURCE" init --quiet
  git -C "$RULES_SOURCE" remote add origin "$APPROVED_RULES_REPOSITORY_URL"
  git -C "$RULES_SOURCE" fetch --quiet --depth=1 origin "$APPROVED_RULES_COMMIT" || fail "Cannot fetch the approved rules repository revision"
  [[ "$(git -C "$RULES_SOURCE" rev-parse FETCH_HEAD)" = "$APPROVED_RULES_COMMIT" ]] || fail "Fetched rules revision differs from approved revision"
  git -C "$RULES_SOURCE" show "$APPROVED_RULES_COMMIT:$APPROVED_RULES_PATH" > "$PROTECTED_ROOT/rules.yaml" || fail "Cannot read the approved rules file at the configured revision"
  rm -rf "$RULES_SOURCE"
  RULES_SOURCE=""
fi
unset SOURCE_READ_TOKEN RULES_READ_TOKEN GIT_ASKPASS GIT_TERMINAL_PROMPT
export OBSTUDIO_BIN="$install_root/bin/obstudio"
result=0
bash "$install_root/run.sh" > "$artifacts/console.txt" 2>&1 || result=$?
cp "$PROTECTED_ROOT"/otel-*.{json,md} "$artifacts/" 2>/dev/null || true
cp "$PROTECTED_ROOT"/skill-workspace/*-agent.{jsonl,txt} "$artifacts/" 2>/dev/null || true
cp "$PROTECTED_ROOT"/organization-rules-ci.{json,md} "$artifacts/" 2>/dev/null || true
if [[ -f "$artifacts/organization-rules-ci.md" ]]; then cat "$artifacts/organization-rules-ci.md"; fi
printf 'Organization rules verification exit: %s\n' "$result"
exit "$result"
