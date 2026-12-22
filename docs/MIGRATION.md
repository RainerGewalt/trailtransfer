# Migration: FileFlux → TrailTransfer (Rust → Go)

## Summary

FileFlux was a Rust "super-fast-smb-image-uploader": an MQTT-driven worker that
implemented SMB/SFTP uploads itself, with a `start`/`stop` command model and
random per-run job IDs. It has been transformed into **TrailTransfer**, a
**Go** worker that orchestrates **rclone** under a local policy and seals
every outcome as a verifiable evidence record.

The active runtime is now **Go only**. The Rust sources are retained as a
migration reference under [`legacy/rust/`](../legacy/rust/) and are **not** a
build path (no CI, no Docker stage builds them).

## What changed

| Area | FileFlux (Rust) | TrailTransfer (Go) |
|---|---|---|
| Language / runtime | Rust | Go (`cmd/trailtransfer`, `internal/*`) |
| Transfer | own SMB/SFTP code | rclone as a subprocess (argv, no shell) |
| Command model | `start` / `stop` + `options` | `copy/move/sync/check/cancel/status`, closed schema |
| Job ID | random UUID per run | client-supplied, required, **deduped** |
| Policy | none | `worker-policy.yaml` — the security boundary |
| Concurrency | file-level only | `max_parallel_jobs` at job level |
| rclone.conf | generated from SMB/SFTP env | operator-provided, read-only, never logged |
| Result event | camelCase, ad-hoc | Trail Evidence Record v1: `seq`/`prev_hash` chain, `content_hash`, `command_hash`, `policy.hash` |
| Topics prefix | `image_uploader` (configurable) | `trailtransfer` |
| Env prefix | mixed (`MQTT_*`, `SMB_*`, `SFTP_*`) | `TRAILTRANSFER_*` |

## Environment variables

Old FileFlux vars (`MQTT_ROOT_TOPIC`, `SMB_*`, `SFTP_*`, `WORKER_ID`, …) are
**removed**, not aliased — the SMB/SFTP-specific ones have no meaning now that
rclone owns transport. Use `TRAILTRANSFER_*` (see `.env.example`). Notable
rename during this task: `TRAILTRANSFER_RCLONE_PATH` → `TRAILTRANSFER_RCLONE_BINARY`.

## Naming

`FileFlux/fileflux/FILEFLUX` → `TrailTransfer/trailtransfer/TRAILTRANSFER` across
code, README, docs, Docker, compose, CI, examples and MQTT topics. The GitHub
repository was renamed to `trailtransfer` on 2026-11-02; the Go module is `github.com/RainerGewalt/trailtransfer`,
so no external step remains.

## Removed / archived

- **Archived** to `legacy/rust/`: `Cargo.toml`, `Cargo.lock`, `src/*.rs`.
- **Removed** CI: `rust.yml`, `docker-image.yml` (Rust build/test) and
  `docker-publish.yml` (superseded by `docker.yml`). New: `ci.yml`, `docker.yml`.
- Rust `Dockerfile` / `docker-compose.yaml` replaced with Go equivalents.

## Evidence format break before v0.1.0

The pre-release Go builds on the `feature/trailtransfer-go-transform` branch
wrote a TrailTransfer-specific envelope. v0.1.0 replaces it with the Trail
Evidence Record v1 (`trail.evidence/1`) shared across the Trail projects. No
version was released with the old format, so no converter ships; the break is
documented here and in `CHANGELOG.md`.

| Pre-release envelope | Trail Evidence Record v1 |
|---|---|
| `schema_version: "1"` | `schema: "trail.evidence/1"` |
| `worker_id` | `producer{kind:"transfer-worker", id, version}` and `stream_id` |
| `seq` starting at 1 | `seq` starting at 0 |
| `event_type: "result"` | `transfer.job.result` or `transfer.job.rejected` |
| `recorded_at`, `time_source` | `time{recorded_at, source}` |
| `issuer{auth, identity}` | `actor{auth, id}` |
| `policy_version`/`policy_hash` only in payload | additionally `policy{id, version, hash, kind:"transfer-policy"}` |
| no restart marker | `chain_restart` + `anchor_hash` on the first record of each process |
| `signature.sig` over the digest bytes, standard base64 | over the ASCII `chain_hash` string, base64url without padding |
| `evidence_schema_version` in capabilities | `evidence_schema` |
| `schemas/result-envelope.schema.json` | `schemas/trail-evidence-record.schema.json` + `schemas/transfer-job-result.schema.json` |

What to do with an existing pre-release journal: stop the worker, move the
file aside (it stays readable as plain JSON Lines), and start with an empty
journal path. `trailtransfer verify` reports pre-release lines as
`schema_invalid`. If you keep appending to the old file, the new records
anchor at the last old `chain_hash`, which is allowed, but the old lines will
never verify.

## Open points

- Done 2026-11-02: GitHub repository renamed `FileFlux` → `trailtransfer` (the Go module is
  already `github.com/RainerGewalt/trailtransfer`).
- Harden transfer authorization with policy-owned routes, explicit destructive
  action guards, and component-aware local and remote containment.
- Persist job-ID deduplication and terminal-result delivery across worker and
  broker restarts.
- Add stronger evidence levels, file manifests, trusted timestamps, and
  immutable external retention as later, separately reviewed work.

## Done since the initial migration

- `docs/CONCEPT.md` and `docs/ARCHITECTURE.md` de-Rusted; ARCHITECTURE now
  describes the current architecture instead of a migration blueprint.
- Untracked `.env` (only `.env.example` ships) and `.idea/` editor metadata,
  including `super-fast-smb-image-uploader.iml`; removed both copies of the
  stale `create_sftp_test_cases.sh` helper.
- Added `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, `CHANGELOG.md`, GitHub
  issue/PR templates, `docs/RELEASE.md`, and a `Makefile`.

## Upgrading the journal verifier to v0.1.5

Existing journals that conform to Trail Evidence Record v1 can be verified in
place. The verifier still accepts numeric sequence values and also accepts
canonical unsigned decimal strings. It now rejects ambiguous or malformed
records that older versions could accept. If verification fails after an
upgrade, preserve the original journal and inspect the reported record and
error against the [evidence model](EVIDENCE_MODEL.md).

## Upgrading the MQTT transport to v0.2.0

The existing plaintext configuration still works after upgrading. For TLS,
prepare the broker's TLS listener and certificate first. Set `mqtt.host` to
a name or address on the certificate and set `mqtt.port` to the TLS listener.
Enable `mqtt.tls.enabled` and supply `mqtt.tls.ca_file` if the certificate is
signed by a private CA. Run `trailtransfer validate-config` with the worker's
configuration before starting it. Keep broker credentials and topic ACLs in
place. See [MQTT over TLS](../README.md#mqtt-over-tls) for the full settings.

## Upgrading from v0.2.0 and earlier: decimal `seq` and record states

This release follows format 0.2 of trail-evidence.

> [!WARNING]
> **Going back to v0.2.0 or v0.1.0 can run a job a second time.** A command
> that arrives again is then executed again, against the files as they are
> now: `copy` overwrites files at the target that differ, `move` takes what is
> in the source now and removes it there, `sync` deletes at the target what
> the source no longer has. v0.1.0 does this after every restart, whatever
> journal it has. Read [Going back](#going-back-to-v020-or-v010) before you do.

**Journals.** Nothing has to be converted. The worker reads a journal written
by v0.1.0 to v0.2.0 and continues it: old records keep `"seq":7`, new ones
carry `"seq":"8"`. `verify` accepts both and reports the old form as the notice
`legacy_integer_seq`. Old records are never rewritten, since their hashes
cover `seq` as written. The format accepts the number during 0.x only; from
1.0 on it is `schema_invalid`.

### Going back to v0.2.0 or v0.1.0

**There is no way back on the same journal.** A worker of those versions does
not start on a journal that holds a record of this release, wherever it stands
in the file:

```
unreadable line: json: cannot unmarshal string into Go struct field .seq of type uint64
```

`trailtransfer verify` of v0.2.0 still reads such a journal; that of v0.1.0
reports `schema_invalid`. So before upgrading, stop the worker and copy the
journal.

**Duplicate execution.** v0.2.0 reads the `job_id`s it must refuse from the
journal. v0.1.0 keeps them in memory only and never reads them back.

| Old worker and its journal | Refused as `duplicate_job_id` | Executed again |
|---|---|---|
| v0.2.0 with the copy from before the upgrade | jobs up to the copy | every job after it |
| v0.2.0 with none (it starts a new one) | nothing | every job ever sent, also from before the upgrade |
| v0.1.0, with any journal | nothing from before its start | every job ever sent |

Prefer v0.2.0 with the copy. Before you start the old worker, make sure that
no publisher will resend a command with an affected `job_id` and that the
broker holds none for the worker (retained or queued). If you cannot rule that
out, do not go back.

**Steps:**

1. Let the new worker publish everything first: it has, when `offset` in
   `<journal>.outbox` equals the size of the journal in bytes. An old worker
   does not publish records of a journal that was moved away.
2. Stop the worker and move the journal to another name. Keep it: it is the
   evidence for everything this release did. Do not edit or cut it.
3. Put the copy from before the upgrade in its place.
4. Start the old worker. v0.2.0 logs once that the outbox cursor does not fit
   the journal.

### What else changes

**Subscribers** of result events and other readers of the journal see `seq` as
a string now. Compare it as an integer, not as text.

**`verify` results.** Scripts that rely on exit codes or output should check
these cases:

| Journal | v0.2.0 and earlier | now |
|---|---|---|
| with `--pubkey`: a record that names another schema | `FAIL`, exit 1 | exit 3; with `--allow-incomplete` `FAIL`, exit 1 |
| records copied and appended again, from a restart anchored at genesis on | `FAIL` | without a key accepted, as the specification says; with `--pubkey` `FAIL` (`chain_break`) |
| a record deleted | `FAIL` (`chain_break`, `seq_gap`), exit 1 | `INCOMPLETE` (`seq_gap`, one `unknown` record), exit 3 |
| starts in the middle of a stream without a restart | `FAIL`, exit 1 | `INCOMPLETE`, exit 3; `--allow-incomplete` passes it |
| no record | `EMPTY`, exit 1 | `INCOMPLETE`, exit 3 |
| missing or unreadable file | exit 1 | exit 2 |
| `seq` skips although `prev_hash` links | `seq_gap`, exit 1 | `seq_mismatch`, exit 1 |
| a restart anchored at genesis after other records | `FAIL` (`chain_break`) | accepted as a restart notice, as the specification says |
| a second `stream_id` that starts at genesis or with a restart | `FAIL` (`chain_break`) | accepted; each stream is its own chain |

The last two rows of chain rules are more lenient than before. In an unsigned
journal they give a forger nothing new. Where it matters, sign the records and
verify with `--pubkey`, which refuses repeated records. Even then a restart
anchored at genesis does not tie its segment to what stands before it: such a
segment, or a whole stream, can be moved or removed unnoticed, or brought in
from another journal of the same key.

**A changed `worker_id`.** `stream_id` is the `worker_id`, and each stream is
its own chain. v0.2.0 and earlier anchored a restart on the last line of the
journal, even when that line belonged to another `worker_id`. This release
anchors on the last record of its own stream, and starts a new stream at
genesis. An existing journal is read as follows:

- `worker_id` changed once (A, then B): `verify` reported `chain_break` before
  and accepts it now. It notes "previous segment not in this journal" for B,
  because B's stream holds none: the anchor is a record of A.
- changed and changed back (A, B, A): `verify` still reports `chain_break`, at
  the first record after the return to A, whose `anchor_hash` is the hash of a
  record of B. The finding stays, since records are never rewritten; records
  sealed by this release continue A correctly.
