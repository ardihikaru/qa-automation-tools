# configstore

## Overview

Package `configstore` keeps the settings an Admin edits in the dashboard sealed in the database
([CONFIGURATION_AND_SECRETS.md](../../../../docs/designs/CONFIGURATION_AND_SECRETS.md)): server
settings (scope `server`, one row per key) and each product's runner env (scope `product:<id>`, one
JSON document under `runner_env`). Used by `cmd/server` (the boot overlay) and `internal/api`
(`config_admin.go`, `runner_env.go`).

## Interface

- `crypto.go`: `LoadKey(raw)` parses `QATOOL_CONFIG_KEY` (32 bytes, base64; `ErrNoKey`, `ErrBadKey`);
  `Key.ID()` (16 hex, a fingerprint of the key); `Key.Seal(scope, key, plaintext)` and `Key.Open(...)`
  (AES-256-GCM, 12-byte random nonce, AAD `scope|key`; any mismatch is `ErrUndecryptable`).
- `registry.go`: `Groups`, `Fixed()`, `Entries(gitHostsValue)` (fixed keys plus one
  `QA_GIT_TOKEN__<SLUG>` per configured host), `Lookup`, `Applicable` (may a stored key be applied at
  boot), `IsHostTokenKey`, `Entry.Check(value)` (trim, 4096 bytes, no control characters, validator).
- `store.go`: `Store{DB, Key}` with `Put` (seal + upsert + audit in one transaction), `Delete` (audit
  only when a row was deleted), `Get` (`ErrNotFound`, `ErrKeyMismatch`, `ErrUndecryptable`,
  `ErrDisabled`), `Rows` (for the overlay), `List` (metadata and a `Version` that changes on every
  write; never a value), `Audit`, `RecordRestart`, `RecordAudit` (an audit row with no sealed value; action `view` added for
  AUTOMATION_PRIVATE_FILES.md), `ProductScope(id)`, `JoinNames`.
- `overlay.go`: `Boot(ctx, store)` loads the key, snapshots the deploy env of every registry key
  (`BaseEnv`), applies every readable `server` row with `os.Setenv`, and returns a `BootState`
  (`BootID`, `Versions`, `Failed`, `Applied`); `Apply` is the pure part; `BootState.Pending(list)`
  is the set of keys whose version differs from boot (set, replaced or cleared since).
- `runnerenv.go`: `RunnerEnv{Vars}` with `Validate` (names, reserved names, 100 variables, 4 KiB per
  value, 32 KiB total, 48 KiB encoded, no control characters but a line break), `Map`, `Marshal`;
  `ParseRunnerEnv`, `ParseDotenv` (the executor's dotenv rules; sensitive-looking names marked
  secret; bad lines by number only), `Merge` (a secret stays secret), `LooksSecret`.

## Invariants

- No function logs, returns in an error, or audits a value. Errors and logs name keys and rules only.
- `config_audit` has no value column; runner env audit rows name the changed variables only.
- Only registry keys are accepted for writes; at boot, only `Applicable` keys are set. A row that
  cannot be opened is skipped and the deploy env value stays in effect.
- A nil `Key` means storage is disabled: nothing is written or opened, metadata still lists.
- The key never leaves the package; `ID()` is a one-way fingerprint.

## Side Effects

- Reads and writes `config_values` and `config_audit` (migrations in `internal/db/migrations.go`).
- `Boot` calls `os.Setenv` for every applied key.

## Verification

- `go test -mod=mod ./internal/services/configstore/` (crypto, registry, overlay, pending, dotenv);
  `TestStoreDB` needs `QA_TEST_MYSQL_DSN` (scratch MySQL).
