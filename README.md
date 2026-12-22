<p align="center">
  <img src="docs/brand/trailtransfer-mark.svg" width="96"
       alt="TrailTransfer logo: a transfer arrow between two records." />
</p>

<h1 align="center">TrailTransfer</h1>

**Controlled file transfers at the edge: policy-restricted rclone jobs over
MQTT, with every outcome recorded in a verifiable journal.**

[![CI](https://github.com/RainerGewalt/trailtransfer/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/RainerGewalt/trailtransfer/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/RainerGewalt/trailtransfer.svg)](https://pkg.go.dev/github.com/RainerGewalt/trailtransfer)
[![GHCR image](https://img.shields.io/badge/ghcr.io-trailtransfer-1f6feb?logo=docker&logoColor=white)](https://github.com/RainerGewalt/trailtransfer/pkgs/container/trailtransfer)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

TrailTransfer lets edge machines execute file-transfer jobs without exposing an
HTTP API, opening SSH, or relying on invisible cron scripts. Jobs arrive over
**MQTT**, are validated against a local **policy**, executed through **rclone**,
and reported back as structured **status / progress / result / evidence** events.

TrailTransfer does **not** replace rclone — rclone stays the transfer engine.
TrailTransfer is the MQTT control plane, policy layer, job manager and evidence
wrapper around it.

> Works with any MQTT broker. No TrailMQ, database or cloud service is
> required.

**Status: evaluation (0.1.x).** TrailTransfer has been tested by its author
on the paths described here, not yet by outside users, and makes no claim of
production readiness. What a journal shows today, level by level:

- **The job was handled as recorded:** yes, for each job the worker
  finishes while it runs. The record holds the command hash, the policy, the
  decision, whether it was a dry run, the rclone exit code and rclone's
  counters.
- **It survived a crash or restart:** with a journal, from 0.1.3 on.
  A job that was running when the worker stopped is sealed once as `transfer.job.interrupted`, a `job_id` that has an outcome
  is refused after a restart as before it, and a result sealed while the
  broker was away is published afterwards. An interrupted record says that
  the worker did not see the job to its end; it does not say what rclone had
  already written ([#1](https://github.com/RainerGewalt/trailtransfer/issues/1),
  [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), "Restart and recovery").
- **The file bytes arrived intact:** not shown. The journal holds no per-file
  manifest ([#2](https://github.com/RainerGewalt/trailtransfer/issues/2)).

```
MQTT command in
  → policy validation
  → controlled rclone execution (argv, never a shell)
  → progress / status / result out
  → sealed, hash-chained evidence record  →  trailtransfer verify
```

Every job the worker finishes, completed, failed **or** rejected, is sealed
into a hash-chained, append-only journal that `trailtransfer verify` or the
[trail-evidence](https://github.com/RainerGewalt/trail-evidence) verifiers
check without a database, a cloud service or the broker. The chain
shows records that were edited, removed or reordered within the journal;
records cut off at its end need an external anchor. With a signing key,
`verify --pubkey` requires a valid signature on every record. A command
without a valid `job_id` has no topic to answer on and is logged and dropped.
If the journal cannot be written, the worker publishes nothing unsealed,
reports `unhealthy` and refuses new jobs until it is restarted. What the
journal does not prove, and what the operator has to provide, is in
[`docs/EVIDENCE_MODEL.md`](docs/EVIDENCE_MODEL.md).

![Two terminal transcripts. Terminal 1 runs mosquitto_sub on the job status topics and shows job-001 going from accepted to started to completed. Terminal 2 sends examples/commands/copy.json with mosquitto_pub; jq shows the journal record with seq 0, event_type transfer.job.result, status completed, 3 files, 11887 bytes and rclone exit code 0; docker compose exec s3 ls lists sample-01.png, sample-02.png and sample-03.jpg in the demo bucket; ./trailtransfer verify prints OK for 1 record.](docs/images/copy-job-transcript.png)

*The Quickstart demo below, with three sample files in `./upload_folder`:
the job runs through `accepted`, `started` and `completed`, its result is
sealed in the journal, the files are in the demo S3 bucket, and
`trailtransfer verify` checks the journal on the host.*

## What it is / is not

**It is:** an MQTT-controlled edge transfer worker · a policy-guarded rclone
runner · a job executor with a verifiable journal.

**It is not:** a replacement for rclone · a remote shell · an unrestricted file
manager · an enterprise MFT suite · a cloud service.

## Why not just cron + rclone, or SSH?

- **vs. cron + rclone:** cron scripts run silently, accept whatever flags the
  script author wrote, and leave no trustworthy record of *what actually ran*.
  TrailTransfer validates every job against a local policy, forbids arbitrary
  rclone flags, and seals each outcome — success **or** rejection — into a
  hash-chained record that can be verified independently.
- **vs. SSH / remote shell:** a shell on an edge box is unlimited authority.
  TrailTransfer exposes **no inbound port** and **no shell**; it holds a single
  outbound MQTT connection and only ever runs a fixed, allowlisted rclone action
  built as an argument vector — never a shell string.
- **What the journal shows:** for every job the worker finished, which
  action, with which policy (`policy_hash`), from where to where (in the
  normalised form the policy checked), whether it was a dry run, under which
  size limit, its rclone exit code and rclone's counters, chained to the
  previous record. Files above `max_file_size_mb` are skipped by rclone and
  not counted; the record names the limit. Per-file content manifests and
  trusted timestamps remain future work; see
  [the evidence model](docs/EVIDENCE_MODEL.md) for the current boundary.

## Install

- **Container image** for linux/amd64 and linux/arm64, with rclone 1.76
  inside, running as `nonroot`:
  `docker pull ghcr.io/rainergewalt/trailtransfer:0.2.0`. Mount config,
  policy and `rclone.conf` under `/config` as `docker-compose.yaml` does.
- **Go 1.26 or newer:**
  `go install github.com/RainerGewalt/trailtransfer/cmd/trailtransfer@latest`.
  Transfer jobs need `rclone` on the `PATH`; without it the worker starts,
  reports `rclone_available: false` and fails transfer jobs. A binary built
  this way reports the module version, for example `0.2.0`.
- **From a clone:** `make build`, or `go build ./cmd/trailtransfer`.

The GitHub release has no prebuilt binaries yet.

## Quickstart

```bash
docker compose up --build
```

Put a few `.jpg` or `.png` files into `./upload_folder`. In another terminal,
watch everything the worker publishes, then send a copy job:

```bash
mosquitto_sub -h localhost -p 1883 -v -t 'trailtransfer/worker-01/#'

mosquitto_pub  -h localhost -p 1883 \
  -t trailtransfer/worker-01/commands \
  -f examples/commands/copy.json
```

You'll see `accepted → started → … → completed` on the job's topics, ending in a
sealed **evidence record** (`seq`, `prev_hash`, `content_hash`, `chain_hash`)
whose `payload` carries `command_hash`, `policy_version`, `policy_hash` and
`worker_version`.

> `examples/commands/copy.json` copies the `.jpg` and `.png` files from
> `./upload_folder` (mounted read-only as `/data/input`) to the demo S3 target
> `s3-demo:trailtransfer`. That target is rclone's own S3 server
> (`rclone serve s3`) from the same pinned rclone release the worker uses;
> rclone creates the bucket on the first copy, and
> `docker compose exec s3 ls -l /data/trailtransfer` lists what arrived.
> `examples/commands/check.json` then compares the same files on both sides
> and completes when they match. `examples/commands/sync-dry-run.json` is intentionally
> **rejected** by the demo policy — `sync` can delete on the target, so it is
> gated behind `allow_sync_delete` (default `false`) — to show what a policy
> denial looks like.

The walkthrough [How to trigger rclone transfers using MQTT](docs/how-to-trigger-rclone-transfers-using-mqtt.md)
runs the published 0.1.4 images with Docker only and adds a refused target,
a failed job, broker authentication with an ACL, and the limits.

## MQTT over TLS

MQTT TLS is optional and disabled by default. Existing plaintext broker
configurations keep their configured port, which defaults to `1883`. To enable
TLS, configure the broker's
TLS port explicitly and set `mqtt.tls.enabled: true` (or
`TRAILTRANSFER_MQTT_TLS_ENABLED=true`). The worker verifies the server
certificate and the hostname in `mqtt.host`; it uses the system trust store
unless `mqtt.tls.ca_file` (or `TRAILTRANSFER_MQTT_TLS_CA_FILE`) names a PEM CA
bundle. A configured CA bundle replaces the system roots. TLS 1.3 is required
by default; set `allow_tls12_fallback: true` only when the broker requires TLS
1.2. A certificate that fails verification is never accepted: the worker logs
each failed attempt (`mqtt TLS certificate verification failed`, with the
broker URL and reason, never credentials) and keeps retrying over TLS at its
usual intervals (every 5 seconds until the first connection, then reconnect
backoff up to 60 seconds); it does not exit and never falls back to plaintext.
An empty, unreadable or partly damaged CA bundle fails before connecting.
`TRAILTRANSFER_MQTT_TLS_*` variables override YAML, an explicit `false` included.
Existing MQTT username/password authentication remains available,
but TLS does not replace broker authentication or topic ACLs. Client
certificates (mTLS) are not supported.

For example, extend `config/config.example.yaml` with:

```yaml
mqtt:
  host: broker.example.net
  port: 8883
  tls:
    enabled: true
    # ca_file: /config/mqtt-ca.pem
    allow_tls12_fallback: false
```

Set `mqtt.host` to a DNS name or IP address present in the broker certificate.
MQTT TLS is available from v0.2.0. Use a broker listener that accepts TLS.
Run `trailtransfer validate-config --config /config/config.yaml` to check
the local configuration and CA file before starting the worker.
The real-broker test suite is `make mqtt-tls-integration` and needs Docker
Compose, Go, and cgo with a C compiler (for `-race`); `go test ./...` also
runs Docker-free TLS wiring tests.

## Example command

```json
{
  "job_id": "job-001",
  "action": "copy",
  "source": "/data/input",
  "target": "s3-demo:trailtransfer",
  "recursive": true,
  "filters": ["*.jpg", "*.png"],
  "dry_run": false
}
```

Actions: `copy` · `move` · `sync` · `check` · `cancel` · `status`. There is
deliberately **no** `args`/`flags`/`extra` field — unknown fields are rejected.

## Example result event (sealed evidence record)

The result is sealed as a **Trail Evidence Record v1** (`trail.evidence/1`),
the evidence format shared by the Trail projects. Its reference specification
and cross-implementation test vectors are maintained in the sister project
[trail-evidence](https://github.com/RainerGewalt/trail-evidence), whose
verifiers also check TrailTransfer journals;
[`docs/EVIDENCE_MODEL.md`](docs/EVIDENCE_MODEL.md) describes the format as
implemented here, [`schemas/`](schemas/) holds the JSON Schemas, and
[`examples/events/result.completed.json`](examples/events/result.completed.json)
a full sample. Each record is chained to the previous one:

```json
{
  "schema": "trail.evidence/1",
  "producer": { "kind": "transfer-worker", "id": "worker-01", "version": "0.1.0" },
  "stream_id": "worker-01",
  "seq": "7",
  "prev_hash": "sha256:…",
  "event_type": "transfer.job.result",
  "time": { "recorded_at": "2026-11-02T10:00:12.500Z", "source": "system" },
  "actor": { "auth": "self-declared", "id": "alice" },
  "policy": { "id": "worker-policy.yaml", "version": "1", "hash": "sha256:…", "kind": "transfer-policy" },
  "payload": {
    "action": "copy", "source": "/data/input", "target": "s3-demo:trailtransfer",
    "status": "completed", "dry_run": false, "files_transferred": 10, "bytes_transferred": 12345678,
    "rclone_exit_code": 0, "policy_version": "1", "policy_hash": "sha256:…",
    "worker_version": "0.1.0", "command_hash": "sha256:…"
  },
  "content_hash": "sha256:…",
  "chain_hash": "sha256:…",
  "job_id": "job-001"
}
```

`content_hash` is SHA-256 over the RFC 8785 (JCS) form of `payload`;
`chain_hash` is SHA-256 over the JCS form of the record core and links to
`prev_hash`. Rejected jobs are sealed as `transfer.job.rejected`. The first
record after every worker start carries `chain_restart` and `anchor_hash`, so
restarts are visible without being chain breaks.

Verify a whole journal independently: `trailtransfer verify /data/evidence/journal.jsonl`.
It runs the Go reference verifier of trail-evidence and gives every record one
of four states, `valid`, `invalid`, `unknown` (its predecessor is not in the
journal) or `outside_scope` (another format). Exit code 0 means every record is
valid, 1 that one is invalid, 3 that the journal is incomplete (also a journal
without records); `--allow-incomplete` accepts the latter for journals known to
be incomplete, such as rotated logs. With `--pubkey`, every record needs a
valid signature, a repeated record fails, and the flag does not cover
`outside_scope`. After the verdict it says what it did not
check: signatures without `--pubkey`, records cut off after the last one, the
transferred files themselves. See
[`docs/EVIDENCE_MODEL.md`](docs/EVIDENCE_MODEL.md#verification).

## Worker policy — the security boundary

MQTT commands are untrusted input; `config/worker-policy.example.yaml` is
authoritative. Every command is checked before any rclone process is built, and
the policy's SHA-256 (`policy_hash`) is stamped into every result event.

```yaml
worker_id: worker-01
policy_version: "1"
allowed_actions: [copy, move, sync, check]
allowed_sources: [/data/input, /data/reports]
allowed_targets: [sftp-demo:/upload, s3-demo:trailtransfer]
max_file_size_mb: 500           # larger files are skipped by rclone, not counted
max_parallel_jobs: 2
allow_delete: false             # move is allowlisted but still gated by this
allow_sync_delete: false        # sync is allowlisted but still gated by this
allow_absolute_targets: false
allow_broadcast_commands: false
dry_run_default: true
require_job_id: true
```

Sources and targets are normalised before the comparison (repeated `/`, `.`
segments and a trailing `/` removed) and must equal or sit beneath an
allowlisted entry; parent segments in any spelling, encoded separators and
rclone connection strings are refused, and local symbolic links are resolved.
`move` deletes the source and needs `allow_delete: true`; `sync` can delete
on the target and needs `allow_sync_delete: true`. An unknown or misspelt key
makes the policy invalid: `trailtransfer validate-config` fails and the worker
does not start.

Remote **aliases** (`sftp-demo:`) resolve to `rclone.conf`, which the operator
provides and mounts read-only. TrailTransfer never generates it and never logs
it. See [`docs/POLICY.md`](docs/POLICY.md) for every field.

![Terminal transcript. mosquitto_pub sends examples/commands/sync-dry-run.json. jq shows the journal record: event_type transfer.job.rejected, status rejected, detail "sync (which may delete on the target) is not permitted: allow_sync_delete is false", a chain_hash and an ed25519 signature. trailtransfer verify with the public key prints OK, 1 record, 1 signature verified. After sed changes the status to completed in a copy, trailtransfer verify prints FAIL with hash_mismatch and exits with 1.](docs/images/policy-rejection-transcript.png)

*A local run with this policy and a signing key (`trailtransfer keygen`,
`TRAILTRANSFER_SIGNING_KEY`): the policy refuses a `sync` command, the
refusal is sealed and signed in the journal, and `trailtransfer verify`
passes the journal but fails an edited copy.*

## MQTT topics

| Topic (`{w}` = worker_id, `{j}` = job_id) | Dir | QoS | Retained |
|---|---|---|---|
| `trailtransfer/{w}/commands` | in | 1 | – |
| `trailtransfer/{w}/jobs/{j}/status` | out | 1 | – |
| `trailtransfer/{w}/jobs/{j}/progress` | out | 0 | – |
| `trailtransfer/{w}/jobs/{j}/result` | out | 1 | – |
| `trailtransfer/{w}/jobs/{j}/logs` | out | 0 | – |
| `trailtransfer/{w}/health` | out | 1 | ✓ (+ LWT `offline`) |
| `trailtransfer/{w}/capabilities` | out | 1 | ✓ |

A `job_id` becomes a topic level, so it must be 1 to 128 characters from
`A-Z a-z 0-9 . _ -`; a command with any other `job_id` is logged and
dropped. Job lifecycle: `received → rejected` (schema/policy) **or**
`received → accepted → started → progress* → completed | failed | cancelled`.
A `status` command answers on its own topic with the queried job's last
known status. See [`docs/MQTT_CONTRACT.md`](docs/MQTT_CONTRACT.md).

## CLI

```bash
trailtransfer run [--config config.yaml]     # start the worker
trailtransfer validate-config [--config …]   # load config+policy, exit 0/1
trailtransfer print-capabilities [--config …]# print the capabilities JSON
trailtransfer verify [--pubkey key.pub] <journal>  # verify the evidence chain (exit 0/1/3) and say what was not checked; with a key, every record must be validly signed
trailtransfer keygen [--out name]            # generate an Ed25519 signing key pair
trailtransfer version
```

## Configuration

A YAML config is optional; `TRAILTRANSFER_*` env vars override it (see
`.env.example`). Required: `worker_id`, `mqtt.host`, `policy_file`,
`rclone_config`.

## Security model

MQTT commands are untrusted; the local policy is authoritative, and whoever
may publish to the command topic is decided by the broker's authentication
and ACLs. No shell execution, no arbitrary rclone flags, no source or target
outside the allowlist in any spelling. rclone error lines pass a pattern
filter for credentials, which is not a guarantee for every format. A repeated
`job_id` is refused, with a journal also after a restart: no job runs twice
under one `job_id`, and an interrupted job is not resumed.
The policy's `max_parallel_jobs` bounds concurrency; a JCS hash chain
(`content_hash`/`chain_hash`) links every outcome to the one before it.

Enable [MQTT TLS](#mqtt-over-tls) for remote brokers. For plaintext MQTT, run
the broker on the same host or a trusted network segment, or use a tunnel.
[`SECURITY.md`](SECURITY.md) lists every threat with the
test that shows the protection, and the known limits;
[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) describes the components.

## Using it with TrailMQ

TrailTransfer is a standard MQTT client and needs no TrailMQ. Connected to
[TrailMQ](https://github.com/RainerGewalt/TrailMQ), a policy-controlled MQTT
broker, the broker decides per role and topic rule whether the worker may
subscribe to its command topic and publish its events, and records each of
those decisions with identity, action, topic, outcome and reason. TrailMQ does
not read or verify the TrailTransfer journal; that stays with
`trailtransfer verify` and the
[trail-evidence](https://github.com/RainerGewalt/trail-evidence) verifiers.

## Build & test

```bash
go build ./cmd/trailtransfer
go test ./...
make negative-paths   # edge cases on a local Mosquitto and rclone, no Docker
make mqtt-tls-integration  # MQTT TLS against a real Mosquitto; Docker, Go, cgo
make first-use        # README and Quickstart from a fresh clone, see docs/TESTING.md
```

## Roadmap

- **v0.1.0** *(released 2026-11-02)* — MQTT worker, `copy/move/sync/check` +
  `cancel/status`, policy validation, safe rclone execution, status/result
  events, health/capabilities, Docker Compose demo; evidence as Trail Evidence
  Record v1 (RFC 8785 hashing, `seq`/`prev_hash` **hash chain**, restart
  anchoring, append-only journal, `trailtransfer verify`, JSON Schemas) and
  optional **Ed25519 signatures** (`keygen`, `verify --pubkey`).
- **v0.1.1** *(released 2026-11-07)* — security fixes in `verify` (a key
  after the path was ignored; with `--pubkey`, unsigned records now fail),
  `rclone_exit_code` only when rclone ran, a working Docker demo and
  Quickstart, and `make first-use`.
- **v0.1.2** *(released 2026-11-12)* — security fixes in the policy
  (sources and targets are checked after normalising, `move` needs
  `allow_delete`, policy and config are read strictly), only safe `job_id`s,
  records that say what happened (dry runs, size limit, journal errors), and
  `verify` that names what it does not check.
- **v0.1.3** *(released 2026-11-23)* — restart safety (#1): a job that was
  running when the worker stopped is sealed once as
  `transfer.job.interrupted`, a `job_id` with an outcome stays refused after
  a restart, and sealed results are published after a broker outage;
  `keygen` no longer overwrites keys, the demo ports are local only, and
  base images are pinned by digest.
- **v0.1.4** *(released 2026-11-24)* — a dependency update
  (`gorilla/websocket`, GO-2026-6278); nothing else changed.
- **v0.1.5** *(released 2026-12-04)* — stricter journal verification,
  rclone 1.76 in the container, and an end-to-end reference walkthrough.
- **v0.2.0** *(released 2026-12-05)* — opt-in server-authenticated MQTT TLS.
- **Planned** ([milestone](https://github.com/RainerGewalt/trailtransfer/milestone/1))
  — a per-file transfer manifest as its own evidence record (#2); a
  public end-to-end demo between simulated systems with verification (#3);
  format 0.2 of trail-evidence (#4).
- **later** — RFC 3161 timestamps, WORM export, retries.
- **v1.0** — stable schemas, hardened image, full CI, deployment guide.

## Contributing

Contributions are welcome within TrailTransfer's deliberately narrow scope. See
[`CONTRIBUTING.md`](CONTRIBUTING.md) for local setup, the hard security rules and
commit conventions, [`CHANGELOG.md`](CHANGELOG.md) for the release history, and
[`docs/`](docs/) for the architecture, policy, MQTT contract and evidence model.
Report vulnerabilities privately per [`SECURITY.md`](SECURITY.md).

## Feedback and support

Tried it? An
[evaluation report](https://github.com/RainerGewalt/trailtransfer/issues/new?template=evaluation-report.yml)
helps more than anything else: what you ran, whether it worked, and what got
in the way. A first run that failed is as useful as one that worked. Bugs can
also go into a plain issue. Vulnerabilities go to [SECURITY.md](SECURITY.md), not to a
public issue.

Support is best effort: issues are read and answered, but there is no
guaranteed response time, no support contract, no SLA and no paid support.

## License

Apache-2.0 (see [`LICENSE`](LICENSE) and [`NOTICE`](NOTICE)). rclone is invoked
as a separate MIT-licensed subprocess and is not a derived work.
