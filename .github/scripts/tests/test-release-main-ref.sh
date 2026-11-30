# shellcheck shell=bash
# The release workflows decide "is this commit on main" by the branch's full ref
# name. These tests use the real git, not the fake on PATH.

REAL_GIT="$(PATH="$(getconf PATH)" command -v git)"
WORKFLOWS_DIR="$SCRIPTS_DIR/../workflows"

# A clone whose origin has main at one commit and tags named "origin/main" and
# "main" at a commit that main does not contain. Sets ON_MAIN and OFF_MAIN.
clone_with_tags_named_like_main() {
  [[ -n "$REAL_GIT" ]] || fail "no git found on the system default PATH"
  local g="$REAL_GIT" origin="$WORK/origin"
  "$g" init -q -b main "$origin"
  "$g" -C "$origin" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m one
  ON_MAIN="$("$g" -C "$origin" rev-parse HEAD)"
  "$g" -C "$origin" checkout -q -b side
  "$g" -C "$origin" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m two
  OFF_MAIN="$("$g" -C "$origin" rev-parse HEAD)"
  "$g" -C "$origin" update-ref refs/tags/origin/main "$OFF_MAIN"
  "$g" -C "$origin" update-ref refs/tags/main "$OFF_MAIN"
  "$g" -C "$origin" checkout -q main
  "$g" clone -q "$origin" "$WORK/clone"
}

# This one records how git resolves the two names. It does not read the workflow
# files, so it passes whatever they say; the two tests below are the ones that
# pin them.
test_full_main_ref_is_the_branch_whatever_tags_exist() {
  clone_with_tags_named_like_main
  local g="$REAL_GIT"
  "$g" -C "$WORK/clone" merge-base --is-ancestor "$ON_MAIN" refs/remotes/origin/main \
    || fail "a commit on main was refused"
  if "$g" -C "$WORK/clone" merge-base --is-ancestor "$OFF_MAIN" refs/remotes/origin/main; then
    fail "a commit that is not on main was accepted"
  fi
  # Why the short name is not used: here it names the tag.
  [[ "$("$g" -C "$WORK/clone" rev-parse origin/main 2>/dev/null)" == "$OFF_MAIN" ]] \
    || fail "expected the short name to resolve to the tag in this fixture"
}

test_release_workflows_name_main_by_its_full_ref() {
  local file line
  for file in release-stable.yml dev-release.yml; do
    # shellcheck disable=SC2016
    grep -q 'merge-base --is-ancestor "\$COMMIT" refs/remotes/origin/main' "$WORKFLOWS_DIR/$file" \
      || fail "$file does not check the commit against refs/remotes/origin/main"
    while IFS= read -r line; do
      [[ "$line" =~ ^[[:space:]]*# ]] && continue
      fail "$file names main by a short ref: $line"
    done < <(grep -E '(^|[^/[:alnum:]_])origin/main' "$WORKFLOWS_DIR/$file" || true)
  done
}

# The lines of one job in a workflow file, from its key to the next job's key.
job_block() {
  awk -v job="$2" '
    $0 ~ "^  " job ":" { inside = 1; next }
    inside && /^  [^ #]/ { inside = 0 }
    inside
  ' "$1"
}

# The check's own commands, not only its step name: an earlier job runs the same
# ancestry test, so the whole file would still match with this step emptied.
test_stable_cdn_publish_runs_the_main_check_itself() {
  local block
  block="$(job_block "$WORKFLOWS_DIR/release-stable.yml" publish-cdn)"
  [[ -n "$block" ]] || fail "release-stable.yml has no publish-cdn job"
  grep -qF "git fetch --no-tags --depth=2147483647 origin '+refs/heads/main:refs/remotes/origin/main'" <<<"$block" \
    || fail "publish-cdn does not fetch main into refs/remotes/origin/main at full depth"
  # shellcheck disable=SC2016
  grep -qF 'if ! git merge-base --is-ancestor "$COMMIT" refs/remotes/origin/main; then' <<<"$block" \
    || fail "publish-cdn does not check the built commit against refs/remotes/origin/main"
}

test_stable_cdn_publish_checks_main_before_aws_credentials() {
  local file="$WORKFLOWS_DIR/release-stable.yml" check creds
  check="$(grep -n 'name: Check the built commit is on main' "$file" | cut -d: -f1)"
  creds="$(grep -n 'name: Configure AWS credentials' "$file" | cut -d: -f1)"
  [[ -n "$check" && -n "$creds" && "$check" -lt "$creds" ]] \
    || fail "publish-cdn does not check the built commit before it takes AWS credentials"
}
