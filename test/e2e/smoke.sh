#!/usr/bin/env bash
# End-to-end smoke test of the compose stack: nginx in front of api-1 and api-2.
#
# Start the stack first with `make docker-run`, then run `bash test/e2e/smoke.sh`.
# Set SMOKE_VOLUME=retained-volume when rerunning with an existing PostgreSQL volume.
# TC-22 checks the start order (migrate, then seed, then the APIs), so start from a stopped stack
# (`make docker-down` first): a second `make docker-run` on a running stack re-runs the one-shots after the APIs.
# It needs only curl, jq and docker compose, and takes about 3 minutes.
# It stops at the first failed check and says which check, what it got and what it wanted.
# It ends with api-1 and api-2 stopped, so finish with `make docker-down`.
# It makes its own admin client and key with the make targets, and leaves them in the dev database:
# records are never deleted, so each run adds one disabled smoke-* client and one revoked key.
#
# nginx allows 100 req/s with a burst of 200 per IP, and 20 req/s with a burst of 40 per key.
# That sets the order: every group of checks starts after a refill of the per-IP bucket (200 / 100 = 2 s),
# sends at most 200 requests, and runs its checks that expect a 429 before it waits for anything.
# The planned exceptions are TC-13 (a flood of 500 requests) and TC-14 (traffic paced below 50 req/s).

set -euo pipefail

(( BASH_VERSINFO[0] >= 5 )) || { echo "smoke.sh needs bash 5 or newer" >&2; exit 1; }

export LC_ALL=C
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

BASE=http://localhost:8080
WORK=$(mktemp -d)
TC=startup
failure_reported=0
traffic_pids=()
worker_container=""
fresh_ids=()
demo_expires_at=unreached
demo_expired=unreached
demo_state_before=unreached
demo_state_after=unreached
demo_ping=unreached
demo_ping_retry=unreached
declare -A BURST_COUNTS=()

# --- failing and cleaning up ---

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
  local status=$1 command=$2 pid
  if (( status != 0 && failure_reported == 0 )); then
    echo "FAIL $TC: unexpected error: '$command' exited with $status" >&2
  fi
  printf '   demo admin key expires_at: %s (expired: %s)\n' "$demo_expires_at" "$demo_expired"
  printf '   demo admin key observations (expired|revoked|client disabled): %s -> %s\n' "$demo_state_before" "$demo_state_after"
  printf '   demo admin key ping: %s\n' "$demo_ping"
  printf '   demo admin key ping retry: %s\n' "$demo_ping_retry"
  for pid in "${traffic_pids[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  [[ -z $worker_container ]] || docker rm -f "$worker_container" > /dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap 'on_exit $? "$BASH_COMMAND"' EXIT

# --- waiting ---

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

# refill waits until the per-IP bucket is full again: burst 200 / rate 100 per second.
refill() {
  echo "   (2 s for the per-IP bucket to refill)"
  sleep 2
}

# --- random keys ---

random_alnum() {
  local length=$1 out=""
  while (( ${#out} < length )); do
    out+=$(head -c 256 /dev/urandom | tr -dc 'A-Za-z0-9')
  done
  echo "${out:0:length}"
}

# random_key is a well-formed key, gf_test_<12 alphanumerics>_<49 alphanumerics>, new on every call.
random_key() {
  echo "gf_test_$(random_alnum 12)_$(random_alnum 49)"
}

run_id=$(random_alnum 8)

# --- one request ---

# req METHOD PATH [CURL_ARG...] sends one request through nginx.
# STATUS is its status (000 when curl got no answer), CURL_RC curl's exit code;
# the headers and body are in $WORK/resp.h and $WORK/resp.b.
req() {
  local method=$1 path=$2
  shift 2
  : > "$WORK/resp.h"
  : > "$WORK/resp.b"
  CURL_RC=0
  STATUS=$(curl -s --max-time 10 -X "$method" -D "$WORK/resp.h" -o "$WORK/resp.b" -w '%{http_code}' "$@" "$BASE$path") || CURL_RC=$?
}

# resp_header NAME prints the value of every header called NAME in the last response.
resp_header() {
  grep -i "^$1:" "$WORK/resp.h" | tr -d '\r' | sed 's/^[^:]*:[[:space:]]*//' || true
}

count_headers() {
  grep -ic "^$1:" "$WORK/resp.h" || true
}

expect_not_throttled() {
  [[ $STATUS != 429 && $STATUS != 000 ]] || fail "$1" "status $STATUS (curl exit $CURL_RC)" "any answer but 429"
}

# expect_problem STATUS TITLE CODE [DETAIL]: the last response is problem+json with exactly the API's keys,
# and its request_id is the X-Request-ID response header.
expect_problem() {
  local status=$1 title=$2 code=$3 detail=${4-}
  local request_id got want
  request_id=$(resp_header X-Request-ID)
  expect_eq "response status" "$STATUS" "$status"
  expect_eq "Content-Type" "$(resp_header Content-Type)" "application/problem+json"
  got=$(jq -c '[(keys | join(",")), .type, .title, .status, .code, .request_id]' "$WORK/resp.b" 2> /dev/null) \
    || got="not JSON: $(head -c 200 "$WORK/resp.b")"
  want=$(jq -nc --arg title "$title" --argjson status "$status" --arg code "$code" --arg id "$request_id" \
    '["code,detail,request_id,status,title,type", "about:blank", $title, $status, $code, $id]')
  expect_eq "problem body (keys, type, title, status, code, request_id)" "$got" "$want"
  jq -e '.detail | type == "string" and length > 0' "$WORK/resp.b" > /dev/null \
    || fail "problem detail" "$(jq -c .detail "$WORK/resp.b")" "a non-empty string"
  [[ -z $detail ]] || expect_eq "problem detail" "$(jq -r .detail "$WORK/resp.b")" "$detail"
}

# --- logs ---

# log_has SERVICE TEXT: the log of the service holds TEXT.
log_has() {
  docker compose logs --no-log-prefix "$1" > "$WORK/log.$1" 2> /dev/null
  grep -qF -- "$2" "$WORK/log.$1"
}

api_log_has() {
  log_has api-1 "$1" || log_has api-2 "$1"
}

# expect_in_logs REQUEST_ID: the id is in a line of the nginx log and in a line of an API log.
# nginx writes its line after it answers, so both are polled.
expect_in_logs() {
  local needle="\"request_id\":\"$1\""
  poll 5 0.25 log_has nginx "$needle" || fail "nginx log" "no line with $needle" "one line"
  poll 5 0.25 api_log_has "$needle" || fail "api-1 and api-2 logs" "no line with $needle" "one line"
}

# expect_not_in_api_logs REQUEST_ID: nginx logged the id (so the logs have caught up) and no API did.
expect_not_in_api_logs() {
  local needle="\"request_id\":\"$1\""
  poll 5 0.25 log_has nginx "$needle" || fail "nginx log" "no line with $needle" "one line"
  ! api_log_has "$needle" || fail "api-1 and api-2 logs" "a line with $needle" "no line, nginx answered alone"
}

# --- bursts ---

# burst API_KEY COUNT PATH... sends COUNT requests to every PATH at the same moment, from one curl --parallel.
# API_KEY may be empty. BURST_TOTAL is the number of requests and BURST_MS how long they took;
# BURST_COUNTS has the number of responses per status, 000 for a request that got no answer.
# Response n is in $BURST/n.h (headers) and $BURST/n.b (body).
burst() {
  local key=$1 count=$2 path i
  shift 2
  BURST=$(mktemp -d "$WORK/burst.XXXXXX")
  BURST_TOTAL=0
  {
    for path in "$@"; do
      for (( i = 0; i < count; i++ )); do
        BURST_TOTAL=$(( BURST_TOTAL + 1 ))
        (( BURST_TOTAL == 1 )) || echo next
        echo "url = \"$BASE$path\""
        echo "output = \"$BURST/$BURST_TOTAL.b\""
        echo "dump-header = \"$BURST/$BURST_TOTAL.h\""
        echo "max-time = 20"
        [[ -z $key ]] || echo "header = \"X-API-Key: $key\""
      done
    done
  } > "$BURST/curl.cfg"

  local started
  started=$(now_ms)
  curl -s --parallel --parallel-immediate --parallel-max 300 -K "$BURST/curl.cfg" || true
  BURST_MS=$(( $(now_ms) - started ))

  BURST_COUNTS=()
  for (( i = 1; i <= BURST_TOTAL; i++ )); do
    read_status "$BURST/$i.h"
    BURST_COUNTS[$CODE]=$(( ${BURST_COUNTS[$CODE]:-0} + 1 ))
  done
}

# read_status HEADER_FILE sets CODE to the status of the response in the file, 000 when there is none.
read_status() {
  CODE=000
  [[ -s $1 ]] || return 0
  read -r _ CODE _ < "$1" || true
}

# pick_burst_response STATUS loads the first response of the last burst with that status as the last
# response, like req does. It returns 1 when there is none.
pick_burst_response() {
  local i
  for (( i = 1; i <= BURST_TOTAL; i++ )); do
    read_status "$BURST/$i.h"
    [[ $CODE == "$1" ]] || continue
    cp "$BURST/$i.h" "$WORK/resp.h"
    cp "$BURST/$i.b" "$WORK/resp.b"
    STATUS=$CODE
    return 0
  done
  return 1
}

expect_no_transport_failures() {
  expect_eq "requests of the burst that got no answer (curl failed)" "${BURST_COUNTS[000]:-0}" 0
}

# --- the stack ---

api_image() {
  docker inspect -f '{{.Image}}' "$(docker compose ps -q api-1)"
}

health_status() {
  docker inspect -f '{{.State.Health.Status}}' "$(docker compose ps -q "$1")"
}

service_is_healthy() {
  [[ $(health_status "$1") == healthy ]]
}

livez_is_ok() {
  req GET /livez --max-time 2
  [[ $STATUS == 200 && $(jq -c . "$WORK/resp.b" 2> /dev/null) == '{"status":"ok"}' ]]
}

# --- TC-2 to TC-5: the stack as started ---

tc4_stack_is_up() {
  check "TC-4 both APIs are healthy and /livez answers through nginx"
  local service
  for service in api-1 api-2; do
    poll 20 1 service_is_healthy "$service" || fail "$service health status" "$(health_status "$service")" healthy
  done
  poll 10 0.5 livez_is_ok \
    || fail "GET /livez within 10 s" "status $STATUS (curl exit $CURL_RC), body $(head -c 200 "$WORK/resp.b")" '200 {"status":"ok"}'
}

# expect_no_root_process SERVICE: no process in the running container of SERVICE has uid 0.
# docker compose exec runs as the container's user, so on a root container the check's own shell is uid 0.
expect_no_root_process() {
  local uids
  uids=$(docker compose exec -T "$1" sh -c 'grep -h "^Uid:" /proc/[0-9]*/status')
  [[ -n $uids ]] || fail "uids of the processes in the $1 container" "none" "at least one"
  ! grep -Eq '^Uid:[[:space:]]+0[[:space:]]' <<< "$uids" || fail "uid of a process in the $1 container" "0 (root)" "a uid other than 0"
}

tc2_non_root() {
  check "TC-2 the image and nginx run as non-root"
  local image user
  image=$(api_image)
  user=$(docker inspect -f '{{.Config.User}}' "$image")
  [[ " nonroot nonroot:nonroot 65532 65532:65532 " == *" $user "* ]] || fail "image Config.User" "\"$user\"" "nonroot (65532)"
  expect_eq "image entrypoint" "$(docker inspect -f '{{json .Config.Entrypoint}}' "$image")" '["/api"]'
  expect_no_root_process nginx
}

tc24_postgres_non_root() {
  check "TC-24 postgres and seed run as the image's postgres user"
  local user
  user=$(docker inspect -f '{{.Config.User}}' "$(docker compose ps -a -q seed)")
  # 70 is the postgres user of the alpine image.
  [[ " postgres postgres:postgres 70 70:70 " == *" $user "* ]] || fail "seed container Config.User" "\"$user\"" "postgres (70)"
  expect_no_root_process postgres
}

# state_of SERVICE FIELD prints a field of the State of the service's container, running or exited.
state_of() {
  docker inspect -f "{{.State.$2}}" "$(docker compose ps -a -q "$1")"
}

# instant TIME prints a Docker time (RFC 3339 in UTC, the fraction's trailing zeros trimmed) with a
# 9-digit fraction, so two instants compare as strings.
instant() {
  local time=${1%Z} fraction=""
  if [[ $time == *.* ]]; then
    fraction=${time#*.}
    time=${time%%.*}
  fi
  fraction="${fraction}000000000"
  echo "$time.${fraction:0:9}"
}

# expect_not_before LABEL TIME EARLIER_LABEL EARLIER_TIME: TIME is at or after EARLIER_TIME.
expect_not_before() {
  [[ ! $(instant "$2") < $(instant "$4") ]] || fail "$1" "$2" "at or after $3 $4"
}

tc22_one_shots_in_order() {
  check "TC-22 migrate and seed exited 0, and each step started after the one before it ended"
  local service
  for service in migrate seed; do
    expect_eq "$service state" "$(state_of "$service" Status)" exited
    expect_eq "$service exit code" "$(state_of "$service" ExitCode)" 0
  done
  expect_not_before "seed StartedAt" "$(state_of seed StartedAt)" "migrate FinishedAt" "$(state_of migrate FinishedAt)"
  for service in api-1 api-2; do
    expect_not_before "$service StartedAt" "$(state_of "$service" StartedAt)" "seed FinishedAt" "$(state_of seed FinishedAt)"
  done
}

worker_has_started() {
  docker logs "$worker_container" 2>&1 | jq -e 'select(.msg == "starting" and .service == "worker")' > /dev/null
}

worker_has_exited() {
  [[ $(docker inspect -f '{{.State.Status}}' "$worker_container") == exited ]]
}

tc3_worker() {
  check "TC-3 /worker runs from the same image and exits 0 on SIGTERM"
  # The worker only validates DATABASE_URL, it opens no connection: no database needs to answer at this address.
  worker_container=$(docker run -d --entrypoint /worker \
    -e DATABASE_URL='postgres://gofloat:gofloat@postgres:5432/gofloat?sslmode=disable' "$(api_image)")
  poll 10 0.25 worker_has_started \
    || fail "worker log" "$(docker logs "$worker_container" 2>&1 | tail -c 300)" 'a "starting" line with service "worker"'
  docker kill --signal SIGTERM "$worker_container" > /dev/null
  poll 10 0.25 worker_has_exited \
    || fail "worker state after SIGTERM" "$(docker inspect -f '{{.State.Status}}' "$worker_container")" exited
  expect_eq "worker exit code after SIGTERM" "$(docker inspect -f '{{.State.ExitCode}}' "$worker_container")" 0
}

tc5_replicas_not_published() {
  check "TC-5 api-1 and api-2 publish no host port"
  local service
  for service in api-1 api-2; do
    expect_eq "output of docker compose port $service 8080" "$(docker compose port "$service" 8080 2> /dev/null || true)" ""
  done
}

tc21_postgres_on_loopback_only() {
  check "TC-21 Postgres is published on the host loopback only"
  local published
  published=$(docker compose port postgres 5432 2> /dev/null || true)
  [[ $published =~ ^127\.0\.0\.1:[0-9]+$ ]] || fail "output of docker compose port postgres 5432" "\"$published\"" "127.0.0.1:<port>"
}

# --- telemetry TC-16: /metrics inside the compose network, and a quiet exporter without Jaeger ---

# METRICS_PORT is published nowhere, so the page is fetched from inside the nginx container.
tc16_telemetry_metrics_served() {
  check "TC-16 (telemetry) api-1 and api-2 serve /metrics on port 9464 to the compose network"
  local service page
  for service in api-1 api-2; do
    page=$(docker compose exec -T nginx wget -qO- "http://$service:9464/metrics") \
      || fail "wget http://$service:9464/metrics from the nginx container" "exit code $?" "0"
    grep -Eq '^target_info\{.*service_name="api"' <<< "$page" \
      || fail "target_info of $service" "\"$(grep -m 1 '^target_info' <<< "$page" || true)\"" 'a target_info line with service_name="api"'
  done
}

# Run last: the logs then hold the whole run, the stops of api-1 and api-2 (and their final flush) included.
# make docker-run starts no jaeger, so every export fails, and that must stay out of the logs at info level.
tc16_telemetry_logs_quiet() {
  check "TC-16 (telemetry) the api logs hold no exporter error after the run"
  local service text
  for service in api-1 api-2; do
    for text in "telemetry error" "traces export"; do
      ! log_has "$service" "$text" \
        || fail "$service log" "a line with \"$text\": $(grep -F -m 1 -- "$text" "$WORK/log.$service" | head -c 300)" "no such line"
    done
  done
}

# --- TC-20: /readyz follows Postgres ---

# readyz_answers STATUS sends two /readyz in a row, one to each replica under round robin,
# and succeeds when both answer STATUS.
readyz_answers() {
  for _ in 1 2; do
    req GET /readyz --max-time 3
    [[ $STATUS == "$1" ]] || return 1
  done
}

expect_ready() {
  poll "$1" 0.5 readyz_answers 200 \
    || fail "GET /readyz to both replicas within $1 s $2" "status $STATUS (curl exit $CURL_RC), body $(head -c 200 "$WORK/resp.b")" '200 {"status":"ready"}'
  expect_eq "/readyz body $2" "$(jq -c . "$WORK/resp.b" 2> /dev/null)" '{"status":"ready"}'
}

tc20_readyz_follows_postgres() {
  check "TC-20 /readyz is 503 while Postgres is stopped and 200 again after it starts, with no API restart"
  local service started=()
  for service in api-1 api-2; do
    started+=("$(state_of "$service" StartedAt)")
  done
  expect_ready 5 "with Postgres up"

  docker compose stop postgres
  poll 5 0.25 readyz_answers 503 \
    || fail "GET /readyz to both replicas within 5 s of stopping Postgres" "status $STATUS (curl exit $CURL_RC), body $(head -c 200 "$WORK/resp.b")" "503 server.not_ready"
  expect_problem 503 "Service Unavailable" server.not_ready "Not ready: postgres."

  docker compose start postgres
  expect_ready 15 "after Postgres started again"
  expect_eq "api-1 StartedAt after the Postgres restart" "$(state_of api-1 StartedAt)" "${started[0]}"
  expect_eq "api-2 StartedAt after the Postgres restart" "$(state_of api-2 StartedAt)" "${started[1]}"
}

# --- TC-11 (keys): smoke's own admin client and key, made and revoked with the make targets ---

# Client names are lowercase letters, digits and hyphens.
smoke_client="smoke-${run_id,,}"
smoke_key=""
smoke_key_id=""

# key_answers STATUS KEY sends two pings with KEY in a row, one to each replica under round robin,
# and succeeds when both answer STATUS and, if supplied, the expected problem code.
key_answers() {
  for _ in 1 2; do
    req GET /api/v1/ping --max-time 3 -H "X-API-Key: $2"
    [[ $STATUS == "$1" ]] || return 1
    [[ -z ${3-} ]] || [[ $(demo_ping_result) == "$1 $3" ]] || return 1
  done
}

# run_make OUTPUT_FILE ARG... runs make with the args, its stdout and stderr in OUTPUT_FILE, and fails the
# check when it exits non-zero.
run_make() {
  local output=$1
  shift
  make "$@" > "$output" 2>&1 || fail "make $*" "exit code $?, output $(head -c 300 "$output")" "exit code 0"
}

tc11_smoke_key_served() {
  check "TC-11 (keys) make client-create and make key-create give smoke its own admin key, served by both replicas within 15 s"
  run_make "$WORK/client-create.out" client-create name="$smoke_client" role=admin
  # stdout is captured alone, as a script would: it must hold the key and nothing else.
  smoke_key=$(make key-create client="$smoke_client" ttl=1h 2> /dev/null) \
    || fail "make key-create client=$smoke_client ttl=1h" "exit code $?" "exit code 0"
  [[ $smoke_key =~ ^gf_(live|test)_[0-9A-Za-z]{12}_[0-9A-Za-z]{49}$ ]] \
    || fail "stdout of make key-create" "$(wc -l <<< "$smoke_key") line(s), ${#smoke_key} characters" "exactly one line, the key"
  smoke_key_id=${smoke_key:8:12}
  poll 15 0.5 key_answers 404 "$smoke_key" \
    || fail "GET /api/v1/ping with smoke's key to both replicas within 15 s" "status $STATUS (curl exit $CURL_RC), body $(head -c 200 "$WORK/resp.b")" "404 route.not_found"
  expect_problem 404 "Not Found" route.not_found
}

tc14_places_catalog() {
  check "TC-14 (Places) the smoke admin key can read BRSSZ through nginx"
  local place path=/api/v1/places/BRSSZ expected='["BRSSZ","Santos",true]'
  if [[ ${SMOKE_VOLUME:-fresh-volume} == retained-volume ]]; then
    path+='?include_inactive=true'
    expected=$(psql_value "SELECT json_build_array(code, name, deactivated_at IS NULL)
                           FROM places WHERE code = 'BRSSZ'" | jq -c .)
    [[ -n $expected ]] || fail "persisted place BRSSZ" "no row" "one catalog row"
  fi
  req GET "$path" -H "X-API-Key: $smoke_key"
  expect_eq "GET /api/v1/places/BRSSZ status" "$STATUS" 200
  place=$(jq -ec 'select(has("deactivated_at")) | [.code, .name, .deactivated_at == null]' "$WORK/resp.b")
  expect_eq "place code, name and active state" "$place" "$expected"
  echo "   GET /api/v1/places/BRSSZ: $STATUS $place"
}

# access_identity REQUEST_ID prints [client, role, key_id] of the api access line ("request") with that request_id.
access_identity() {
  docker compose logs --no-log-prefix api-1 api-2 2> /dev/null \
    | jq -nRc --arg id "$1" 'first(inputs | fromjson? | select(.msg == "request" and .request_id == $id) | [.client, .role, .key_id])'
}

# psql_value SQL prints the value SQL selects, read in the postgres container as its own user.
psql_value() {
  docker compose exec -T postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -tAc "$1"' sh "$1"
}

demo_ping_result() {
  local code
  code=$(jq -er '.code | strings | select(test("^[a-z_]+\\.[a-z_]+$"))' "$WORK/resp.b" 2> /dev/null) || code=unavailable
  printf '%s %s\n' "$STATUS" "$code"
}

demo_key_observation() {
  psql_value "SELECT k.expires_at AT TIME ZONE 'UTC', k.expires_at <= now(),
                     k.revoked_at IS NOT NULL, c.disabled_at IS NOT NULL
              FROM api_keys k JOIN api_clients c ON c.id = k.client_id WHERE k.key_id = '$1'" 2> /dev/null
}

# Observe key usability on both sides of the request so expiry during ping is
# compatible with either first response. Revocation and disablement propagate
# through the replicas' snapshots, while expiry is enforced at the deadline.
tc11_demo_admin_key() {
  check "TC-11 (keys) the demo admin key of .env.example gets 404 while usable and 401 once unusable"
  local key key_id before after expires_at observed_expiry state_pattern='^[ft]\|[ft]\|[ft]$'
  key=$(sed -n 's/^# DEMO_ADMIN_API_KEY=//p' .env.example)
  [[ $key =~ ^gf_test_[0-9A-Za-z]{12}_[0-9A-Za-z]{49}$ ]] \
    || fail "DEMO_ADMIN_API_KEY line of .env.example" "missing or malformed value" "one well-formed gf_test_ key"
  key_id=${key:8:12}
  before=$(demo_key_observation "$key_id") \
    || fail "reading demo admin key expiry" "exit code $?" "exit code 0"
  IFS='|' read -r expires_at demo_state_before <<< "$before"
  [[ $expires_at =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}\ [0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?$ ]] \
    || fail "demo admin key expiry" "missing or malformed timestamp" "a seeded UTC timestamp"
  demo_expires_at="$expires_at UTC"
  [[ $demo_state_before =~ $state_pattern ]] || fail "demo admin key state before ping" "missing or malformed flags" "three t/f flags"
  demo_expired=${demo_state_before:0:1}

  req GET /api/v1/ping -H "X-API-Key: $key"
  demo_ping=$(demo_ping_result)
  after=$(demo_key_observation "$key_id") \
    || fail "reading demo admin key state after ping" "exit code $?" "exit code 0"
  IFS='|' read -r observed_expiry demo_state_after <<< "$after"
  expect_eq "demo admin key expiry after ping" "$observed_expiry" "$expires_at"
  [[ $demo_state_after =~ $state_pattern ]] || fail "demo admin key state after ping" "missing or malformed flags" "three t/f flags"

  if [[ $demo_state_before == 'f|f|f' && $demo_state_after == 'f|f|f' ]]; then
    demo_ping_retry="not applicable"
    expect_problem 404 "Not Found" route.not_found
    return
  fi
  if [[ $demo_expired == f && $STATUS == 404 ]]; then
    expect_problem 404 "Not Found" route.not_found
  else
    expect_problem 401 "Unauthorized" auth.unauthenticated "Authentication is required."
  fi
  if [[ ${demo_state_after:0:1} == f ]]; then
    poll 15 0.5 key_answers 401 "$key" auth.unauthenticated \
      || fail "demo admin key on both replicas within 15 s" "$(demo_ping_result)" "401 auth.unauthenticated"
    local retry_status=0
    key_answers 401 "$key" auth.unauthenticated || retry_status=$?
    demo_ping_retry=$(demo_ping_result)
    (( retry_status == 0 )) \
      || fail "demo admin key retry on both replicas" "$demo_ping_retry" "401 auth.unauthenticated"
    return
  fi
  req GET /api/v1/ping -H "X-API-Key: $key"
  demo_ping_retry=$(demo_ping_result)
  expect_problem 401 "Unauthorized" auth.unauthenticated "Authentication is required."
}

# Run before TC-14: the make targets run in api-1, which TC-14 and TC-15 stop.
tc11_smoke_key_revoked() {
  check "TC-11 (keys) after make key-revoke smoke's key gets 401 on both replicas within 15 s, and make client-disable exits 0"
  run_make "$WORK/key-revoke.out" key-revoke key_id="$smoke_key_id" by=smoke
  poll 15 0.5 key_answers 401 "$smoke_key" \
    || fail "GET /api/v1/ping with the revoked key to both replicas within 15 s" "status $STATUS (curl exit $CURL_RC), body $(head -c 200 "$WORK/resp.b")" "401 auth.unauthenticated"
  expect_problem 401 "Unauthorized" auth.unauthenticated
  run_make "$WORK/client-disable.out" client-disable name="$smoke_client" by=smoke
}

# --- TC-6 to TC-9: request ids, body limit and /metrics ---

hex32='^[0-9a-f]{32}$'

# request_id_row HEADER ID_PATTERN sends a ping with HEADER (none when empty).
# The response has one X-Request-ID that matches ID_PATTERN, and that id is in the nginx and API logs.
request_id_row() {
  local header=()
  [[ -z $1 ]] || header=(-H "$1")
  req GET /api/v1/ping "${header[@]}"
  local id
  id=$(resp_header X-Request-ID)
  expect_eq "number of X-Request-ID response headers" "$(count_headers X-Request-ID)" 1
  [[ $id =~ $2 ]] || fail "X-Request-ID response header" "\"$id\"" "a value matching $2"
  expect_in_logs "$id"
}

tc6_request_ids() {
  check "TC-6a a safe request id is kept"
  request_id_row "X-Request-ID: abc-123" '^abc-123$'
  check "TC-6b an unsafe request id is replaced by nginx's"
  request_id_row 'X-Request-ID: <x>"' "$hex32"
  check "TC-6c a request without an id gets nginx's, not a UUIDv7"
  request_id_row "" "$hex32"
}

# make_body BYTES writes a file of that size and prints its path.
make_body() {
  head -c "$1" /dev/zero > "$WORK/body.$1"
  echo "$WORK/body.$1"
}

tc7_body_limit() {
  local body
  local request_id
  check "TC-7a a body of exactly 1,048,576 bytes reaches the API, and its access line names smoke's client, admin and key_id"
  body=$(make_body 1048576)
  req POST /api/v1/ping -H 'Content-Type: application/json' -H "X-API-Key: $smoke_key" --data-binary "@$body"
  expect_problem 404 "Not Found" route.not_found
  request_id=$(resp_header X-Request-ID)
  expect_in_logs "$request_id"
  expect_eq "[client, role, key_id] of the api access line" "$(access_identity "$request_id")" \
    "$(jq -nc --arg client "$smoke_client" --arg key_id "$smoke_key_id" '[$client, "admin", $key_id]')"

  check "TC-7b a body of 1,048,577 bytes gets the 413 from nginx alone"
  body=$(make_body 1048577)
  req POST /api/v1/ping -H 'Content-Type: application/json' --data-binary "@$body"
  expect_problem 413 "Request Entity Too Large" request.too_large "The request body is too large."
  expect_not_in_api_logs "$(resp_header X-Request-ID)"
}

tc8_hostile_request_id() {
  check "TC-8 a hostile request id never reaches the 413 body"
  local body
  body=$(make_body 1048577)
  req POST /api/v1/ping -H 'Content-Type: application/json' -H 'X-Request-ID: x","status":200,"y' \
    --data-binary "@$body"
  expect_problem 413 "Request Entity Too Large" request.too_large
  [[ $(resp_header X-Request-ID) =~ $hex32 ]] || fail "X-Request-ID response header" "\"$(resp_header X-Request-ID)\"" "32 lowercase hex characters"
}

tc9_metrics_denied() {
  check "TC-9 /metrics is denied by nginx"
  req GET /metrics
  expect_problem 403 "Forbidden" auth.forbidden "You are not allowed to do this."
  expect_not_in_api_logs "$(resp_header X-Request-ID)"
}

# --- TC-10 to TC-16: rate limits ---

# The key of TC-10, kept for TC-11, TC-12 and TC-16.
key=$(random_key)
key_id=${key:8:12}
secret=${key:21}
# The same key_id with another secret, for TC-11c and TC-16.
other_key="${key:0:21}$(random_alnum 49)"
other_secret=${other_key:21}

tc10_per_key_limit() {
  check "TC-10 100 concurrent pings with one key: burst 40, then 20 req/s"
  burst "$key" 100 /api/v1/ping
  expect_no_transport_failures
  local not_throttled=$(( BURST_TOTAL - ${BURST_COUNTS[429]:-0} ))
  # The burst of 40 and the first request pass at once, and 20 more come back every second.
  local most_allowed=$(( 41 + (20 * BURST_MS + 999) / 1000 ))
  (( not_throttled >= 40 && not_throttled <= most_allowed )) \
    || fail "responses that are not 429 (the burst took $BURST_MS ms)" "$not_throttled" "between 40 and $most_allowed"
  pick_burst_response 429 || fail "429 responses of 100 concurrent pings" 0 "at least one"
  expect_problem 429 "Too Many Requests" request.rate_limited
  expect_eq "Retry-After" "$(resp_header Retry-After)" 1
}

# TC-11 runs right after TC-10, so the key is still throttled when rows c and b run.
tc11_buckets_are_per_key_id() {
  check "TC-11c the same key_id with another secret is throttled too"
  # 30 requests, not 1: the key's bucket may have refilled a token or two since TC-10.
  burst "$other_key" 30 /api/v1/ping
  expect_no_transport_failures
  (( ${BURST_COUNTS[429]:-0} > 0 )) \
    || fail "429 responses of 30 pings with the same key_id and another secret" 0 "at least one (the bucket belongs to the key_id)"

  check "TC-11b another key_id is not throttled"
  burst "$(random_key)" 5 /api/v1/ping
  expect_no_transport_failures
  expect_eq "429 responses of 5 pings with another key_id" "${BURST_COUNTS[429]:-0}" 0

  check "TC-11a after the Retry-After second the key is served again"
  sleep 1
  req GET /api/v1/ping -H "X-API-Key: $key"
  expect_not_throttled "status of a ping 1 s after the 429"
}

tc12_malformed_key() {
  check "TC-12 row 1: a malformed key is never throttled per key"
  burst "gf_live_short" 100 /api/v1/ping
  expect_no_transport_failures
  expect_eq "429 responses of 100 concurrent pings with the key gf_live_short" "${BURST_COUNTS[429]:-0}" 0
}

tc12_exempt_paths() {
  check "TC-12 row 2: a throttled key is not throttled on /livez, /readyz and /docs"
  for _ in 1 2; do
    burst "$key" 60 /api/v1/ping
    if (( ${BURST_COUNTS[429]:-0} > 0 )); then
      break
    fi
  done
  (( ${BURST_COUNTS[429]:-0} > 0 )) || fail "429 responses of 60 concurrent pings with the key, in 2 tries" 0 "at least one"
  burst "$key" 15 /livez /readyz /docs
  expect_no_transport_failures
  expect_eq "429 responses of 15 requests each to /livez, /readyz and /docs with the throttled key" "${BURST_COUNTS[429]:-0}" 0
}

tc16_no_secret_in_logs() {
  check "TC-16 the logs hold the key_id and never the key secret"
  poll 5 0.25 log_has nginx "\"key_id\":\"$key_id\"" \
    || fail "nginx log" "no line with the key_id $key_id" "lines with the key_id of TC-10's key"
  local service secret_part
  for service in nginx api-1 api-2; do
    for secret_part in "$secret" "$other_secret" "${smoke_key:21}"; do
      ! log_has "$service" "$secret_part" || fail "$service log" "a line with the 49-character secret part of a key" "no such line"
    done
  done
}

tc13_per_ip_limit() {
  check "TC-13 500 concurrent keyless /livez: throttled per IP, then served again"
  burst "" 500 /livez
  expect_no_transport_failures
  pick_burst_response 429 || fail "429 responses of 500 concurrent /livez" 0 "at least one"
  expect_problem 429 "Too Many Requests" request.rate_limited
  expect_eq "Retry-After" "$(resp_header Retry-After)" 1
  poll 5 1 livez_is_ok \
    || fail "GET /livez after the flood" "status $STATUS (curl exit $CURL_RC)" '200 {"status":"ok"} within 5 s'
}

# --- TC-14 and TC-15: replicas stopping and starting ---

# probe LOG METHOD PATH [CURL_ARG...] sends one request with a 3 s limit
# and appends "<start in ms> <method> <path> <status> <curl exit code>" to LOG.
probe() {
  local log=$1 method=$2 path=$3 started status rc=0
  shift 3
  started=$(now_ms)
  status=$(curl -s --max-time 3 -o /dev/null -w '%{http_code}' -X "$method" "$@" "$BASE$path") || rc=$?
  echo "$started $method $path $status $rc" >> "$log"
}

# traffic_worker LOG sends a keyless GET /livez and a small POST /api/v1/ping, one after the other, until
# traffic.stop exists. Each loop takes at least 0.2 s, so with 4 workers the traffic stays below 50 req/s.
traffic_worker() {
  while [[ ! -e $WORK/traffic.stop ]]; do
    probe "$1" GET /livez
    probe "$1" POST /api/v1/ping -H 'Content-Type: application/json' -d '{"ping":true}'
    sleep 0.2
  done
}

traffic_has_samples() {
  (( $(cat "$WORK"/traffic/*.log 2> /dev/null | wc -l) >= $1 ))
}

# expect_traffic_served DIR STOP_END_MS MIN_LATE: every request logged in DIR got a 200 or, for the keyless
# ping, the API's 401, within 3 s, and at least MIN_LATE of them were sent after api-1's skip had ended.
expect_traffic_served() {
  local dir=$1 stop_end=$2 min_late=$3 late=0 started method path status rc when
  cat "$dir"/*.log > "$WORK/traffic.all"
  while read -r started method path status rc; do
    when="sent $(( started - stop_end )) ms after the stop returned"
    [[ $rc == 0 ]] || fail "$method $path $when: curl exit code" "$rc" "0 (no failure, no timeout over 3 s)"
    [[ $status == 200 || $status == 401 ]] || fail "$method $path $when: status" "$status" "200 or 401"
    if (( started > stop_end + 6000 )); then
      late=$(( late + 1 ))
    fi
  done < "$WORK/traffic.all"
  (( late >= min_late )) || fail "requests sent more than 6 s after the stop returned (fail_timeout is 5 s)" "$late" "at least $min_late"
}

tc14_stop_api_1_under_traffic() {
  check "TC-14 stopping api-1 under traffic drops no request"
  local worker stop_started stop_end stop_ms
  mkdir "$WORK/traffic"
  for worker in 1 2 3 4; do
    traffic_worker "$WORK/traffic/$worker.log" &
    traffic_pids+=($!)
  done
  poll 10 0.2 traffic_has_samples 20 || fail "requests sent before the stop" "fewer than 20 in 10 s" "traffic flowing"

  stop_started=$(now_ms)
  docker compose stop api-1
  stop_end=$(now_ms)
  stop_ms=$(( stop_end - stop_started ))
  # api-1 refuses new connections for its 3 s SHUTDOWN_DRAIN_DELAY, then exits: nothing slow is in flight.
  (( stop_ms >= 3000 && stop_ms < 6000 )) || fail "duration of docker compose stop api-1" "$stop_ms ms" "at least 3000 ms (the drain delay) and under 6000 ms"

  # fail_timeout 5 s + connect timeout 1 s + margin: covers the first retry of api-1 after its skip.
  sleep 15
  touch "$WORK/traffic.stop"
  wait "${traffic_pids[@]}" || true
  expect_traffic_served "$WORK/traffic" "$stop_end" 20
}

# sparse_worker LOG sends one keyless GET /livez every 4 s until sparse.stop exists.
sparse_worker() {
  while [[ ! -e $WORK/sparse.stop ]]; do
    probe "$1" GET /livez
    sleep 4
  done
}

# With sparse traffic no request may reach api-1 during its drain delay, so nginx never marks it failed
# and sends a request to api-1's address after it exited. nginx keeps both replicas in its static upstream,
# so that connect times out after 1 s and is retried on api-2: still no error reaches the client.
tc14b_stop_api_1_under_sparse_traffic() {
  check "TC-14b stopping api-1 under sparse traffic drops no request"
  local worker stop_end
  mkdir "$WORK/sparse"
  sparse_worker "$WORK/sparse/paced.log" &
  worker=$!
  traffic_pids+=("$worker")

  docker compose stop api-1
  stop_end=$(now_ms)
  # Round robin sends one of two requests in a row to api-1 unless nginx has marked it failed.
  probe "$WORK/sparse/after-stop.log" GET /livez
  probe "$WORK/sparse/after-stop.log" POST /api/v1/ping -H 'Content-Type: application/json' -d '{"ping":true}'

  sleep 15
  touch "$WORK/sparse.stop"
  wait "$worker" || true
  expect_traffic_served "$WORK/sparse" "$stop_end" 2
}

# api_1_logged_a_fresh_id sends two requests with new ids, and succeeds when api-1's log holds one of the
# ids sent so far.
api_1_logged_a_fresh_id() {
  local id
  for _ in 1 2; do
    id="smoke-$run_id-${#fresh_ids[@]}"
    fresh_ids+=("$id")
    req GET /api/v1/ping -H "X-Request-ID: $id" --max-time 5
  done
  docker compose logs --no-log-prefix api-1 > "$WORK/log.api-1" 2> /dev/null
  for id in "${fresh_ids[@]}"; do
    if grep -qF -- "\"request_id\":\"$id\"" "$WORK/log.api-1"; then
      return 0
    fi
  done
  return 1
}

tc15a_restart_api_1() {
  check "TC-15a a restarted api-1 gets traffic again without an nginx reload"
  docker compose start api-1
  poll 40 1 service_is_healthy api-1 || fail "api-1 health status after start" "$(health_status api-1)" healthy
  poll 10 0.5 api_1_logged_a_fresh_id \
    || fail "api-1 log within 10 s of being healthy" "none of the ${#fresh_ids[@]} fresh request ids" "one of them in the log"
}

expect_no_upstream_address() {
  ! grep -Eq '[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+|:8080' "$WORK/resp.b" \
    || fail "response body" "$(head -c 200 "$WORK/resp.b")" "no IP address and no :8080"
}

# probe_unavailable succeeds on the 502, returns 1 on the 504 that is allowed while nginx has not yet marked
# both replicas failed (both connects time out), and fails the check on any other answer.
probe_unavailable() {
  req GET /livez --max-time 5
  case $STATUS in
    502) expect_problem 502 "Bad Gateway" upstream.unavailable ;;
    504) expect_problem 504 "Gateway Timeout" upstream.timeout ;;
    *) fail "GET /livez with both APIs stopped" "status $STATUS (curl exit $CURL_RC), body $(head -c 200 "$WORK/resp.b")" "502 upstream.unavailable (504 upstream.timeout is allowed meanwhile)" ;;
  esac
  expect_no_upstream_address
  [[ $STATUS == 502 ]]
}

tc15b_both_apis_down() {
  check "TC-15b with both APIs stopped nginx answers 502 problem+json"
  docker compose stop api-1 api-2
  poll 12 0.5 probe_unavailable \
    || fail "GET /livez within 12 s of stopping both APIs" "no 502 (last status $STATUS)" "502 upstream.unavailable"
}

# --- run order ---

[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

tc4_stack_is_up
tc22_one_shots_in_order
tc2_non_root
tc24_postgres_non_root
tc3_worker
tc5_replicas_not_published
tc21_postgres_on_loopback_only
tc16_telemetry_metrics_served
tc20_readyz_follows_postgres
tc11_smoke_key_served
tc14_places_catalog

refill
tc6_request_ids
tc7_body_limit
tc11_demo_admin_key
tc8_hostile_request_id
tc9_metrics_denied

refill
tc10_per_key_limit
tc11_buckets_are_per_key_id

refill
tc12_malformed_key

refill
tc12_exempt_paths
tc16_no_secret_in_logs

refill
tc13_per_ip_limit

refill
tc11_smoke_key_revoked

refill
tc14_stop_api_1_under_traffic
tc15a_restart_api_1
tc14b_stop_api_1_under_sparse_traffic
tc15b_both_apis_down
tc16_telemetry_logs_quiet

echo "all checks passed"
