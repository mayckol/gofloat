#!/usr/bin/env bash
# Exercise the demo-key and catalog checks with controlled database and HTTP responses.
source "$(dirname "${BASH_SOURCE[0]}")/smoke.sh"

psql_value() {
  local flags=$fixture_state_before
  if (( requests > 0 )); then
    flags=$fixture_state_after
  fi
  printf '2027-03-01 12:30:00|%s\n' "$flags"
}

req() {
  expect_eq "request method and path" "$1 $2" "GET /api/v1/ping"
  STATUS=${responses[requests]:-unexpected}
  requests=$(( requests + 1 ))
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

# Let poll retry immediately when a replica still has the old snapshot.
sleep() { :; }
now_ms() { echo "$(( requests * 500 ))"; }

while IFS=' ' read -r name fixture_state_before fixture_state_after statuses expected; do
  requests=0
  IFS=',' read -ra responses <<< "$statuses"
  if [[ $expected == reject:* ]]; then
    if output=$(tc11_demo_admin_key 2>&1); then
      fail "$name" "check passed" "check failed"
    fi
    [[ $output == *"${expected#reject:}"* ]] || fail "$name" "$output" "the expected failure"
    continue
  fi
  tc11_demo_admin_key
  expect_eq "$name request count" "$requests" "$expected"
done <<'CASES'
usable f|f|f f|f|f 404 1
expired t|f|f t|f|f 401,401 2
revoked f|t|f f|t|f 404,401,404,401,401,401,401 7
disabled_during_ping f|f|f f|f|t 404,404,401,401,401,401 6
crossing_404 f|f|f t|f|f 404,401 2
crossing_401 f|f|f t|f|f 401,401 2
crossing_bad_retry f|f|f t|f|f 404,404 reject:response status:
usable_401 f|f|f f|f|f 401 reject:response status:
expired_404 t|t|f t|t|f 404,401 reject:response status:
revoked_bad_retry f|t|f f|t|f 401,401,401,401,404 reject:demo admin key retry on both replicas:
CASES

psql_value() {
  fail "catalog database lookup" "a query" "only an HTTP request"
}

req() {
  expect_eq "catalog request method and path" "$1 $2" "GET /api/v1/logistics-sites/BRSSZ"
  STATUS=$logistics_site_status
  printf '%s\n' "$logistics_site_body" > "$WORK/resp.b"
}

for SMOKE_VOLUME in fresh-volume retained-volume; do
  while IFS='|' read -r name logistics_site_status logistics_site_body failure; do
    if [[ -z $failure ]]; then
      tc14_logistics_sites_catalog
      continue
    fi
    if output=$(tc14_logistics_sites_catalog 2>&1); then
      fail "$SMOKE_VOLUME $name" "check passed" "check failed"
    fi
    [[ $output == *"$failure"* ]] || fail "$SMOKE_VOLUME $name" "$output" "the expected failure"
  done <<'CASES'
seeded|200|{"code":"BRSSZ","name":"Santos","deactivated_at":null}|
renamed|200|{"code":"BRSSZ","name":"Renamed Santos","deactivated_at":null}|logistics site code, name and active state:
deactivated|404|{"code":"logistics_site.not_found"}|GET /api/v1/logistics-sites/BRSSZ status:
inactive response|200|{"code":"BRSSZ","name":"Santos","deactivated_at":"2027-03-01T12:00:00Z"}|logistics site code, name and active state:
CASES
done

check "CI reports which observations a Compose failure prevented"
ci_smoke_step=$(awk '
  /^      - name: Smoke tests on fresh and retained PostgreSQL volumes$/ { step=1 }
  step && /^        run: \|$/ { body=1; next }
  body && /^      [^ ]/ { exit }
  body { print substr($0, 11) }
' .github/workflows/ci.yml)

fixture_make() {
  echo "fixture output containing test-secret"
  case "$scenario:$volume:$1" in
    startup:fresh-volume:docker-run) return 27 ;;
    shutdown:retained-volume:docker-down) return 43 ;;
    restart:retained-volume:docker-run) return 39 ;;
  esac
}

fixture_smoke() {
  printf '%s\n' "fixture ran smoke for $SMOKE_VOLUME" \
    '   GET /api/v1/logistics-sites/BRSSZ: 200 ["BRSSZ","Santos",true]' \
    '   demo admin key expires_at: 2027-03-01 12:30:00 UTC (expired: f)' \
    '   demo admin key ping: 404 route.not_found'
}

while IFS='|' read -r scenario affected_volume want_status make_report; do
  status=0
  output=$(RUNNER_TEMP="$WORK" REDACT_API_KEYS='s/test-secret/[redacted API key]/g' \
    bash -eo pipefail -c "$(declare -f fixture_make fixture_smoke)
      scenario=$scenario
      make() { fixture_make \"\$@\"; }
      bash() { fixture_smoke; }
      $ci_smoke_step" 2>&1) || status=$?
  expect_eq "$scenario $affected_volume exit status" "$status" "$want_status"
  [[ $output != *test-secret* && $output != *"fixture ran smoke for $affected_volume"* ]] \
    || fail "$scenario $affected_volume" "an unredacted diagnostic or a smoke invocation" "a redacted failure report and skipped smoke"
  for line in "$make_report" \
    "Smoke tests ($affected_volume) exit status: unreached" \
    "   GET /api/v1/logistics-sites/BRSSZ: unreached" \
    "   demo admin key expires_at: unreached (expired: unreached)" \
    "   demo admin key ping: unreached" \
    "   demo admin key ping retry: unreached"; do
    grep -Fxq -- "$line" <<< "$output" || fail "CI failure report" "$output" "a line with '$line'"
  done
  expect_eq "last CI report line" "${output##*$'\n'}" "::endgroup::"
done <<'CASES'
startup|fresh-volume|27|Start stack (fresh-volume) exit status: 27
shutdown|retained-volume|43|Stop after fresh-volume smoke exit status: 43
restart|retained-volume|39|Start stack (retained-volume) exit status: 39
CASES
