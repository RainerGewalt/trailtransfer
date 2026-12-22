# Evidence Model

TrailTransfer turns each terminal job outcome into a **hash-chained,
independently verifiable record**, so that a transfer leaves a record whose
later changes can be detected, not only a log line. Verification needs no
database, no cloud and no broker.

The record format is the **Trail Evidence Record v1** (`trail.evidence/1`),
the shared evidence format of the Trail projects. Its reference specification
and test vectors live in the sister project
[trail-evidence](https://github.com/RainerGewalt/trail-evidence), whose
verifiers (Go, Python, browser) also check TrailTransfer journals; this
document describes the format as TrailTransfer implements it, and `internal/evidence/testdata/vectors.json` holds the vectors this
implementation produces. The JSON Schemas are in
[`../schemas/trail-evidence-record.schema.json`](../schemas/trail-evidence-record.schema.json)
(generic record) and
[`../schemas/transfer-job-result.schema.json`](../schemas/transfer-job-result.schema.json)
(TrailTransfer's result payload on top of it).

## The chain, in one picture

```
command (untrusted) ─▶ policy decision ─▶ rclone run ─▶ result payload
                                                              │  seal
                                                              ▼
   record N-1 ──chain_hash──▶ prev_hash │ record N │ chain_hash ──▶ prev_hash │ record N+1
                             (seq n-1)              (seq n)                    (seq n+1)
                         append-only JSONL journal (fsync)  ──▶  trailtransfer verify
```

Each result is wrapped in a **record** and linked to the previous one, so
removing, altering or reordering any record breaks the chain and is detected
by `verify`.

## What gets a record

A record is written for every job the worker handles: completed, failed and
cancelled jobs (`transfer.job.result`), jobs refused by the schema or the
policy (`transfer.job.rejected`), and, with a journal, jobs the worker did
not see to their end (`transfer.job.interrupted`): ended by a shutdown
(`reason: worker_shutdown`), or found unfinished by the next start after a
crash, a kill or a power loss (`reason: worker_restart`).

An interrupted record is evidence that the job was admitted and that the
worker has no outcome for it. It is not evidence of what rclone did: all,
some or none of the files can be at the target, and for `move` and `sync`
files can be gone from the source or the target. Its counters hold the last
progress the worker saw (zero when the record is sealed by a later start)
and are not a count of what arrived. There is no record in these cases:

- a command without a `job_id`, or with one that is not 1 to 128 characters
  from `A-Z a-z 0-9 . _ -`: it has no topic to be answered on and is logged
  and dropped;
- a job that is still running when a worker without a journal stops;
- an outcome that cannot be written to the journal: the worker then
  publishes nothing unsealed, logs the error, reports `unhealthy` and refuses
  every further job until it is restarted, so the gap is visible instead of
  growing.

Status queries and cancel commands are control actions and are not sealed.

## The record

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
  "payload": { "…the result event: action, source, target, status, counters,
                command_hash, policy_version, policy_hash, worker_version…" },
  "content_hash": "sha256:…",
  "chain_hash": "sha256:…",
  "job_id": "job-001",
  "chain_restart": true,
  "anchor_hash": "sha256:…",
  "signature": { "alg": "ed25519", "key_id": "ed25519:…", "sig": "…" }
}
```

| Member | TrailTransfer fills it with |
|---|---|
| `schema` | always `trail.evidence/1` |
| `producer` | `kind` `transfer-worker`, `id` = `worker_id`, `version` = build version |
| `stream_id` | `worker_id`; one worker is one stream |
| `seq` | `"0"` for the first record of a stream, then +1 per record; a decimal string within the uint64 range, because a JSON number beyond 2^53 is rounded by canonicalisation. TrailTransfer 0.2.0 and earlier wrote a JSON number, see [MIGRATION.md](MIGRATION.md) |
| `prev_hash` | `chain_hash` of the previous record; all zeros (genesis) for the first |
| `event_type` | `transfer.job.result` for completed, failed and cancelled jobs; `transfer.job.rejected` for jobs turned away by schema or policy; `transfer.job.interrupted` for jobs the worker did not see to their end |
| `time` | `recorded_at` = sealing time in RFC 3339 UTC; `source` = `system` |
| `actor` | `auth` `self-declared` with `id` = the command's `operator`, or `auth` `none` |
| `policy` | `id` = `policy_id` from the config (default: the policy file name), `version` = `policy_version`, `hash` = SHA-256 of the policy file bytes, `kind` `transfer-policy` |
| `payload` | the result event, unchanged, including `command_hash` and `worker_version`; for a job that ran also `dry_run` and, under a size limit, `max_file_size_mb` (see below) |
| `content_hash` | `SHA-256(JCS(payload))` |
| `chain_hash` | `SHA-256(JCS(core))`, see below |
| `job_id` | the job's id, for lookup; not part of the core |
| `chain_restart`, `anchor_hash` | present on the first record of each process, see "Restarts" |
| `signature` | optional Ed25519 signature, see "Signing" |

- **Canonicalisation:** [RFC 8785 JSON Canonicalization Scheme (JCS)](https://www.rfc-editor.org/rfc/rfc8785)
  gives deterministic bytes regardless of key order, so hashes are stable and
  reproducible by anyone. TrailTransfer uses `github.com/gowebpki/jcs`, the
  same library as the trail-evidence reference implementation, so both
  canonicalise byte for byte identically.
- **Numbers:** RFC 8785 renders numbers with ES6 semantics. Integers outside
  ±2^53 lose precision (2^53+1 canonicalises to 9007199254740992) and floating
  point values are re-rendered. Any payload value whose exact decimal
  rendering matters, such as integers beyond ±2^53 or rounding-relevant
  floats, must be transported as a **string**. TrailTransfer's own result
  payload contains only small integers (counters, byte totals, exit codes);
  `bytes_transferred` would only reach 2^53 at about 9 PB per job.
- **content_hash** proves the payload was not altered.
- **chain_hash** covers exactly the core members `schema`, `producer`,
  `stream_id`, `seq`, `prev_hash`, `event_type`, `time`, `actor`, `policy`,
  `content_hash`, plus `chain_restart`, `anchor_hash` and `profile` when
  present. The payload enters through `content_hash`; `job_id`, `signature`
  and `context` are outside the core.
- The envelope is closed to the members listed in the record schema.
  Verification rejects unknown top-level members and duplicate JSON member
  names at any depth. `context` is an allowed informational member, but is
  outside the hashes and is not integrity-protected.
- `profile` is an optional payload-schema identifier. When present it is
  validated and included in `chain_hash`, as defined by the supported Trail
  Evidence record profile. TrailTransfer's sealed output does not add it.
- **Hashes** are written as `sha256:` followed by 64 lowercase hex characters.

## What the payload says about a run

- `source` and `target` are the normalised form that the policy checked and
  rclone received (repeated `/`, `.` segments and a trailing `/` removed);
  `command_hash` is the hash of the command as it arrived.
- `dry_run` is `true` when rclone ran with `--dry-run`. A dry run transfers
  nothing, so `files_transferred` and `bytes_transferred` are 0 and
  `files_total` counts the files rclone would have transferred. Records
  written by 0.1.1 and earlier have no `dry_run` and count a dry run like a
  transfer.
- `max_file_size_mb` is present when the policy's limit applied. rclone
  skips larger files without an error and without counting them, so a
  `completed` record with this field may have left files behind.
- `files_transferred`, `bytes_transferred` and `rclone_exit_code` are what
  rclone reported. They are not a check of the files at the target; a
  per-file manifest is planned in
  [#2](https://github.com/RainerGewalt/trailtransfer/issues/2).

## Restarts

Every process start is a **chain restart**. The first record a worker seals
after starting carries `chain_restart: true` and `anchor_hash`:

- with an existing journal, `anchor_hash` is the `chain_hash` of the last
  record in the file, `seq` continues after it, and `prev_hash` equals
  `anchor_hash`;
- with an empty or missing journal, and in the in-memory mode without a
  journal, `anchor_hash` is the genesis hash and `seq` starts at 0.

`verify` reports restarts separately from breaks, as a notice. A restart
whose `anchor_hash` is neither the previous record's `chain_hash` nor genesis
is a `chain_break`; a restart whose `prev_hash` differs from `anchor_hash` is
`schema_invalid`. A restart anchored at genesis is accepted anywhere, as the
specification says: the producer states that it knew no predecessor.

A journal whose last line cannot be read is not extended; the worker refuses
to start on top of it so that the damage stays visible.

## The journal

Set `TRAILTRANSFER_EVIDENCE_JOURNAL=/data/evidence/journal.jsonl` on a
writable, ideally WORM, volume. Each sealed record is appended as one JSON
line (UTF-8, `\n`) and `fsync`'d. Without a journal the chain links records
within one process lifetime only; enable the journal for durable evidence.

## Verification

`trailtransfer verify` runs the Go reference verifier of trail-evidence
(module `github.com/RainerGewalt/trail-evidence/go`, version in `go.mod`), so
without `--pubkey` it and `trail-evidence verify` report the same record
states, findings, verdict and exit code; with a key it asks for more, see
below. Records are sealed by TrailTransfer's own code, so the
program that wrote a journal and the code that judges it are separate. The
normative text is
[SPEC.md, section 6](https://github.com/RainerGewalt/trail-evidence/blob/main/SPEC.md#6-verification).

```bash
trailtransfer verify /data/evidence/journal.jsonl
# OK: 42 record(s), 3 restart(s)                       (exit 0)
#   states: 42 valid, 0 invalid, 0 unknown, 0 outside_scope
#   restart            3
# not checked:
#   - signatures: the records are not signed
#   - records cut off after the last record, or a journal replaced as a whole: compare the last chain_hash with a copy kept outside the journal
#   - the transferred files themselves: the journal holds no file manifest
#
# FAIL: 42 record(s), 3 restart(s)                     (exit 1)
#   states: 41 valid, 1 invalid, 0 unknown, 0 outside_scope
#   hash_mismatch      2
#   - record #17 (seq 17): hash_mismatch: content_hash mismatch: recorded sha256:…, computed sha256:…
#   - record #17 (seq 17): hash_mismatch: chain_hash mismatch: recorded sha256:…, computed sha256:…
#
# INCOMPLETE: 41 record(s), 3 restart(s)               (exit 3)
#   states: 40 valid, 0 invalid, 1 unknown, 0 outside_scope
#   seq_gap            1
#   - record #17 (seq 18): seq_gap: seq 18 after seq 16, …
```

Every record is in one of four states:

| State | Meaning |
|---|---|
| `valid` | every check that applies ran and passed |
| `invalid` | at least one check failed |
| `unknown` | the record's own hashes are correct, but its predecessor is not in the journal |
| `outside_scope` | its `schema` names another format or major version; it was not checked |

The verdict of the journal follows from the states:

| Verdict | Output | Condition | Exit code |
|---|---|---|---|
| `valid` | `OK` | every record is `valid` | 0 |
| `invalid` | `FAIL` | at least one record is `invalid` | 1 |
| `incomplete` | `INCOMPLETE` | none is `invalid`, but one is `unknown` or `outside_scope`, or there is no record | 3 |
| none | error message | the journal cannot be read, or a usage error | 2 |

`incomplete` fails. A record removed from the middle of a journal makes its
successor `unknown`, so accepting that by default would let the deletion pass.
`--allow-incomplete` accepts it (`INCOMPLETE (allowed)`, exit code 0) for
journals that are known to be incomplete, such as rotated logs; it never
accepts an `invalid` record or an empty file. `--strict` states the default
and cannot be combined with it. `--require-known-profiles` also fails records
with a payload profile the verifier does not know (TrailTransfer writes none).
`--json` writes the report as `trail-evidence verify --json` does. The printed
report escapes control characters and shortens long values from the journal.

The findings behind the states:

| Finding | Effect | Check |
|---|---|---|
| `schema_invalid` | invalid | one JSON object per line, known members only, no duplicate names, required members, formats and enumerations |
| `hash_mismatch` | invalid | `content_hash` recomputed from `payload` and `chain_hash` from the core equal the stored values |
| `chain_break` | invalid | `prev_hash` or a restart's anchor does not link to the predecessor that is present |
| `seq_mismatch` | invalid | `seq` repeats, goes back, or skips although `prev_hash` links to the predecessor |
| `signature_invalid` | invalid | with `--pubkey`: a signature is missing or does not verify |
| `profile_invalid` | invalid | the payload violates the schema of a known profile |
| `seq_gap` | unknown | records are missing before this one |
| `outside_scope` | outside_scope | another format or major version |
| `restart`, `after_unknown`, `legacy_integer_seq`, `number_precision`, `profile_unknown` | notice | see the specification |

After the verdict, `verify` lists what it did not check. If a stream begins
with a restart anchored at a `chain_hash` other than genesis, the file starts
in the middle of the stream: `verify` notes "previous segment not in this
journal", because the records before it are not there to check. A journal may
hold several streams; each `stream_id` is its own chain. Every record is
checked; one damaged record does not hide the rest.

## Signing (Ed25519, optional)

Generate a key pair and run the worker with the private key; every record is
then signed over the **ASCII bytes of the `chain_hash` string**. The signature
is base64url without padding. A signature shows which key sealed a record, and
someone who can write the journal but lacks the key cannot forge one. It does
not show which person acted.

With `--pubkey`, every record must carry a signature that verifies with that
key. A record without one fails with `signature_invalid` and the message
"record is not signed", a signature that does not verify with the message
"signature does not verify with key …"; the summary line counts the verified
signatures and the unsigned records. A journal rewritten without signatures
therefore does not pass with the operator's key; the reference verifier needs
`--require-signatures` for this.

With a key, `verify` adds two rules to the reference verifier, so that a
signed journal cannot be padded with lines its key holder did not put there:

- A record that repeats the `chain_hash` of an earlier one is `chain_break`. A
  copy of signed records keeps valid signatures, and a copy that begins at a
  restart anchored at genesis links up for the specification.
- With `--allow-incomplete`, a record outside the scope of the verifier is
  `signature_invalid`, since its signature cannot be checked.

Without a key the report is the reference verifier's.

`verify` keeps a result for every record, so its memory grows with the
journal: about 0.4 KB per record, 0.6 KB with `--pubkey`, measured on 200,000
records without findings. A journal in which signing
was switched on later fails with the key too, so start a new journal when you
enable signing. Without `--pubkey`, unsigned journals verify as before and
present signatures are not checked.

```bash
trailtransfer keygen --out worker-01           # writes worker-01.key / worker-01.pub
TRAILTRANSFER_SIGNING_KEY=worker-01.key trailtransfer run --config config.yaml
trailtransfer verify --pubkey worker-01.pub /data/evidence/journal.jsonl
# OK: 42 record(s), 3 restart(s), 42 signature(s) verified
```

`keygen` does not overwrite: if `worker-01.key` or `worker-01.pub` exists, it
stops and writes nothing. Journals signed with a key can only be checked
with its public half, so replacing a pair is a deliberate step with a new
name.

Keep the private key on the worker (or in an HSM/KMS in production) and
distribute only the public key to reviewers. `key_id` is a short digest of
the public key; key rotation and revocation are operator processes that this
release does not automate.

## Attribution and time: the honest limits

- **actor** is *self-declared* via the command's `operator` field. MQTT 3.1.1
  does not forward the publisher's authenticated identity to subscribers, so
  strong attribution is a broker or governance responsibility: broker ACLs,
  mTLS, MQTT 5 user properties, or TrailMQ. The record says so in
  `actor.auth`.
- **time.source** is `system`: `recorded_at` is the host clock at sealing
  time, so keep the host clock synchronised, for example with NTP. Trusted
  timestamps (RFC 3161) and the `tsa` source are not implemented.
- The chain proves integrity and order of the records TrailTransfer wrote. It
  does not prove the content of the transferred files; a per-file manifest is
  future work.

## Threat coverage and what closes the gaps

| Threat | Detected? | Finding |
|---|---|---|
| A record altered | yes | `hash_mismatch` |
| A record deleted | yes | `seq_gap`: its successor is `unknown`, verdict `incomplete` |
| A record inserted, reordered, or deleted and its successor re-sealed | yes | `chain_break` or `seq_mismatch` |
| A segment hidden behind a forged restart | with signing | without a key an actor who can re-seal the restart record can also anchor it at genesis or at the last record left, and the chain is consistent; `verify --pubkey` rejects the unsigned or wrongly signed record |
| Signed records copied and inserted again | with signing | `chain_break` with `verify --pubkey`; without a key, and for the reference verifier, a copy that begins at a restart anchored at genesis is accepted |
| A segment that begins at a restart anchored at genesis, moved, removed, or brought in from another journal of the same key | no | such a restart does not tie the segment to what stands before it; only an anchor outside the journal shows the difference. Use one key per worker |
| In a journal of several streams, a whole stream or the end of a stream that never resumes, removed | no | streams are not linked to each other, also with `--pubkey`; anchor the latest `chain_hash` of every stream outside the journal |
| Records cut off at the start of the journal, up to a restart | noted | the chain is intact, so the verdict is `OK`; `verify` notes "previous segment not in this journal"; whether records were removed needs an anchor outside the journal |
| Records cut off at the end of the journal | no | anchor the latest `chain_hash` outside the journal (WORM storage, RFC 3161 timestamp; neither is implemented) |
| The journal replaced as a whole by a new one | no | a new journal starts at genesis like a fresh worker; only an anchor outside the journal shows the difference |
| An empty journal | yes | `INCOMPLETE`, exit code 3 |
| Whole-suffix rewrite with forged signatures | with signing | `signature_invalid` with `verify --pubkey` |
| Whole-suffix rewrite with the signatures removed | with signing | `signature_invalid` ("record is not signed") with `verify --pubkey`, which requires a valid signature on every record |
| Which key sealed a record | with signing | Ed25519 signature with `key_id`; the key belongs to the worker, not to a person |
| Content of the transferred files | no | `command_hash` fixes the instruction and the counters are rclone's; a file manifest is planned ([#2](https://github.com/RainerGewalt/trailtransfer/issues/2)) |

## What the operator provides

The journal makes later changes detectable; it does not prevent them, and it
does not keep itself. A deployment that relies on the journal needs, from the
operator:

- a synchronised host clock;
- broker authentication and ACLs, so that only authorised senders can publish
  commands, and a trusted network path to the broker (the worker has no TLS,
  see [`../SECURITY.md`](../SECURITY.md));
- storage for the journal that the worker can append to and others cannot
  rewrite, for example a WORM volume, plus backups and a retention period;
- a copy of the latest `chain_hash` outside the journal when records cut off
  at the end must be detectable;
- protection, rotation and distribution of the signing key, if signing is
  used;
- a process for reviewing the journal with `trailtransfer verify`.

## Pre-release format

Journals written before v0.1.0 used a TrailTransfer-specific envelope
(`schema_version`, `worker_id`, `issuer`, `recorded_at` at the top level,
signatures over the digest bytes in standard base64). `verify` reports those
lines as `schema_invalid` with a pointer to
[`MIGRATION.md`](MIGRATION.md); there was no release, so no converter ships.
