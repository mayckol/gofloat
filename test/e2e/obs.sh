#!/usr/bin/env bash
# End-to-end check of the obs stack: one request through nginx, followed to its api log line, its trace in
# Jaeger, the Prometheus targets and the Grafana "API overview" dashboard.
#
# Start the stack first with `make docker-run-obs`, then run `bash test/e2e/obs.sh`, and finish with
# `make docker-down`. It needs only curl, jq and docker compose, and takes under a minute.
# It stops at the first failed check and says which check, what it got and what it wanted.

set -euo pipefail

(( BASH_VERSINFO[0] >= 5 )) || { echo "obs.sh needs bash 5 or newer" >&2; exit 1; }

export LC_ALL=C
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

BASE=http://localhost:8080
WORK=$(mktemp -d)
TC=startup
failure_reported=0

# --- copies of fail, expect_eq, check, now_ms, poll and random_alnum from test/e2e/smoke.sh: change both files together ---

# fail WHAT GOT WANT stops the whole run at the first failed check.
fail() {
  failure_reported=1
  echo "FAIL $TC: $1: got $2, want $3" >&2
  exit 1
}

expect_eq() {
  [[ $2 == "$3" ]] || fail "$1" "\"$2\"" "\"$3\""
}

check() {
  TC=$1
  echo "-- $1"
}

on_exit() {
  local status=$1 command=$2
  if (( status != 0 && failure_reported == 0 )); then
    echo "FAIL $TC: unexpected error: '$command' exited with $status" >&2
  fi
  rm -rf "$WORK"
}
trap 'on_exit $? "$BASH_COMMAND"' EXIT

now_ms() {
  echo $(( ${EPOCHREALTIME/./} / 1000 ))
}

# poll SECONDS INTERVAL COMMAND... runs COMMAND every INTERVAL seconds until it succeeds,
# and returns 1 when SECONDS have passed.
poll() {
  local seconds=$1 interval=$2
  shift 2
  local deadline=$(( $(now_ms) + seconds * 1000 ))
  until "$@"; do
    (( $(now_ms) < deadline )) || return 1
    sleep "$interval"
  done
}

random_alnum() {
  local length=$1 out=""
  while (( ${#out} < length )); do
    out+=$(head -c 256 /dev/urandom | tr -dc 'A-Za-z0-9')
  done
  echo "${out:0:length}"
}

# --- the obs pages ---

# published_url NAME SERVICE PORT sets the variable NAME to the URL of the service's published port,
# which must be on the host loopback only.
published_url() {
  local address
  address=$(docker compose port "$2" "$3" 2> /dev/null || true)
  [[ $address =~ ^127\.0\.0\.1:[0-9]+$ ]] \
    || fail "output of docker compose port $2 $3" "\"$address\"" "127.0.0.1:<port> (is the stack up with make docker-run-obs?)"
  printf -v "$1" 'http://%s' "$address"
}

tc17_obs_pages_on_loopback() {
  check "TC-17a Jaeger, Prometheus and Grafana are published on the host loopback"
  published_url JAEGER jaeger 16686
  published_url PROMETHEUS prometheus 9090
  published_url GRAFANA grafana 3000
}

# --- one request, followed through the stack ---

# api_trace_id REQUEST_ID sets TRACE_ID from the access line ("request") of api-1 or api-2 with that request_id.
api_trace_id() {
  TRACE_ID=$(docker compose logs --no-log-prefix api-1 api-2 2> /dev/null \
    | jq -nRr --arg id "$1" 'first(inputs | fromjson? | select(.msg == "request" and .request_id == $id) | .trace_id // empty)')
  [[ -n $TRACE_ID ]]
}

tc17_request_logged_with_trace() {
  check "TC-17b one request through nginx gets a trace_id on its api access line"
  local request_id path status
  request_id="obs-$(random_alnum 12)"
  path="/api/v1/obs-$(random_alnum 12)"
  status=$(curl -s --max-time 10 -o /dev/null -w '%{http_code}' -H "X-Request-ID: $request_id" "$BASE$path") \
    || fail "GET $path through nginx" "curl exit code $?" "an answer"
  expect_eq "status of GET $path with no key (an unknown /api/v1 path)" "$status" 401
  poll 5 0.25 api_trace_id "$request_id" \
    || fail "api-1 and api-2 logs" "no access line with request_id $request_id and a trace_id" "one"
  [[ $TRACE_ID =~ ^[0-9a-f]{32}$ ]] || fail "trace_id of the access line" "\"$TRACE_ID\"" "32 lowercase hex characters"
}

jaeger_has_span() {
  curl -s --max-time 5 "$JAEGER/api/traces/$TRACE_ID" > "$WORK/trace.json" || return 1
  jq -e '.data[]? as $trace | $trace.spans[]
    | select(.operationName == "GET /api/v1/*" and $trace.processes[.processID].serviceName == "api")' \
    "$WORK/trace.json" > /dev/null 2>&1
}

tc17_trace_in_jaeger() {
  check "TC-17c Jaeger serves the trace with span 'GET /api/v1/*' of service api within 20 s"
  poll 20 1 jaeger_has_span \
    || fail "Jaeger /api/traces/$TRACE_ID after 20 s" "$(head -c 300 "$WORK/trace.json")" "a span 'GET /api/v1/*' of service api"
}

# target_is_up INSTANCE: Prometheus has an active target INSTANCE whose last scrape succeeded.
target_is_up() {
  curl -s --max-time 5 "$PROMETHEUS/api/v1/targets?state=active" > "$WORK/targets.json" || return 1
  jq -e --arg instance "$1" 'any(.data.activeTargets[]; .labels.instance == $instance and .health == "up")' \
    "$WORK/targets.json" > /dev/null 2>&1
}

tc17_prometheus_targets_up() {
  check "TC-17d Prometheus scrapes api-1 and api-2"
  local instance
  for instance in api-1:9464 api-2:9464; do
    poll 20 1 target_is_up "$instance" \
      || fail "Prometheus target $instance after 20 s" \
        "$(jq -c '[.data.activeTargets[]? | {instance: .labels.instance, health, lastError}]' "$WORK/targets.json" 2> /dev/null || head -c 300 "$WORK/targets.json")" \
        "health up"
  done
}

# requests_since_start_at_least_one runs the panel's query through the panel's own Grafana datasource.
requests_since_start_at_least_one() {
  curl -s --max-time 5 -G --data-urlencode "query=$PANEL_EXPR" \
    "$GRAFANA/api/datasources/proxy/uid/$PANEL_DATASOURCE/api/v1/query" > "$WORK/query.json" || return 1
  jq -e '(.data.result[0].value[1] // "0" | tonumber) >= 1' "$WORK/query.json" > /dev/null 2>&1
}

tc17_grafana_dashboard() {
  check "TC-17e Grafana serves the API overview dashboard anonymously, and 'Requests since start' is at least 1"
  local status
  status=$(curl -s --max-time 10 -o "$WORK/dashboard.json" -w '%{http_code}' "$GRAFANA/api/dashboards/uid/api-overview") \
    || fail "GET /api/dashboards/uid/api-overview" "curl exit code $?" "an answer"
  expect_eq "status of GET /api/dashboards/uid/api-overview with no credentials" "$status" 200
  expect_eq "dashboard title" "$(jq -r .dashboard.title "$WORK/dashboard.json")" "API overview"

  local panel='first(.dashboard | .. | objects | select(.title == "Requests since start"))'
  PANEL_EXPR=$(jq -r "$panel | .targets[0].expr // empty" "$WORK/dashboard.json")
  PANEL_DATASOURCE=$(jq -r "$panel | .targets[0].datasource.uid // .datasource.uid // empty" "$WORK/dashboard.json")
  [[ -n $PANEL_EXPR && -n $PANEL_DATASOURCE ]] \
    || fail "panel 'Requests since start'" "expr \"$PANEL_EXPR\", datasource uid \"$PANEL_DATASOURCE\"" "a query and a datasource uid"
  poll 20 1 requests_since_start_at_least_one \
    || fail "'Requests since start' ($PANEL_EXPR) through datasource $PANEL_DATASOURCE after 20 s" \
      "$(head -c 300 "$WORK/query.json")" "a value of at least 1"
}

# --- run order ---

tc17_obs_pages_on_loopback
tc17_request_logged_with_trace
tc17_trace_in_jaeger
tc17_prometheus_targets_up
tc17_grafana_dashboard

echo "all checks passed"
