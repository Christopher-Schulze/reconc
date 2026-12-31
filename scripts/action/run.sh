#!/usr/bin/env bash
# Runs the GitHub Action: verified binary, `reconc ci`, annotations, summary.
# Every event value arrives through the environment and is used as data only.
# Compatible with the Bash 3.2 of macOS runners.
set -euo pipefail

readonly repository="Christopher-Schulze/reconc"
readonly release_base="${RECONC_RELEASE_BASE:-https://github.com/$repository/releases/download}"
work="$(mktemp -d "${RUNNER_TEMP:-/tmp}/reconc-action.XXXXXX")"
readonly work

escape_data() {
  local value=$1
  value=${value//'%'/%25}
  value=${value//$'\r'/%0D}
  printf '%s' "${value//$'\n'/%0A}"
}

fail() {
  printf '::error title=Reconc::%s\n' "$(escape_data "$1")" >&2
  exit 1
}

flag() {
  case "$2" in
    true|false) printf '%s' "$2" ;;
    *) fail "input $1 must be true or false" ;;
  esac
}

fetch() {
  curl -fsSL --proto '=https,file' --tlsv1.2 --retry 2 --max-filesize "$3" -o "$2" "$1"
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d ' ' -f 1
}

# release_version prints the wanted version without the tag prefix.
release_version() {
  local version=${RECONC_INPUT_VERSION#reconc-v}
  if [ -z "$version" ]; then
    case "${RECONC_ACTION_REF:-}" in
      reconc-v*) version=${RECONC_ACTION_REF#reconc-v} ;;
      *)
        version=$(curl -fsSL --proto '=https' --tlsv1.2 --retry 2 -o /dev/null -w '%{url_effective}' \
          "https://github.com/$repository/releases/latest") || fail "the latest Reconc release could not be found; set version"
        version=${version##*/reconc-v}
        ;;
    esac
  fi
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || fail "\"$version\" is no Reconc version"
  printf '%s' "$version"
}

# install_reconc sets reconc to a binary with a verified checksum.
install_reconc() {
  local version=$1 os arch asset cache expected
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "this action supports Linux and macOS runners, not $(uname -s)" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) fail "there is no Reconc release for $(uname -m)" ;;
  esac
  asset="reconc-$version-$os-$arch"
  cache="${RUNNER_TOOL_CACHE:-$work}/reconc/$version/$arch"
  reconc="$cache/reconc"
  if [ -f "$reconc" ] && [ -f "$cache/sha256" ] && [ "$(sha256 "$reconc")" = "$(cat "$cache/sha256")" ]; then
    return
  fi
  fetch "$release_base/reconc-v$version/SHA256SUMS" "$work/SHA256SUMS" 2097152 \
    || fail "Reconc $version has no release at $release_base"
  expected=$(awk -v name="$asset" '$2 == name || $2 == "*" name { print $1 }' "$work/SHA256SUMS")
  [[ $expected =~ ^[0-9a-f]{64}$ ]] || fail "SHA256SUMS of Reconc $version has no single entry for $asset"
  fetch "$release_base/reconc-v$version/$asset" "$work/reconc" 268435456 || fail "the download of $asset failed"
  [ "$(sha256 "$work/reconc")" = "$expected" ] || fail "the checksum of $asset does not match SHA256SUMS; nothing was run"
  chmod +x "$work/reconc"
  mkdir -p "$cache"
  mv -f "$work/reconc" "$reconc"
  printf '%s\n' "$expected" > "$cache/sha256"
}

# commit prints the commit of a ref and fetches it if the clone lacks it.
commit() {
  git rev-parse --quiet --verify --end-of-options "$1^{commit}" && return
  case "$1" in -*) return 1 ;; esac
  git fetch --quiet --no-tags --depth=1 origin "$1" 2>/dev/null || return 1
  git rev-parse --quiet --verify "FETCH_HEAD^{commit}"
}

synthetic_commit() {
  GIT_AUTHOR_NAME=reconc GIT_AUTHOR_EMAIL=reconc@localhost GIT_AUTHOR_DATE='@0 +0000' \
    GIT_COMMITTER_NAME=reconc GIT_COMMITTER_EMAIL=reconc@localhost GIT_COMMITTER_DATE='@0 +0000' \
    git commit-tree "$@" -m reconc
}

# choose_range sets base and head to two commits whose common ancestor is base.
# A shallow clone lacks the history between them. An unreferenced commit with
# the tree of head and the parent base has the same difference without it.
choose_range() {
  local wanted=$RECONC_INPUT_BASE ancestor parents
  head=$(commit "${RECONC_INPUT_HEAD:-HEAD}") || fail "head \"$RECONC_INPUT_HEAD\" is no commit of this repository"
  if [ -z "$wanted" ] && [ -n "$RECONC_EVENT_PR_BASE$RECONC_EVENT_QUEUE_BASE" ]; then
    wanted=${RECONC_EVENT_PR_BASE:-$RECONC_EVENT_QUEUE_BASE}
    # The merge commit GitHub makes has the current base as first parent and the
    # head of the pull request as second one. A branch that merged its base
    # itself also ends in a merge commit, and its first parent is no base.
    parents=$(git cat-file commit "$head" | sed '/^$/q' | sed -n 's/^parent //p' | tr '\n' ' ')
    if [ "$parents" = "$wanted ${parents#* }" ] || [ -n "$RECONC_EVENT_PR_HEAD" ] && [ "$parents" = "${parents%% *} $RECONC_EVENT_PR_HEAD " ]; then
      wanted=${parents%% *}
      base=$(commit "$wanted") || fail "the base commit $wanted could not be fetched"
      head=$(synthetic_commit "$head^{tree}" -p "$base")
      return
    fi
  fi
  if [ -z "$wanted" ]; then
    wanted=$RECONC_EVENT_BEFORE
    if [ -z "${wanted//0/}" ]; then
      # A new branch or another event: judge the checked-out commit alone.
      wanted=$(git cat-file commit "$head" | sed '/^$/q' | sed -n 's/^parent //p' | head -n 1)
    fi
    if [ -z "$wanted" ]; then
      base=$(synthetic_commit "$(git hash-object -t tree -w /dev/null)")
    else
      base=$(commit "$wanted") || fail "the base commit $wanted could not be fetched; set base"
    fi
    head=$(synthetic_commit "$head^{tree}" -p "$base")
    return
  fi
  base=$(commit "$wanted") || fail "base \"$wanted\" is no commit of this repository"
  if ! ancestor=$(git merge-base "$base" "$head"); then
    git fetch --quiet --no-tags --unshallow origin "$base" "$head" 2>/dev/null || true
    ancestor=$(git merge-base "$base" "$head") || fail "base and head have no common commit; use fetch-depth: 0"
  fi
  base=$ancestor
}

# evaluate writes the report of the current evidence.
evaluate() {
  local code=0
  "$reconc" ci . --base "$base" --head "$head" ${evidence[@]+"${evidence[@]}"} --json > "$report" 2> "$work/error" || code=$?
  if [ "$code" -ne 0 ] && [ "$code" -ne 2 ] || ! jq -e .report "$report" >/dev/null 2>&1; then
    cat "$work/error" >&2
    fail "$(head -c 2000 "$work/error")"
  fi
}

# run_required runs the required commands. The commands of one rule are
# spellings of the same test, so another one is tried only if the first could
# not start: a second run must not turn a failed test into a passed one.
run_required() {
  local command code token
  printf '[]' > "$work/tried"
  printf '[]' > "$work/failed"
  while command=$(jq -er --slurpfile tried "$work/tried" --slurpfile failed "$work/failed" \
    'first(.report.violations[] | (.required_commands // [])
      | select(any(.[]; . as $c | $failed[0] | index($c)) | not)
      | .[] | select(. as $c | $tried[0] | index($c) | not))' "$report"); do
    jq -c --arg command "$command" '. + [$command]' "$work/tried" > "$work/next"
    mv -f "$work/next" "$work/tried"
    printf '::group::Reconc runs: %s\n' "$(escape_data "$command")"
    # Test output must not be read as a workflow command.
    token="reconc-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
    printf '::stop-commands::%s\n' "$token"
    code=0
    "$reconc" exec . --shell -- "$command" || code=$?
    printf '\n::%s::\n::endgroup::\n' "$token"
    if [ "$code" -eq 0 ]; then
      evidence+=(--command-success "$command")
    else
      evidence+=(--command-failure "$command")
      if [ "$code" -ne 126 ] && [ "$code" -ne 127 ]; then
        jq -c --arg command "$command" '. + [$command]' "$work/failed" > "$work/next"
        mv -f "$work/next" "$work/failed"
      fi
    fi
    evaluate
  done
}

# compare_failures asks for every failed command which of its failing tests
# failed at the base as well. It explains the result and never changes it.
compare_failures() {
  local command code left item token event=() end=$((SECONDS + FAILURE_MINUTES * 60))
  # The binary reads the description from the event file. An older release has no such flag.
  # Read all help lines. With pipefail, an early grep exit can make a supported flag look absent.
  if [ -n "$RECONC_EVENT_PR_BASE" ] && [ -f "${GITHUB_EVENT_PATH:-}" ] && "$reconc" failures --help 2>/dev/null | grep -F -- --event > /dev/null; then
    event=(--event "$GITHUB_EVENT_PATH")
  fi
  failures="$work/failures.json"
  printf '[]' > "$failures"
  while IFS= read -r command; do
    left=$((end - SECONDS))
    code=0
    : > "$work/error"
    if [ "$left" -lt 1 ]; then
      code=1
      printf 'the time limit of %s minutes was used up before' "$FAILURE_MINUTES" > "$work/error"
    else
      printf '::group::Reconc compares the failing tests with the base: %s\n' "$(escape_data "$command")"
      token="reconc-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
      printf '::stop-commands::%s\n' "$token"
      "$reconc" failures . --base "$base" --command "$command" --budget "${left}s" ${event[@]+"${event[@]}"} --json > "$work/item" 2> "$work/error" || code=$?
      printf '\n::%s::\n::endgroup::\n' "$token"
    fi
    if { [ "$code" -eq 0 ] || [ "$code" -eq 2 ]; } && jq -e .tests "$work/item" > /dev/null 2>&1; then
      item=$work/item
    else
      item=$work/unknown
      jq -n --arg command "$command" --rawfile error "$work/error" \
        '{command: $command, tests: [], gaps: [], error: ($error | .[0:500])}' > "$item"
    fi
    jq -c --slurpfile item "$item" '. + $item' "$failures" > "$work/next"
    mv -f "$work/next" "$failures"
  done < <(jq -r '.[] | select(contains("\n") | not)' "$work/failed")
}

[ -f .reconc/policy.lock.json ] \
  || fail "this checkout has no .reconc/policy.lock.json. Run \`reconc init\` or \`reconc refresh .\` and commit the file."
RUN_TESTS=$(flag run-tests "$RECONC_INPUT_RUN_TESTS")
STRICT=$(flag strict "$RECONC_INPUT_STRICT")
SUMMARY=$(flag summary "$RECONC_INPUT_SUMMARY")
ATTEST=$(flag attest "$RECONC_INPUT_ATTEST")
FAILURE_MINUTES=${RECONC_INPUT_FAILURE_MINUTES:-5}
[[ $FAILURE_MINUTES =~ ^[0-9]{1,3}$ ]] || fail "input failure-minutes must be a number of minutes"
FAILURE_MINUTES=$((10#$FAILURE_MINUTES))
version=$(release_version)
install_reconc "$version"
choose_range

evidence=()
report="$work/report.json"
statement=""
failures=""
printf '[]' > "$work/tried"
evaluate
if [ "$RUN_TESTS" = true ]; then
  [ "$(git rev-parse 'HEAD^{tree}')" = "$(git rev-parse "$head^{tree}")" ] \
    || fail "run-tests would test the checked-out commit, not head. Check out head, or leave out one of the two inputs."
  run_required
  if [ "$FAILURE_MINUTES" -gt 0 ] && jq -e 'length > 0' "$work/failed" > /dev/null; then
    compare_failures
  fi
fi

# One rule, one state. Session evidence does not exist in CI, so a rule that
# only lacks it was not checked here. A composite rule names its failed checks.
jq -c --slurpfile tried "$work/tried" '
  def needs_session: IN("require_read", "require_command", "require_command_success", "require_claim");
  [.report.violations[]
    | (.required_commands // []) as $commands
    | (.mode == "block" or .mode == "fix") as $blocking
    | [(.explanation // "") | scan("check #[0-9]+ ([a-z_]+)")[0]] as $checks
    | (if .kind == "all_of" then ($checks | length > 0) and all($checks[]; needs_session)
       elif .kind == "any_of" then any($checks[]; needs_session)
       elif .kind == "require_assurance" then $commands | length > 0
       else .kind | needs_session end) as $session
    | {rule: .rule_id, message, path: (.matched_paths[0] // ""), command: ($commands[0] // ""),
       state: (if $session and ($commands | any(. as $c | $tried[0] | index($c))) then "failed"
               elif $session then "unchecked"
               else "violated" end)}
    | if .state != "unchecked" and ($blocking | not) then .state = "warning" else . end]' "$report" > "$work/rules"
decision=$(jq -r '
  if any(.state == "violated" or .state == "failed") then "block"
  elif any(.state == "unchecked") then "unchecked"
  elif any(.state == "warning") then "warn"
  else "pass" end' "$work/rules")

if [ "$ATTEST" = true ]; then
  statement="$work/statement.json"
  code=0
  "$reconc" ci . --base "$base" --head "$head" ${evidence[@]+"${evidence[@]}"} --format in-toto > "$statement" 2> "$work/error" || code=$?
  if [ "$code" -ne 0 ] && [ "$code" -ne 2 ] || [ ! -s "$statement" ]; then
    fail "the in-toto statement could not be written: $(head -c 1000 "$work/error")"
  fi
fi

headline=$(jq -r --arg decision "$decision" '
  def rules(n): if n == 1 then "1 rule" else "\(n) rules" end;
  (map(select(.state == "violated" or .state == "failed")) | length) as $blocked
  | (map(select(.state == "unchecked")) | length) as $unchecked
  | (map(select(.state == "warning")) | length) as $warned
  | [if $blocked > 0 then "blocked by \(rules($blocked))" else "passed" end,
     (select($warned > 0) | "\(rules($warned)) with a warning"),
     (select($unchecked > 0) | "\(rules($unchecked)) not checked here")]
  | "Reconc: " + join(", ")' "$work/rules")
printf '%s\n' "$headline"

jq -r '
  def data: gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A");
  def property: data | gsub(":"; "%3A") | gsub(","; "%2C");
  .[] | (if .state == "violated" or .state == "failed" then "error" else "warning" end) as $level
  | ({violated: "", warning: "", failed: "The required command failed. ", unchecked: "Not checked here: CI cannot see the agent session. "}[.state]) as $note
  | "::\($level) \(if .path == "" then "" else "file=\(.path | property)," end)title=\("Reconc: " + .rule | property)::"
    + ($note + .message + (if .command == "" then "" else "\nCommand: " + .command end) | data)' "$work/rules"

if [ "$SUMMARY" = true ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  jq -r --arg headline "$headline" --arg version "$version" --arg tests "$RUN_TESTS" '
    def cell: gsub("&"; "&amp;") | gsub("<"; "&lt;") | gsub(">"; "&gt;") | gsub("[\r\n]+"; " ")
      | gsub("\\|"; "&#124;") | gsub("`"; "&#96;") | gsub("\\["; "&#91;") | gsub("\\*"; "&#42;") | gsub("_"; "&#95;") | gsub("@"; "&#64;") | gsub("\\\\"; "&#92;");
    def code: if . == "" then "" else "<code>" + cell + "</code>" end;
    "**\($headline)**\n",
    (if length > 0 then "| Rule | State | Missing proof | Command |\n|---|---|---|---|" else empty end),
    (.[] | "| \(.rule | code) | \({violated: "violated", failed: "command failed", warning: "warning", unchecked: "not checked here"}[.state]) | \(.message | cell) | \(.command | code) |"),
    (if any(.state == "unchecked") then
      "\nCI cannot see what an agent read, ran, or confirmed in its session."
      + (if $tests == "false" and any(.state == "unchecked" and .command != "") then " With `run-tests: true` the required commands run here." else "" end)
      else empty end),
    empty' "$work/rules" >> "$GITHUB_STEP_SUMMARY"
  if [ -n "$failures" ]; then
    jq -r '
      def cell: gsub("&"; "&amp;") | gsub("<"; "&lt;") | gsub(">"; "&gt;") | gsub("[[:cntrl:]]+"; " ")
        | gsub("\\|"; "&#124;") | gsub("`"; "&#96;") | gsub("\\["; "&#91;") | gsub("\\*"; "&#42;") | gsub("_"; "&#95;") | gsub("@"; "&#64;") | gsub("~"; "&#126;") | gsub("://"; "&#58;//") | gsub("\\\\"; "&#92;");
      def code: if . == "" then "" else "<code>" + cell + "</code>" end;
      def answer: if .match == "same" and (.moved_lines // 0) > 0 then "same failure, \(.moved_lines) line\(if .moved_lines == 1 then "" else "s" end) moved"
        elif .match == "same" then "failed before too, same message"
        elif .repeats then .reason | cell
        elif .before == "passed" then "**new**, passed before"
        elif .before == "not_failed" then "**new**, did not fail before"
        elif .match == "different" then "failed before, with another message"
        elif .before == "not_run" and (.reason // "" | startswith("new test")) then "**new** test, not present before"
        else "cannot tell: " + (.reason // "not compared" | if . == "" then "not compared" else . end | cell) end;
      def entry: if .entry == "entered" then "enters " + (.observation | cell)
        elif .entry == "not_seen" then .observation | cell
        else "entry unknown: " + (.observation | cell) end;
      .[]
      | "\nFailing tests of \(.command | code)\(if .error then "" else ", compared with \(.base[0:12] | code)" end)\n",
        (if .error then "Could not compare: \(.error | cell)"
         elif (.tests | length) == 0 then "Could not compare: \((.gaps[0] // "the command names no failing test") | cell)."
           + (if .stopped then " The command stopped before the first test: \(.stopped | cell)" else "" end)
         else "| Test | Before this change | Changed code | First line |\n|---|---|---|---|",
           (.tests[:50][] | "| \(.id | code) | \(answer) | \(entry) | \(.line // "" | code) |"),
           (if (.tests | length) > 50 then "\n\(.tests | length - 50) more tests are in the JSON answer." else empty end),
           (if .description then "\n\(.description.text | cell)" else empty end),
           (.gaps[] | "\nCannot tell: \(cell)."),
           (if (.unmeasured | length) > 0 then "\nNot measured: \(.unmeasured[:10] | map(code) | join(", "))\(if (.unmeasured | length) > 10 then " and \(.unmeasured | length - 10) more" else "" end)." else empty end)
         end)' "$failures" >> "$GITHUB_STEP_SUMMARY"
    printf '\nThe comparison explains the failure and does not change the result.\n' >> "$GITHUB_STEP_SUMMARY"
  fi
  printf '\nReconc %s\n' "$version" >> "$GITHUB_STEP_SUMMARY"
fi

if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    printf 'decision=%s\n' "$decision"
    printf 'violations=%s\n' "$(jq '[.[] | select(.state != "unchecked")] | length' "$work/rules")"
    printf 'report-path=%s\n' "$report"
    printf 'failures-path=%s\n' "$failures"
    printf 'statement-path=%s\n' "$statement"
  } >> "$GITHUB_OUTPUT"
fi

case "$decision" in
  block) exit 1 ;;
  warn|unchecked) [ "$STRICT" = false ] || exit 1 ;;
esac
