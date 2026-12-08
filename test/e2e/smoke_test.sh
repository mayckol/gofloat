#!/usr/bin/env bash
# Exercise the demo-key check with a controlled database clock and ping responses.
source "$(dirname "${BASH_SOURCE[0]}")/smoke.sh"

psql_value() {
  local flags=$fixture_state_before
  if (( requests > 0 )); then
    flags=$fixture_state_after
  fi
  printf '2027-03-01 12:30:00|%s\n' "$flags"
}

req() {
  requests=$(( requests + 1 ))
  expect_eq "request method and path" "$1 $2" "GET /api/v1/ping"
  STATUS=$retry
  if (( requests == 1 )); then
    STATUS=$first
  fi
  local title=Unauthorized code=auth.unauthenticated detail='Authentication is required.'
  if [[ $STATUS == 404 ]]; then
    title='Not Found'
    code=route.not_found
    detail='Route not found.'
  fi
  printf 'Content-Type: application/problem+json\nX-Request-ID: smoke-test\n' > "$WORK/resp.h"
  jq -nc --arg title "$title" --arg code "$code" --arg detail "$detail" --argjson status "$STATUS" \
    '{type: "about:blank", title: $title, status: $status, detail: $detail, code: $code, request_id: "smoke-test"}' > "$WORK/resp.b"
}

while IFS=' ' read -r name fixture_state_before fixture_state_after first retry expected; do
  requests=0
  if [[ $expected == reject ]]; then
    if output=$(tc11_demo_admin_key 2>&1); then
      fail "$name" "check passed" "check failed"
    fi
    [[ $output == *'response status:'* ]] || fail "$name" "$output" "an unexpected response status"
    continue
  fi
  tc11_demo_admin_key
  expect_eq "$name request count" "$requests" "$expected"
done <<'CASES'
usable f|f|f f|f|f 404 401 1
expired t|f|f t|f|f 401 401 2
revoked f|t|f f|t|f 401 401 2
disabled f|f|t f|f|t 401 401 2
crossing_404 f|f|f t|f|f 404 401 2
crossing_401 f|f|f t|f|f 401 401 2
crossing_bad_retry f|f|f t|f|f 404 404 reject
usable_401 f|f|f f|f|f 401 401 reject
expired_404 t|f|f t|f|f 404 401 reject
CASES
