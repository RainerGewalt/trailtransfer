#!/usr/bin/env bash
# Real-broker MQTT TLS checks (docs/TESTING.md, L4): the worker image against a
# pinned Mosquitto with certificates and a password generated for this run.
# Needs Docker with Compose v2, Go, and cgo with a C compiler for -race;
# Docker assigns the host ports.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

for command in docker go; do
  if ! command -v "$command" >/dev/null 2>&1; then
    echo "required command not found: $command" >&2
    exit 1
  fi
done
docker compose version >/dev/null
# go test -race needs cgo and a C compiler (on Linux: CGO_ENABLED=1 and the
# compiler that "go env CC" names, usually gcc).
cc_command=$(go env CC)
if [ "$(go env CGO_ENABLED)" != 1 ] || ! command -v "${cc_command%% *}" >/dev/null 2>&1; then
  echo "go test -race needs CGO_ENABLED=1 and a C compiler (go env CC: $cc_command)" >&2
  exit 1
fi

test_dir=$(mktemp -d)
project="trailtransfer-tls-$$-$(basename "$test_dir" | tr 'A-Z' 'a-z' | tr -cd 'a-z0-9')"
compose_file=examples/reference/tls/compose.yaml
compose() { docker compose -p "$project" -f "$compose_file" --profile untrusted "$@"; }

cleanup() {
  local status=$?
  if [ "$status" -ne 0 ]; then
    compose logs --no-color >&2 || true
  fi
  # Only this project's containers, network, volumes and built images.
  compose down --volumes --remove-orphans --rmi local >/dev/null 2>&1 || true
  rm -rf -- "$test_dir"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

export TRAILTRANSFER_MQTT_TLS_TEST_DIR="$test_dir"
TRAILTRANSFER_MQTT_TLS_TEST_UID=$(id -u)
TRAILTRANSFER_MQTT_TLS_TEST_GID=$(id -g)
export TRAILTRANSFER_MQTT_TLS_TEST_UID TRAILTRANSFER_MQTT_TLS_TEST_GID
# Synthetic credentials for this run only; they must never appear in a log.
export TRAILTRANSFER_MQTT_TLS_TEST_USERNAME=tls-test-user
TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
export TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD
# A second synthetic password, never registered with the broker.
TRAILTRANSFER_MQTT_TLS_TEST_WRONG_PASSWORD=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
export TRAILTRANSFER_MQTT_TLS_TEST_WRONG_PASSWORD
export TRAILTRANSFER_MQTT_TLS_TEST_CA_FILE="$test_dir/certs/ca.crt"
export TRAILTRANSFER_MQTT_TLS_TEST_UNKNOWN_CA_FILE="$test_dir/certs/unknown-ca.crt"
export TRAILTRANSFER_MQTT_TLS_TEST_OUTPUT_DIR="$test_dir/output"

mkdir -p "$test_dir"/{certs,input,output,evidence,auth}
chmod 0777 "$test_dir/output" "$test_dir/evidence"
printf 'TLS integration payload\n' >"$test_dir/input/payload.txt"
: >"$test_dir/rclone.conf"
write_policy() {
  cat >"$test_dir/$1" <<EOF
worker_id: $2
policy_version: "tls-integration"
allowed_actions:
  - copy
allowed_sources:
  - /data/input
allowed_targets:
  - /data/output
max_file_size_mb: 10
max_parallel_jobs: 1
allow_delete: false
allow_sync_delete: false
allow_absolute_targets: true
allow_broadcast_commands: false
dry_run_default: false
require_job_id: true
EOF
}
write_policy worker-policy.yaml tls-test
write_policy worker-policy-untrusted.yaml tls-untrusted
write_policy worker-policy-badauth.yaml tls-badauth

go run ./scripts/mqtt-tls-test-certs --out "$test_dir/certs"

# Password file in Mosquitto's own format, written by the image's own tool.
: >"$test_dir/auth/passwd"
chmod 0600 "$test_dir/auth/passwd"
compose run --rm --no-deps -T --entrypoint mosquitto_passwd mqtt -b /mosquitto/auth/passwd \
  "$TRAILTRANSFER_MQTT_TLS_TEST_USERNAME" "$TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD" >/dev/null

log_count() {
  compose logs --no-color "$1" 2>/dev/null | grep -c -- "$2" || true
}

# Waits for the n-th matching log line, an ordered signal; the bound only
# stops a hang.
wait_for_log() {
  local i
  for ((i = 0; i < 180; i++)); do
    if [ "$(log_count "$1" "$2")" -ge "$3" ]; then
      return 0
    fi
    sleep 1
  done
  echo "no $3 line(s) matching '$2' in the $1 log" >&2
  return 1
}

# Mosquitto logs "running" once every listener is open. Ports are read from
# Docker each time, because a restart may assign new ones.
broker_ready() {
  wait_for_log mqtt 'mosquitto version .* running' "$1"
  local entry port
  for entry in PORT:8883 EXPIRED_PORT:8884 WRONG_HOST_PORT:8885 AUTH_PORT:8886 PLAIN_PORT:1883; do
    port=$(compose port mqtt "${entry#*:}")
    port=${port##*:}
    if ! [[ $port =~ ^[0-9]+$ ]]; then
      echo "Docker published no host port for mqtt:${entry#*:}" >&2
      return 1
    fi
    export "TRAILTRANSFER_MQTT_TLS_TEST_${entry%%:*}=$port"
  done
}

# Prints "<valid> <invalid>" for client ID trailtransfer-tls-test accepted
# after the broker's <generation>-th "running" line; other IDs are ignored.
# An accept is valid only when it ends exactly with ", u'<username>')" and
# the latest "New connection" from the same source arrived on the password
# listener (8886).
worker_accepts() {
  local mlog
  if ! mlog=$(compose logs --no-color mqtt 2>/dev/null); then
    echo "could not read the broker log" >&2
    return 1
  fi
  printf '%s\n' "$mlog" |
    awk -v gen="$1" -v user="$TRAILTRANSFER_MQTT_TLS_TEST_USERNAME" '
      BEGIN {
        conn = "New connection from "
        acc = "New client connected from "
        suffix = ", u\047" user "\047)"
      }
      { sub(/\r$/, "") }
      /mosquitto version .* running/ { g++; next }
      (g + 0) != (gen + 0) { next }
      (p = index($0, conn)) > 0 {
        n = split(substr($0, p + length(conn)), a, " ")
        lp = ""
        for (i = 2; i < n; i++) if (a[i] == "port") lp = a[i + 1]
        sub(/\.$/, "", lp)
        if (n >= 1) latest[a[1]] = lp
        next
      }
      (p = index($0, acc)) > 0 {
        n = split(substr($0, p + length(acc)), a, " ")
        if (n < 3 || a[2] != "as" || a[3] != "trailtransfer-tls-test") next
        line = $0
        sub(/\.$/, "", line)
        if (length(line) >= length(suffix) &&
          substr(line, length(line) - length(suffix) + 1) == suffix &&
          (a[1] in latest) && latest[a[1]] == "8886") valid++
        else invalid++
        next
      }
      END { print valid + 0, invalid + 0 }'
}

# Waits (bounded) for <required_count> valid worker accepts in broker
# generation <generation>, fails on any invalid accept, and checks that the
# synthetic password appears in neither the worker nor the broker log.
prove_worker_auth() {
  local i counts valid="" invalid="" wlog mlog
  for ((i = 0; i < 180; i++)); do
    if ! counts=$(worker_accepts "$1"); then
      echo "could not count accepted clients in broker generation $1" >&2
      return 1
    fi
    read -r valid invalid <<<"$counts"
    if ! [[ $valid =~ ^[0-9]+$ && $invalid =~ ^[0-9]+$ ]]; then
      echo "could not count accepted clients in broker generation $1" >&2
      return 1
    fi
    if [ "$invalid" -ne 0 ]; then
      echo "broker generation $1 accepted trailtransfer-tls-test without the exact user name on the password listener" >&2
      return 1
    fi
    if [ "$valid" -ge "$2" ]; then
      break
    fi
    sleep 1
  done
  if [ "$valid" -lt "$2" ]; then
    echo "broker generation $1 accepted fewer than $2 authenticated worker connection(s)" >&2
    return 1
  fi
  if ! wlog=$(compose logs --no-color worker 2>/dev/null); then
    echo "could not read the worker log" >&2
    return 1
  fi
  if ! mlog=$(compose logs --no-color mqtt 2>/dev/null); then
    echo "could not read the broker log" >&2
    return 1
  fi
  if [[ $wlog == *"$TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD"* ]] ||
    [[ $mlog == *"$TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD"* ]]; then
    echo "the synthetic password appeared in the worker or broker log" >&2
    return 1
  fi
}

run_phase() {
  TRAILTRANSFER_MQTT_TLS_TEST_PHASE=$1 go test -race -count=1 -v -run '^TestTLSBrokerIntegration$' ./internal/mqtt
}

compose build worker worker-untrusted worker-badauth
compose up -d mqtt mqtt-tls12 worker
broker_ready 1
prove_worker_auth 1 1
# The test-only TLS 1.2 broker (mqtt-tls12) for the TLS 1.2 check; it is not
# restarted, so its port is read once. Its readiness is a verified TLS 1.2
# handshake in TestTLSBrokerIntegration, not a log line.
if [ -z "$(compose ps -q --status running mqtt-tls12)" ]; then
  echo "the test-only TLS 1.2 broker (mqtt-tls12) is not running" >&2
  exit 1
fi
tls12_port=$(compose port mqtt-tls12 8883)
tls12_port=${tls12_port##*:}
if ! [[ $tls12_port =~ ^[0-9]+$ ]]; then
  echo "Docker published no host port for mqtt-tls12:8883" >&2
  exit 1
fi
export TRAILTRANSFER_MQTT_TLS_TEST_TLS12_PORT="$tls12_port"
run_phase initial

# A worker without the broker's CA: every failed certificate check is an
# ERROR line, and a second line shows that it retries instead of exiting.
compose up -d --no-deps worker-untrusted
wait_for_log worker-untrusted 'mqtt TLS certificate verification failed' 2
untrusted_log=$(compose logs --no-color worker-untrusted)
if [ -z "$(compose ps -q --status running worker-untrusted)" ] ||
  grep -q 'connected to broker' <<<"$untrusted_log" ||
  grep -qF -- "$TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD" <<<"$untrusted_log"; then
  echo "the untrusted worker stopped, connected or logged its password" >&2
  exit 1
fi
compose stop worker-untrusted >/dev/null

# A worker with the trusted CA and the synthetic user name but a wrong
# password, on the password listener: the broker must refuse its CONNECT
# (CONNACK return code 4 or 5 in the broker's debug log), the worker must
# not report a connection, and neither password may appear in any log.
compose up -d --no-deps worker-badauth
# The first refusal shows that the trusted worker reached the password
# listener and was rejected. Then wait until the worker has exited or three
# refusals are logged (if it retries); either way it is stopped before any
# log is read. The bound only stops a hang.
wait_for_log mqtt 'Sending CONNACK to trailtransfer-tls-badauth (0, [45])' 1
for ((attempt = 0; attempt < 180; attempt++)); do
  if [ -z "$(compose ps -q --status running worker-badauth)" ] ||
    [ "$(log_count mqtt 'Sending CONNACK to trailtransfer-tls-badauth (0, [45])')" -ge 3 ]; then
    break
  fi
  sleep 1
done
if [ "$attempt" -ge 180 ]; then
  echo "worker-badauth neither exited nor was refused three times" >&2
  exit 1
fi
compose stop worker-badauth >/dev/null
worker_log=$(compose logs --no-color worker-badauth)
all_logs=$(compose logs --no-color worker-badauth mqtt)
if grep -qE 'connected to broker|subscribed to command topic' <<<"$worker_log" ||
  grep -qF -- "$TRAILTRANSFER_MQTT_TLS_TEST_PASSWORD" <<<"$all_logs" ||
  grep -qF -- "$TRAILTRANSFER_MQTT_TLS_TEST_WRONG_PASSWORD" <<<"$all_logs"; then
  echo "the wrong-password worker connected, or a password appeared in a log" >&2
  exit 1
fi

# Restart the broker under the running worker: the second job must complete
# over the same worker process's TLS reconnect.
worker=$(compose ps -q worker)
started=$(docker inspect -f '{{.State.StartedAt}}' "$worker")
printf 'TLS reconnect payload\n' >"$test_dir/input/payload-2.txt"
compose restart mqtt
broker_ready 2
prove_worker_auth 2 1
run_phase restarted
if [ "$(docker inspect -f '{{.State.StartedAt}} {{.State.Running}}' "$worker")" != "$started true" ]; then
  echo "the worker container restarted or stopped; no reconnect was shown" >&2
  exit 1
fi
echo "MQTT TLS integration: all checks passed"
