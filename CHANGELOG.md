# Changelog

All notable changes to TrailTransfer are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project aims to follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

Adopts format 0.2 of trail-evidence (#4). Read
[`docs/MIGRATION.md`](docs/MIGRATION.md) before upgrading.

### Changed

- **Breaking:** new records carry `seq` as a decimal string (`"7"`). Journals
  written by 0.1.0 to 0.2.0 are read, continued and verified, with the notice
  `legacy_integer_seq`. Versions up to 0.2.0 cannot continue a journal that
  holds a record of this release. **Warning:** going back to them can run a
  job a second time. See
  [Going back](docs/MIGRATION.md#going-back-to-v020-or-v010).
- **Breaking:** `trailtransfer verify` now runs the Go reference verifier of
  trail-evidence (v0.2.3). It reports a state per record (`valid`, `invalid`,
  `unknown`, `outside_scope`) and three verdicts. Exit codes: 0 valid, 1
  invalid, 2 usage error or unreadable journal, 3 incomplete (also a journal
  without records, before: `EMPTY`, exit 1). A deleted record now makes the
  journal incomplete instead of invalid.
- More lenient than before, as the specification requires: a restart anchored
  at genesis is accepted anywhere, and a journal may hold several streams.
- The record JSON Schema matches the trail-evidence schema.

### Added

- `verify --strict` (the default, stated), `--allow-incomplete`,
  `--require-known-profiles` and `--json`. `--pubkey` also accepts a
  hexadecimal key.
- A conformance test runs `verify` over every journal that trail-evidence
  publishes, and a second test checks the sealer's hashes, record type and
  signer against the official test vectors.

### Fixed

- A restart anchors on the last record of its own stream. Before, it took the
  last line of the journal, so a `worker_id` that was changed and changed back
  produced a journal that fails `verify`.
- A sealer without a producer version writes `dev`; the specification rejects
  an empty `producer.version`. The worker binary always set one.
- `verify --pubkey ""` is a usage error instead of a check without a key.
- With `--pubkey`, a record that repeats an earlier `chain_hash` fails, so a
  copy of signed records cannot be appended; and `--allow-incomplete` does not
  accept a record whose signature cannot be checked.
- `verify` needs memory for every record of the journal (about 0.5 KB each);
  before, only for the current one.
- `verify --journal <path>` refuses further arguments. It ignored them, a
  `--pubkey` after them included.
- `verify` escapes control characters and shortens long values from the
  journal before it prints them.

## [0.2.0] - 2026-12-05

### Added

- Optional native MQTT TLS with server certificate and hostname verification,
  system roots or an operator-provided CA bundle, TLS 1.3 by default, and an
  explicit option to permit TLS 1.2. TLS remains disabled by default for
  compatibility; mTLS is not included. Failed TLS attempts are logged and
  retried over TLS only; there is no plaintext fallback. A CA bundle with a
  damaged or non-certificate PEM block is refused, and a broker scheme that
  does not match the TLS setting stops the connection.

## [0.1.5] - 2026-12-04

### Changed

- The container builds with Go 1.27 and ships rclone 1.76. The demo S3 service
  also uses rclone 1.76.

### Security

- `trailtransfer verify` rejects duplicate JSON members at every depth,
  unknown envelope members and unknown fields in closed typed objects. It
  requires `kind`, `id` and `version` in `producer`, `fields` and `method`
  in optional `redaction`, and `kind` and `ref` in optional `anchor`; optional
  `signature` must carry `alg`, `key_id` and `sig`. It requires `chain_restart`
  to be true when present and requires a valid `anchor_hash` with it; an
  `anchor_hash` cannot appear without `chain_restart`. It also validates and
  hashes the optional `profile` member. This closes a parser ambiguity; it
  does not establish a signature bypass.
- The verifier uses `github.com/gowebpki/jcs` v1.0.2, already present on
  `main`, which avoids the quadratic canonicalization cost for large JSON
  values.

### Fixed

- The verifier accepts both the existing numeric `seq` representation and
  canonical unsigned decimal strings without changing TrailTransfer's
  numeric output. A sequence can no longer wrap from `uint64` maximum to zero.

### Documentation

- `docs/how-to-trigger-rclone-transfers-using-mqtt.md`: an end-to-end
  walkthrough on the published 0.1.4 images (Docker only), with an allowed
  copy, a refused target, a failed job, a status query, journal
  verification with an edited copy, broker authentication with an ACL,
  the limits and reproduced troubleshooting cases.
- `examples/reference/compose.release.yaml` pins the demo stack to the
  0.1.4 images; `examples/reference/auth/` adds a password file and an ACL
  for the demo broker (access control only, no encryption).
- `SECURITY.md`: the demo ports are bound to 127.0.0.1, not to all
  interfaces; the rclone version is named per image.
- `docs/TESTING.md` and `scripts/first-use.sh`: the L3 step is never
  skipped, as already implemented.
- Wording: no "non-repudiable" in `internal/evidence/signing.go`, no
  "audit-ready" in `legacy/rust/Cargo.toml`.

### Tests

- `make first-use` also sends a copy to a target outside `allowed_targets`
  and checks that it is rejected and that no such bucket appears.
- `make first-use` installs trail-evidence v0.2.3 instead of v0.2.1 for the
  independent verification (L3). v0.2.1 is affected by GHSA-55rh-j682-vgvp
  and reports an empty journal or a directory as `VALID`.

## [0.1.4] - 2026-11-24

### Security

- `github.com/gorilla/websocket` moves from v1.5.3 to the upstream commit
  that fixes GO-2026-6278 (GHSA-w67g-5rqw-f597, a weak random source for
  the WebSocket mask key). The module is an indirect dependency of the MQTT
  client. The worker connects to the broker over `tcp://` only and does not
  open a WebSocket; `govulncheck` reports the code as reachable through the
  client library, so the dependency is updated. No other change since
  0.1.3.

## [0.1.3] - 2026-11-23

Restart safety (#1) and the supply-chain findings of the internal review of
8 November 2026. No new commands and no new configuration. The restart
behaviour under "Fixed" needs `evidence_journal`.

### Security

- **`keygen` no longer overwrites a key pair.** A second `trailtransfer
  keygen` with the same `--out` replaced `<name>.key` and `<name>.pub`
  without a word, and with them the key that earlier journals were signed
  with. It now stops with exit code 1 if either file exists and writes
  nothing; the files are created exclusively.
- **The demo ports are published on `127.0.0.1` only.** `docker compose up`
  used to publish the anonymous demo broker and the S3 target with its
  printed demo credentials on all interfaces, so anyone on the same network
  could send commands to the demo worker.

### Fixed

- A command that is delivered again after a restart no longer runs a second
  time. The job IDs that have an outcome come back from the journal, and
  the `duplicate_job_id` rejection names the stored status. 0.1.2 started
  the job again.
- A job that was running when the worker stopped no longer vanishes. On
  SIGTERM or SIGINT the worker ends rclone and seals the job as
  `transfer.job.interrupted` (`reason: worker_shutdown`); after a crash, a
  kill or a power loss the next start seals it (`reason: worker_restart`),
  exactly once. No job is resumed or run again. 0.1.2 left no record and,
  on SIGTERM, left rclone running.
- A result that is sealed while the broker is away is published after the
  connection is back, also when the worker restarts in between. Records are
  published from the journal in journal order, at least once.
- On Linux rclone ends with the worker, also when the worker is killed.
- A second worker on the same journal no longer starts (Linux, macOS, BSD):
  two processes appending to one journal would break its chain.
- A new journal is durable from its first record: its directory entry is
  synced when the journal is created.
- The worker stops within seconds when the broker is away; a status message
  no longer holds a job or the shutdown for the length of the outage.

### Changed

- New evidence event type `transfer.job.interrupted` with status
  `interrupted`; new rejection reasons `state_unavailable` (the job state
  could not be written, rclone was not started) and `worker_stopping`.
  `schemas/transfer-job-result.schema.json` lists them.
- Three files appear next to the journal: `<journal>.jobs` (running jobs),
  `<journal>.outbox` (publishing position) and `<journal>.lock`. On the first start with this
  version the records already in the journal are not published again.
- Status, progress and log messages are no longer queued by the MQTT client
  while the broker is away; sealed records are published from the journal,
  and without a journal a result is tried again for up to 30 minutes.
- A journal that ends in an incomplete line stops the worker at the start,
  as before, now also when the incomplete line happens to be valid JSON
  without a line ending.
- **`max_parallel_jobs` in the worker configuration is reported as unused.**
  The key and `TRAILTRANSFER_MAX_PARALLEL_JOBS` never had an effect; the
  limit has always been `max_parallel_jobs` in the policy file. Existing
  files keep loading, and the worker logs a warning at start. Remove the
  key or the variable; a later release will refuse it like any other
  unknown key. The examples no longer carry it.
- Base images in `Dockerfile` and `docker-compose.yaml` are pinned by index
  digest in addition to the tag. The image carries a description, source
  and licence label.
- `golang.org/x/net` 0.44.0 → 0.63.0 and `golang.org/x/sync` 0.17.0 →
  0.25.0 (indirect, through the MQTT client). `govulncheck` reports no
  finding with the updated modules.
- The image workflow runs the CI gate on the tagged commit first and builds
  no image if it fails; it prints the image digest for the release notes.
  Dependabot proposes updates for Go modules, GitHub Actions and image
  digests (`docs/RELEASE.md`).

### Not changed

- An interrupted record does not say what rclone had already written
  (#2). The answer to a repeated `job_id` is a rejection that names the
  stored status, not the stored record again. Attempt identifiers are not
  introduced, because a `job_id` is executed at most once.


## [0.1.2] - 2026-11-12

Fixes from an internal review of 0.1.1 (8 November 2026). Upgrade if a
worker receives commands from senders you do not fully control. Three
changes can refuse commands or configurations that 0.1.1 accepted; they are
listed under "Changed" with what to do.

### Security

- **Targets outside the allowed path.** The policy compared targets as
  plain text, so a target that spelt a path outside the allowlisted one could
  pass and rclone wrote outside it. Sources and targets are now parsed and
  normalised before the comparison; parent segments in any spelling, encoded
  separators, backslashes, control characters, rclone on-the-fly backends
  and connection-string parameters are refused, for targets as for sources.
  For local paths, symbolic links are resolved and the resolved path must
  stay inside the resolved allowed root as well, which also closes a source
  that is a link out of its root. rclone receives, and the record names, the
  normalised form that was checked.
- **A command could take the worker off the broker.** A `job_id` or
  `target_job_id` that is not a valid MQTT topic level led the worker to
  publish to an invalid topic; the broker disconnected it and the worker did
  not recover until it was killed. Both are now limited to 1 to 128
  characters from `A-Z a-z 0-9 . _ -`; a command with another `job_id` is
  logged and dropped. The MQTT message callback now only queues commands and
  never waits for a publish, and commands above 64 KiB are rejected.
- **`move` ignored `allow_delete: false`.** `move` deletes the source after
  the transfer; it is now refused unless the policy sets `allow_delete: true`.
- **A dry run was recorded as a transfer.** A job that ran as a dry run
  (for example through `dry_run_default`) was sealed with the counters of
  the transfer rclone would have made. Records now carry `dry_run`; a dry run
  records `files_transferred` and `bytes_transferred` as 0, and its status
  says so.

### Fixed

- **Journal write failures.** A result that could not be written to the
  journal was published unsealed, without a log line, and the worker went on
  as `healthy`. Now nothing is published unsealed; the error is logged, the
  sealer refuses every later record, health reports `unhealthy` with the
  reason, and new jobs are refused until the worker is restarted.
- **Size limit.** Files above `max_file_size_mb` are skipped by rclone
  without an error. The record of a job that ran under the limit now carries
  `max_file_size_mb`, and its status says that larger files were excluded and
  not counted.
- **Status queries.** A `status` command reported `completed` for any
  finished job, including failed ones, and published on the queried job's
  topic. It now answers on its own topic with `target_job_id` and
  `target_status`, the stored outcome.
- **Typos in the policy and the config file** were ignored, so a misspelt
  `dry_run_default` turned every command without `dry_run` into a real
  transfer. Both files are now read strictly; see "Changed".
- **`verify` says what it did not check**: signatures without a key or on
  unsigned records, records cut off after the last record, and the
  transferred files. A journal whose first record continues a segment that is
  not in the file is noted as "previous segment not in this journal"; a
  journal without records is reported as `EMPTY` with exit code 1 instead of
  `OK`.

### Changed

- **`job_id` character set.** Commands whose `job_id` uses characters other
  than `A-Z a-z 0-9 . _ -` or is longer than 128 characters are dropped.
  Senders that use other characters need to change their ids.
- **Strict policy and config.** An unknown or misspelt key, an action other
  than `copy`, `move`, `sync` and `check` (including `cancel` and `status`,
  which are always available), an allowlist entry with a parent segment or a
  relative local path, or a negative `max_file_size_mb` now make
  `validate-config` fail and stop the worker from starting. Run
  `trailtransfer validate-config` before upgrading.
- **`move` needs `allow_delete: true`.** Policies that allow `move` and rely
  on it must set `allow_delete: true`.
- Source names that only contain two dots, such as `report..2026`, are no
  longer refused.
- Rejection details for targets now read "is not under any allowed_targets
  entry".
- A rejection now publishes its sealed result before its `rejected` status
  event, in the same order as jobs that ran.

### Added

- `make negative-paths` (`scripts/negative-paths.sh`): the edge cases above
  on a local Mosquitto and rclone, without Docker (`docs/TESTING.md`, L4).
- Payload fields `dry_run` and `max_file_size_mb`, status fields
  `target_job_id` and `target_status`, and a `detail` in health events.
  All are additive.
- An evaluation report issue form, a support statement (best effort, no paid
  support) and the private vulnerability-reporting path in `SECURITY.md`
  (#9).
- `make first-use` installs the pinned trail-evidence verifier for its L3
  step instead of skipping it when none is on `PATH` (#11).

### Removed

- `docs/COMPLIANCE.md`, and the compliance and service statements in
  `docs/CONCEPT.md` and `CONTRIBUTING.md`. What the operator has to provide
  for the journal is now in `docs/EVIDENCE_MODEL.md`; the security model, the
  test behind each threat and the known limits (no TLS to the broker,
  deduplication only within one process, pattern-based redaction) are in
  `SECURITY.md`.

## [0.1.1] - 2026-11-07

### Security

- **`rclone_exit_code` only when rclone ran.** If rclone could not start (for
  example, not installed), the failed record used to carry exit code 0. It
  now has no exit code; the start error is in `errors`.
- **`verify` with flags after the path.** `verify journal.jsonl --pubkey
  k.pub` ignored the key and reported OK without checking signatures. Flags
  are now accepted on both sides of the path; a stray argument is a usage
  error (exit 2).
- **`verify --pubkey` passed unsigned journals.** With a key, a journal
  without any signature was reported as OK with "0 signature(s) verified",
  so someone who could rewrite the journal passed the check with the
  operator's key. With `--pubkey` every record must now carry a valid
  signature: a missing one fails with `signature_invalid` ("record is not
  signed"), the same code and message as the trail-evidence verifiers with
  `--require-signatures`, and the summary counts the unsigned records. A
  journal in which signing was switched on later now fails with the key;
  start a new journal when you enable signing. Without `--pubkey` nothing
  changes.

### Fixed

- **Version of `go install` binaries.** They reported `dev` and wrote it into
  every record; they now take the module version from the build info.
  Versions are reported without a leading `v`, also in the container image,
  whose build passed the tag name (`v0.1.0`).
- **Demo input folder.** `upload_folder/` is in the repository, so Docker no
  longer creates it as root and you can put files into it.
- **Docker demo.** `docker compose up --build` failed for everyone: the
  `minio/minio` and `minio/mc` images can no longer be pulled from Docker Hub
  or quay.io. The demo S3 target is now rclone's own S3 server
  (`rclone serve s3`) from the same pinned rclone 1.68 image the worker
  uses; the remote is renamed from `minio-demo` to `s3-demo` in the example
  rclone config, policy, commands and docs.
- **Docker demo on Linux.** The worker runs as `nonroot`, but Docker created
  `./evidence` as root, so the worker could not open its journal and
  restarted in a loop. A demo-only one-shot step now creates the journal file
  writable for everyone before the worker starts, which also lets
  `make verify-demo` read it from the host.
- **Quickstart.** Its first command, `examples/commands/check.json`, failed
  on every fresh stack (`file not in S3 bucket trailtransfer`): the demo
  bucket did not exist yet, and the check compared every file in
  `upload_folder/`. The Quickstart now copies your images first and then
  checks them; `check.json` uses the same filters as `copy.json`.

### Added

- **`make first-use`** (`scripts/first-use.sh`): walks through the README and
  the Quickstart from a fresh clone, or with `RELEASE=x.y.z` against the
  published tag, `go install` and image, and stops at the first step that
  does not behave as documented. Testing levels in `docs/TESTING.md`.
- **Command-line tests for `verify`**: a wrong key before or after the path
  fails with `signature_invalid`, the right key passes on either side, a
  stray argument is a usage error, an edited record fails with
  `hash_mismatch`, and without a key the output says that signatures were
  not checked. With a key, unsigned, partially signed and re-sealed journals
  without signatures fail, and a missing signature reads differently from
  one that does not verify.

### Changed

- Documentation corrected after a first-use check from a fresh clone: an
  Install section in the README, the `verify [--pubkey] <journal>` order,
  the roadmap with the 0.2.0 milestone, the single-branch release flow in
  `docs/RELEASE.md`, the signing-key ownership for the nonroot image in
  `.env.example`, the published trail-evidence, and several stale
  statements in `docs/`.
- Wording on evidence, compliance and TrailMQ made exact: no "audit-ready"
  or "non-repudiation"; the README and `docs/EVIDENCE_MODEL.md` say what the
  chain detects and what it does not (records cut off at the end of the
  journal); `docs/COMPLIANCE.md` no longer maps the
  worker's machine signatures to Part 11 electronic signatures; the TrailMQ
  section describes only what TrailMQ does today (role and topic decisions
  for the worker's MQTT traffic) and says that it does not read the journal.

## [0.1.0] - 2026-11-02

First release of TrailTransfer, the Go successor of FileFlux.

### Added

- **Product core** — MQTT command → strict schema validation → local policy
  decision → controlled rclone execution (argv, never a shell) →
  status/progress/result events → sealed evidence record.
- **CLI** — `run`, `validate-config`, `print-capabilities`, `verify`, `keygen`,
  `version`.
- **Policy engine** — allowlisted actions, source/target roots,
  `max_parallel_jobs`, `max_file_size_mb`, `dry_run_default`, `allow_sync_delete`,
  `allow_broadcast_commands`; `policy_hash` stamped into every result.
- **Evidence model** — results and rejections are sealed as **Trail Evidence
  Record v1** (`trail.evidence/1`), the evidence format shared across the
  Trail projects (reference specification in the upcoming sister project
  trail-evidence): RFC 8785 (JCS) canonical hashing via
  `github.com/gowebpki/jcs` (byte-identical with the reference
  implementation; values needing exact decimals travel as strings), `content_hash`,
  `chain_hash` over a fixed record core, `seq`/`prev_hash` chain with
  `chain_restart`/`anchor_hash` on every process start, `producer`, `time`,
  `actor` and `policy` members, append-only JSONL journal, and optional
  Ed25519 signatures over the ASCII `chain_hash` (`keygen`, `verify --pubkey`).
- **`trailtransfer verify`** — checks every record of a journal and reports
  `schema_invalid`, `hash_mismatch`, `chain_break`, `seq_gap`,
  `signature_invalid` and informational `restart` findings separately; one
  damaged record no longer hides the rest.
- **Schemas** — `schemas/trail-evidence-record.schema.json` (strict generic
  record) and `schemas/transfer-job-result.schema.json` (TrailTransfer result
  payload); committed canonicalisation test vectors under
  `internal/evidence/testdata/vectors.json`.
- **Configuration** — `policy_id` / `TRAILTRANSFER_POLICY_ID` names the policy
  in evidence records (default: the policy file name).
- **Docker** — multi-stage Go build, pinned rclone, distroless non-root runtime,
  one-command `docker compose up --build` demo with Mosquitto and MinIO.
- **Project files** — `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, this changelog,
  GitHub issue/PR templates, CODEOWNERS, `docs/GIT_WORKFLOW.md`,
  `docs/RELEASE.md`, and a `Makefile` (`test`, `lint`, `demo`, `verify-demo`).

### Changed

- Documentation describes the current **Go** implementation
  (`docs/ARCHITECTURE.md`, `docs/CONCEPT.md`) instead of the Rust→Go migration
  blueprint.
- CI runs on `main` and on release tags; `main` is the only long-lived branch
  (see `docs/GIT_WORKFLOW.md`).
- The capabilities event reports `evidence_schema` (`trail.evidence/1`) instead
  of `evidence_schema_version`.
- `.gitignore` hardened to keep secrets, IDE metadata and build artifacts out of
  version control.

### Removed

- The pre-release TrailTransfer evidence envelope (`schema_version`,
  `worker_id`, `issuer`, top-level `recorded_at`/`time_source`, signatures in
  standard base64 over digest bytes) and `schemas/result-envelope.schema.json`.
  No release carried that format; `verify` reports such lines as
  `schema_invalid`. Migration notes: `docs/MIGRATION.md`.
- Tracked `.env` (only `.env.example` ships) and `.idea/` editor metadata,
  including the stale `super-fast-smb-image-uploader.iml`.
- Stale `create_sftp_test_cases.sh` demo helper.

### Notes

- The active runtime is Go only. The original Rust sources are retained as a
  non-production migration reference under `legacy/rust/`.
- TrailTransfer records are tamper-evident, not immutable: WORM retention,
  trusted time and key management remain operator responsibilities. No GxP,
  Part 11 or certification claim is made.

[Unreleased]: https://github.com/RainerGewalt/trailtransfer/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/RainerGewalt/trailtransfer/compare/v0.1.5...v0.2.0
[0.1.5]: https://github.com/RainerGewalt/trailtransfer/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/RainerGewalt/trailtransfer/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/RainerGewalt/trailtransfer/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/RainerGewalt/trailtransfer/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/RainerGewalt/trailtransfer/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/RainerGewalt/trailtransfer/releases/tag/v0.1.0
