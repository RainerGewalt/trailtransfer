# How to trigger rclone transfers using MQTT

TrailTransfer is a small worker that runs a fixed set of rclone actions
(`copy`, `move`, `sync`, `check`) when it receives a JSON command over MQTT.
A local policy decides which sources and targets are allowed. Every outcome,
including a refusal, is written to a hash-chained journal that you can verify
offline. It works with any MQTT broker; this walkthrough uses Mosquitto.

This page walks through the published release **0.1.4** end to end: an
allowed transfer, a refused target, a failed job, a status query, journal
verification with a tampered copy, and broker authentication with an ACL.
The base walkthrough needs only git and Docker with Compose v2. The optional
broker-authentication section also needs OpenSSL on the host to generate
synthetic passwords.

> *Run on 2026-12-01 with the published image
> `ghcr.io/rainergewalt/trailtransfer:0.1.4@sha256:babc688d…c55b` (rclone
> 1.68.2 inside), `eclipse-mosquitto:2@sha256:fa12172a…d8e4` (Mosquitto
> 2.1.4) and `rclone/rclone:1.68@sha256:74c51b88…942b` as S3 server, Docker
> 28.1.1 and Compose v2.35.1 on Linux x86_64. All output below is copied
> unchanged from that run; long lines are cut where marked with `…`.*

**Status: evaluation (0.1.x).** Read [Limits](#limits-of-014) before you
plan anything beyond a local evaluation.

## How the parts fit together

```mermaid
flowchart LR
  subgraph untrusted["Network between sender, broker and worker (plain TCP, no TLS in 0.1.4)"]
    S["Sender<br/>(mosquitto_pub, your app)"]
    B["MQTT broker<br/>authentication + ACL decide<br/>who may publish commands"]
  end
  subgraph host["Worker host (trusted)"]
    W["TrailTransfer worker"]
    P["Local policy<br/>allowed actions, sources, targets"]
    R["rclone<br/>fixed argument vector"]
    J["Evidence journal<br/>hash-chained, optional Ed25519"]
  end
  T["Target remote<br/>(S3 in the demo)"]
  V["Verifier<br/>trailtransfer verify / trail-evidence"]
  S -- "command JSON" --> B
  B -- "…/commands" --> W
  W -- "checks" --> P
  W -- "runs" --> R
  R -- "transfer, secured by the remote's own transport" --> T
  W -- "seals every outcome" --> J
  W -- "status, result" --> B
  J -. "offline copy" .-> V
```

The trust boundaries in this picture:

- **Who may send a command** is decided by the broker alone (authentication
  and ACL). The worker cannot tell who sent a command; the sender's
  `operator` field is recorded as self-declared.
- **What may run** is decided by the worker's local policy. A command cannot
  add rclone flags, choose a remote outside `allowed_targets` or read outside
  `allowed_sources`.
- **What happened** is in the journal on the worker host. The journal is as
  trustworthy as that host; see [Limits](#limits-of-014).

## 1. Start the stack on the published release

```bash
git clone https://github.com/RainerGewalt/trailtransfer.git
cd trailtransfer
export COMPOSE_FILE=docker-compose.yaml:examples/reference/compose.release.yaml
docker compose up -d --no-build
```

[`examples/reference/compose.release.yaml`](../examples/reference/compose.release.yaml)
pins every image to the digests of release 0.1.4, so the stack does not
build the working tree. Check what runs:

```console
$ docker compose ps --format "{{.Service}} {{.Image}} {{.State}}"
mqtt eclipse-mosquitto:2@sha256:fa12172a051310efe5bcb7a6a11b77bd5faacb82cbacd7742aa758bf024fd8e4 running
s3 rclone/rclone:1.68@sha256:74c51b8817e5431bd6d7ed27cb2a50d8ee78d77f6807b72a41ef6f898845942b running
trailtransfer ghcr.io/rainergewalt/trailtransfer:0.1.4@sha256:babc688da53636fb5f51fd6a4cb1da3613503f9f3b733ab06a3c09ebe335c55b running
$ docker compose exec -T trailtransfer trailtransfer version
0.1.4
$ docker compose exec -T trailtransfer rclone version | head -n 1
rclone v1.68.2
```

The broker and the S3 server listen on `127.0.0.1` only (ports 1883 and
9000; `MQTT_PORT` and `S3_PORT` move them). The demo broker accepts
anonymous clients; section 7 switches that off.

## 2. Watch the worker

In a second terminal, in the same directory and with the same
`COMPOSE_FILE`, subscribe to everything the worker publishes. The commands
on this page use the Mosquitto clients inside the broker container, so
nothing else needs to be installed.

```bash
docker compose exec -T mqtt mosquitto_sub -v -t 'trailtransfer/worker-01/#'
```

The retained `health` and `capabilities` messages appear first:

```text
trailtransfer/worker-01/health {"event_type":"health","status":"healthy","worker_id":"worker-01","version":"0.1.4","uptime_seconds":0,"active_jobs":0,"max_parallel_jobs":2,"rclone_available":true,"policy_version":"1","policy_hash":"sha256:b6193659b1adf811455b7875749d28a393a1cd60b0034ddd60f62efe39aac20e","supported_actions":["cop…
trailtransfer/worker-01/capabilities {"event_type":"capabilities","worker_id":"worker-01","version":"0.1.4","supported_actions":["copy","move","sync","check","cancel","status"],"max_parallel_jobs":2,"rclone_available":true,"evidence_schema":"trail.evidence/1","evidence_journal":true,"evidence_signed":false,"policy_version":"1","…
```

## 3. An allowed transfer

Put synthetic files into `upload_folder` (mounted read-only at
`/data/input`) and send [`examples/commands/copy.json`](../examples/commands/copy.json),
which copies `*.jpg` and `*.png` to `s3-demo:trailtransfer`:

```bash
printf 'synthetic image 1\n' > upload_folder/site-a-001.png
printf 'synthetic image 2\n' > upload_folder/site-a-002.jpg
printf 'synthetic notes\n' > upload_folder/notes.txt
docker compose exec -T mqtt mosquitto_pub -t trailtransfer/worker-01/commands -s < examples/commands/copy.json
```

The subscriber shows the job's lifecycle: `accepted`, `started`, the sealed
result record, then the terminal status.

```text
trailtransfer/worker-01/jobs/job-001/status {"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"accepted","timestamp":"2026-12-01T19:56:18Z"}
trailtransfer/worker-01/jobs/job-001/status {"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"started","timestamp":"2026-12-01T19:56:18Z"}
trailtransfer/worker-01/jobs/job-001/result {"schema":"trail.evidence/1","producer":{"kind":"transfer-worker","id":"worker-01","version":"0.1.4"},"stream_id":"worker-01","seq":0,"prev_hash":"sha256:0000000000000000000000000000000000000000000000000000000000000000","event_type":"transfer.job.result","time":{"recorded_at":"2026-12-01T19:56:18.712402851Z","source":"system"},"actor":{"auth":"none"},"policy":{"id":"worker-policy.example.yaml","version":"1","hash":"sha256:b6193659b1adf811455b7875749d28a393a1cd60b0034ddd60f62efe39aac20e","kind":"transfer-policy"},"payload":{"event_type":"result","job_id":"job-001","worker_id":"worker-01","action":"copy","source":"/data/input","target":"s3-demo:trailtransfer","status":"completed","started_at":"2026-12-01T19:56:18Z","finished_at":"2026-12-01T19:56:18Z","duration_ms":288,"dry_run":false,"max_file_size_mb":500,"files_total":2,"files_transferred":2,"bytes_transferred":36,"errors":[],"rclone_exit_code":0,"policy_version":"1","policy_hash":"sha256:b6193659b1adf811455b7875749d28a393a1cd60b0034ddd60f62efe39aac20e","worker_version":"0.1.4","command_hash":"sha256:2a56eac36b1fa6ef982c14a5fb6f32946987f5c3d309f703bce2a6360ddee9af"},"content_hash":"sha256:df38a0312cdc0ba447add3a065cdb2bbcb1508ef1bdb3dbd63ee8389d38e36d6","chain_hash":"sha256:06b78b48aee66f31217dfc9e09dc994dc7fb396b48abc3e4662d29d8246a83cf","chain_restart":true,"anchor_hash":"sha256:0000000000000000000000000000000000000000000000000000000000000000","job_id":"job-001"}
trailtransfer/worker-01/jobs/job-001/status {"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"completed","detail":"files larger than 500 MiB are excluded by max_file_size_mb and not counted","timestamp":"2026-12-01T19:56:18Z"}
```

The filter kept `notes.txt` out; the bucket holds the two images:

```console
$ docker compose exec -T s3 ls -l /data/trailtransfer
total 8
-rw-r--r--    1 root     root            18 Dec  1 19:56 site-a-001.png
-rw-r--r--    1 root     root            18 Dec  1 19:56 site-a-002.jpg
```

[`examples/commands/check.json`](../examples/commands/check.json) then
compares source and target with `rclone check`; its terminal status is
`completed` as well.

## 4. A target the policy does not allow

The example policy ([`config/worker-policy.example.yaml`](../config/worker-policy.example.yaml))
allows the targets `s3-demo:trailtransfer` and `sftp-demo:/upload`. A copy
to another bucket, and one to a bucket whose name only starts with the
allowed one, are refused before rclone runs:

```bash
echo '{"job_id":"deny-1","action":"copy","source":"/data/input","target":"s3-demo:other-bucket","dry_run":false}' \
  | docker compose exec -T mqtt mosquitto_pub -t trailtransfer/worker-01/commands -s
echo '{"job_id":"deny-2","action":"copy","source":"/data/input","target":"s3-demo:trailtransfer-old","dry_run":false}' \
  | docker compose exec -T mqtt mosquitto_pub -t trailtransfer/worker-01/commands -s
```

```text
trailtransfer/worker-01/jobs/deny-1/status {"event_type":"status","job_id":"deny-1","worker_id":"worker-01","status":"rejected","detail":"target \"s3-demo:other-bucket\" is not under any allowed_targets entry","timestamp":"2026-12-01T19:56:20Z"}
trailtransfer/worker-01/jobs/deny-1/result {"schema":"trail.evidence/1",…,"payload":{"event_type":"result","job_id":"deny-1","worker_id":"worker-01","status":"rejected","reason":"policy_violation","detail":"target \"s3-demo:other-bucket\" is not under any allowed_targets entry",…
trailtransfer/worker-01/jobs/deny-2/status {"event_type":"status","job_id":"deny-2","worker_id":"worker-01","status":"rejected","detail":"target \"s3-demo:trailtransfer-old\" is not under any allowed_targets entry","timestamp":"2026-12-01T19:56:20Z"}
```

The refusal is a sealed record too (`transfer.job.rejected`). Nothing was
created on the S3 server:

```console
$ docker compose exec -T s3 ls /data
trailtransfer
```

Sources are checked the same way (`/etc` is refused as "not under any
allowed_sources root"), and `sync` is refused while the policy has
`allow_sync_delete: false`; `make first-use` checks both.

## 5. A job that fails, and a status query

A `check` against a path that does not exist on the target runs, and rclone
fails:

```bash
echo '{"job_id":"fail-1","action":"check","source":"/data/input","target":"s3-demo:trailtransfer/missing"}' \
  | docker compose exec -T mqtt mosquitto_pub -t trailtransfer/worker-01/commands -s
```

```text
trailtransfer/worker-01/jobs/fail-1/status {"event_type":"status","job_id":"fail-1","worker_id":"worker-01","status":"accepted","timestamp":"2026-12-01T19:56:20Z"}
trailtransfer/worker-01/jobs/fail-1/status {"event_type":"status","job_id":"fail-1","worker_id":"worker-01","status":"started","timestamp":"2026-12-01T19:56:20Z"}
trailtransfer/worker-01/jobs/fail-1/status {"event_type":"status","job_id":"fail-1","worker_id":"worker-01","status":"failed","detail":"dry run, nothing was transferred; files larger than 500 MiB are excluded by max_file_size_mb and not counted","timestamp":"2026-12-01T19:56:21Z"}
```

The result record carries rclone's exit code and its error lines (excerpt):
`"status":"failed",…,"errors":["file not in S3 bucket trailtransfer path missing",…],"rclone_exit_code":1`.

Any client can ask for a job's last known status. The answer comes on the
query's own topic:

```bash
echo '{"job_id":"q-1","action":"status","target_job_id":"job-001"}' \
  | docker compose exec -T mqtt mosquitto_pub -t trailtransfer/worker-01/commands -s
```

```text
trailtransfer/worker-01/jobs/q-1/status {"event_type":"status","job_id":"q-1","worker_id":"worker-01","status":"completed","detail":"job job-001: completed","target_job_id":"job-001","target_status":"completed","timestamp":"2026-12-01T19:56:21Z"}
```

### The whole lifecycle

| State | Shown on this page | Where it is tested otherwise |
|---|---|---|
| `accepted`, `started`, `completed` | sections 3 and 5 | `make first-use` |
| `rejected` (policy, schema, duplicate `job_id`) | section 4, [Troubleshooting](#troubleshooting) | `make first-use`, `make negative-paths` |
| `failed` | section 5 | `make negative-paths`, check E8 |
| `cancelled` | not shown: a demo transfer ends before a `cancel` arrives | unit test `TestCancelIsNotInterrupted` (fake runner) |
| `interrupted` (worker killed or stopped during a job) | not shown | `make negative-paths`, checks R1 and R2, where a stand-in process plays the running rclone transfer |

## 6. Verify the journal

The worker appended one record per outcome to `./evidence/journal.jsonl`.
Verify it with the worker's own verifier:

```console
$ docker compose exec -T trailtransfer trailtransfer verify /data/evidence/journal.jsonl
OK: 5 record(s), 1 restart(s)
  restart            1
not checked:
  - signatures: the records are not signed
  - records cut off after the last record, or a journal replaced as a whole: compare the last chain_hash with a copy kept outside the journal
  - the transferred files themselves: the journal holds no file manifest
```

Change one word in a copy of the journal and verify the copy:

```console
$ awk '!done && sub(/"status":"completed"/, "\"status\":\"failed\"") { done = 1 } 1' evidence/journal.jsonl > evidence/edited.jsonl
$ docker compose exec -T trailtransfer trailtransfer verify /data/evidence/edited.jsonl
FAIL: 5 record(s), 1 restart(s)
  hash_mismatch      1
  restart            1
  - record #0 (seq 0): hash_mismatch: content_hash does not match payload
  - record #0 (seq 0): restart: chain restart anchored at sha256:000000000000…
not checked:
  - signatures: the records are not signed
  - records cut off after the last record, or a journal replaced as a whole: compare the last chain_hash with a copy kept outside the journal
  - the transferred files themselves: the journal holds no file manifest
```

The command exits 1 on `FAIL`.

**What `OK` means.** Each record's content matches its hashes, and the
records form one unbroken chain. It does **not** mean that the journal is
complete (records cut off at the end, or a journal replaced as a whole, are
not detected without an outside copy of the last `chain_hash`), that the
transferred files are intact (there is no per-file manifest; the counters
come from rclone), that the transfer actually happened as recorded (the
journal is written by the worker on its own host), who sent the command
(`actor` is self-declared or `none`), or who wrote the journal. Signed
records (`trailtransfer keygen`, `TRAILTRANSFER_SIGNING_KEY`, see
[EVIDENCE_MODEL.md](EVIDENCE_MODEL.md)) show only that the holder of the
signing key wrote them; they are no proof against the worker host itself.

### Optional: the independent verifier

[trail-evidence](https://github.com/RainerGewalt/trail-evidence) checks the
same journal without TrailTransfer's code. It needs Go; use v0.2.3 or later
(earlier versions are affected by published advisories of that project).
For a journal you did not produce yourself, run it in addition to
`trailtransfer verify`.

```console
$ GOBIN="$PWD/.bin" go install github.com/RainerGewalt/trail-evidence/go/cmd/trail-evidence@v0.2.3 && .bin/trail-evidence version
trail-evidence v0.2.3 (schema trail.evidence/1)
$ .bin/trail-evidence verify evidence/journal.jsonl
VALID: 5 record(s) in 1 stream(s), hash chain intact, 1 restart(s)
  notice  legacy_integer_seq record #0 (line 1, stream "worker-01", seq 0): seq 0 is a JSON number; write it as the string "0" (accepted during 0.x, schema_invalid from 1.0)
  notice  restart           record #0 (line 1, stream "worker-01", seq 0): chain restart at seq 0, anchor sha256:0000000000000000000000000000000000000000000000000000000000000000
…
$ .bin/trail-evidence verify evidence/edited.jsonl
INVALID: 5 record(s) in 1 stream(s), 2 error(s), 1 restart(s)
  error   hash_mismatch     record #0 (line 1, stream "worker-01", seq 0): content_hash mismatch: recorded sha256:df38a0312cdc0ba447add3a065cdb2bbcb1508ef1bdb3dbd63ee8389d38e36d6, computed sha256:fd4aaad82dda9b7afc9d5353f2c22443c7faac1089a14c2d1d5ed2afabd94896
  error   hash_mismatch     record #0 (line 1, stream "worker-01", seq 0): chain_hash mismatch: recorded sha256:06b78b48aee66f31217dfc9e09dc994dc7fb396b48abc3e4662d29d8246a83cf, computed sha256:31408ea4faf1d9bcfbe8c139f83952037060fd72213d8d363ecb01ea3cb114d1
…
```

`VALID` exits 0, `INVALID` exits 1. The `legacy_integer_seq` notice is
expected for 0.1.4: it writes `seq` as a JSON number, which trail-evidence
accepts during 0.x.

## 7. Broker authentication and ACL

The demo broker accepts anonymous clients. [`examples/reference/auth/`](../examples/reference/auth/)
switches that off: a password file, and an [ACL](../examples/reference/auth/acl)
under which the worker reads only its command topic and writes only its own
topics, a `sender` may send commands, and an `observer` may only read.

> **This is access control, not encryption.** TrailTransfer 0.1.4 connects
> to the broker with `tcp://` only. User names, passwords, commands and
> results cross the connection in plain text. In a capture of the worker's
> connection made for this page, the worker's password was readable in the
> MQTT CONNECT packet. Use this setup on one host or inside an encrypted
> tunnel (for example WireGuard or SSH port forwarding), never across a
> network you do not trust.

Stop the anonymous stack first (`docker compose down`). Generate passwords
and the password file (the values stay in your shell and in the hashed
file, which git ignores):

```bash
export TT_WORKER_PASSWORD="$(openssl rand -hex 16)" TT_SENDER_PASSWORD="$(openssl rand -hex 16)" TT_OBSERVER_PASSWORD="$(openssl rand -hex 16)"
docker run --rm -e TT_WORKER_PASSWORD -e TT_SENDER_PASSWORD -e TT_OBSERVER_PASSWORD \
  -v "$PWD/examples/reference/auth:/w" \
  eclipse-mosquitto:2@sha256:fa12172a051310efe5bcb7a6a11b77bd5faacb82cbacd7742aa758bf024fd8e4 \
  sh -c 'umask 077 && printf "worker-01:%s\nsender:%s\nobserver:%s\n" "$TT_WORKER_PASSWORD" "$TT_SENDER_PASSWORD" "$TT_OBSERVER_PASSWORD" > /w/passwd && mosquitto_passwd -U /w/passwd && chown 1883:1883 /w/passwd'
export COMPOSE_FILE=docker-compose.yaml:examples/reference/compose.release.yaml:examples/reference/auth/compose.auth.yaml
docker compose up -d --no-build
```

The authenticated sender's command runs as before. Subscribe with
`docker compose exec -T mqtt mosquitto_sub -u sender -P "$TT_SENDER_PASSWORD" -v -t 'trailtransfer/worker-01/#'`
and send:

```bash
docker compose exec -T mqtt mosquitto_pub -u sender -P "$TT_SENDER_PASSWORD" -t trailtransfer/worker-01/commands -s < examples/commands/copy.json
```

```text
trailtransfer/worker-01/jobs/job-001/status {"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"accepted","timestamp":"2026-12-01T19:58:19Z"}
trailtransfer/worker-01/jobs/job-001/status {"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"started","timestamp":"2026-12-01T19:58:19Z"}
trailtransfer/worker-01/jobs/job-001/status {"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"completed","detail":"files larger than 500 MiB are excluded by max_file_size_mb and not counted","timestamp":"2026-12-01T19:58:19Z"}
```

Anyone else is refused by the broker, and nothing reaches the worker:

```console
$ docker compose exec -T mqtt mosquitto_sub -t "trailtransfer/worker-01/#" -C 1 -W 5
Connection error: Connection Refused: not authorised
$ echo '{"job_id":"anon-1","action":"check","source":"/data/input","target":"s3-demo:trailtransfer"}' | docker compose exec -T mqtt mosquitto_pub -u sender -P wrong-password -t trailtransfer/worker-01/commands -s
Connection error: Connection Refused: not authorised
Error: The connection was refused
$ echo '{"job_id":"acl-1","action":"check","source":"/data/input","target":"s3-demo:trailtransfer"}' | docker compose exec -T mqtt mosquitto_pub -u observer -P "$TT_OBSERVER_PASSWORD" -V mqttv5 -q 1 -t trailtransfer/worker-01/commands -s
Warning: Publish 1 failed: Not authorized.
$ docker compose exec -T trailtransfer trailtransfer verify /data/evidence/journal.jsonl | head -n 1
OK: 1 record(s), 1 restart(s)
```

The first two exit 5. The observer's publish is dropped by the broker (with
MQTT 3.1.1 or QoS 0 a client gets no answer at all); the journal holds only
the sender's job. On the command line `-P` is visible in the process list;
the commands here are for a local evaluation.

## Limits of 0.1.4

| Area | What 0.1.4 does | What it does not do |
|---|---|---|
| Transport to the broker | plain TCP (`tcp://host:port`), user name and password if configured | no TLS, no client certificates; a broker that offers only TLS cannot be reached. A `tls` key in the config is refused as unknown |
| Who may send | whatever the broker's authentication and ACL allow | the worker cannot authenticate a sender; `actor` is self-declared or `none` |
| What may run | allowlisted actions, sources and targets; fixed rclone argument vector | no free rclone flags; symbolic links behind a remote are not resolved by the policy |
| Transfer path | rclone's own transport for the remote (in the demo plain HTTP to a local S3 server) | TrailTransfer adds no encryption of its own |
| File integrity | rclone's exit code and counters in the record | no per-file hashes or manifest; files over `max_file_size_mb` are skipped and not counted (the record names the limit) |
| Retries | a `job_id` runs at most once | no retry, no resume; an interrupted job is sealed as `interrupted`, what rclone had written by then is unknown |
| Delivery | commands that arrive while the worker is connected | the worker uses a clean MQTT session: a command published while it is offline is not delivered later, even with QoS 1, and the sender gets no status. Check that the retained `health` message says `healthy`, not `stopped` or `offline`, before sending |
| Journal | hash chain, optional Ed25519 signatures, offline verification | no detection of a cut-off end or a replaced journal without an outside anchor, no trusted time, no rclone version in the record |

The full list is in [SECURITY.md](../SECURITY.md) ("Known limits") and
[EVIDENCE_MODEL.md](EVIDENCE_MODEL.md).

## Troubleshooting

Each case below was reproduced on the run of this page.

- **A command is refused with `job_id already processed`.** A `job_id` runs
  at most once per journal, also across restarts. Sending `copy.json` again
  gives
  `{"event_type":"status","job_id":"job-001","worker_id":"worker-01","status":"rejected","detail":"job_id already processed, last status: completed",…}`
  and a record with `"reason":"duplicate_job_id"`. Use a new `job_id`, or
  start from an empty `./evidence` for a fresh demo.
- **A copy completes but transfers nothing.** The example policy has
  `dry_run_default: true`: a command without `"dry_run": false` runs as a
  trial. The terminal status says so:
  `"status":"completed","detail":"dry run, nothing was transferred; …"`, and
  the record has `"dry_run":true,"max_file_size_mb":500,"files_total":1,"files_transferred":0`.
- **A command gets no answer at all.** A `job_id` that is not 1 to 128
  characters from `A-Z a-z 0-9 . _ -` cannot be a topic level, so there is
  no topic to answer on. The worker only logs it:
  ```console
  $ docker compose logs --no-log-prefix trailtransfer | grep 'without a usable job_id'
  {"time":"2026-12-01T19:56:24.901898026Z","level":"WARN","msg":"dropping invalid command without a usable job_id","error":"schema: job_id must be 1 to 128 characters from A-Z, a-z, 0-9, '.', '_' and '-'"}
  ```
  With authentication on, also check that the sender's user may write to
  `…/commands` (section 7).

## Is TrailTransfer the right tool?

| You need | Consider |
|---|---|
| Remote-triggered rclone jobs on hosts you do not want to open for inbound connections, with a local allowlist and a verifiable record of every outcome | TrailTransfer, on a trusted network or through a tunnel |
| An encrypted, authenticated control channel today | `ssh host rclone …` (with a restricted account), or `rclone rcd`, which serves its remote-control API with TLS (`--rc-cert`, `--rc-key`, `--rc-client-ca`) and authentication (`--rc-user`, `--rc-pass`, `--rc-htpasswd`) as listed by `rclone help flags rc` in 1.68.2. TrailTransfer 0.1.4 has no TLS |
| Scheduled transfers on one host | cron or a systemd timer with rclone; nothing to secure on the network |
| Retries, resume or per-file proof | not TrailTransfer 0.1.4: a job runs at most once and the record holds counters, not file hashes |

The README section [Why not just cron + rclone, or SSH?](../README.md#why-not-just-cron--rclone-or-ssh)
explains what the policy and the journal add.

## Clean up

```bash
docker compose down -v      # stops the stack and removes the demo bucket volume
rm -f examples/reference/auth/passwd upload_folder/site-a-00?.* upload_folder/notes.txt
```

`./evidence` was created by Docker; its files are writable by you, the
directory itself may belong to root.

## Reproduce this page

`make first-use RELEASE=0.1.4` runs the published release from a fresh
clone and checks the allowed copy, the check, the refused sync, source and
target, the journal and an edited copy, a signed journal, and the
independent verifier. `make negative-paths` covers the failure and restart
cases without Docker. See [TESTING.md](TESTING.md).

TrailTransfer is Apache-2.0. The demo stack pulls Eclipse Mosquitto
(EPL-2.0 or EDL-1.0) and rclone (MIT) as separate images.
