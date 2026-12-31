---
name: verify-ledger
description: Check settlement safety after changes to admission, frozen events, commit handling, retries or startup recovery.
---

# Verify ledger settlement

Run from the repo root on Linux with the Go toolchain required by `go.mod` and cached modules. The tests use disposable SQLite files and a loopback upstream.

```sh
GOPROXY=off go test -count=1 -v ./internal/ledger ./internal/relay -run '^Test(SettlementModel.*|TerminalPersistence|RetryBudget|SQLiteCrashDuringReplay|FinancialFailurePausesAdmission)$'
```

Look for `fixed point` and both packages passing. `internal/ledger/model_test.go` searches every reachable state and checks every edge, including cycles. A pass covers the model. `model_linux_test.go` compares selected paths with SQL rows, account deltas and Pipeline state. CommitHook forces rollback. WALHook returns an error after commit. The relay test counts upstream calls across a real financial retry.

## Contract and code map

Synced at `f6a8db23ee3d94d6dab87b5eeb90630823bb0351`. Paths below are relative to `internal/`.

| Promise | Code |
| --- | --- |
| Dispatch needs an acknowledged intent. Financial retries never start another upstream call. | `relay/prepare.go` prepare, `relay/permit.go` permit, `relay/service.go` RunRetries, `ledger/ledger.go` admit |
| Retry the frozen UUID and payload. Reject conflicting replays. A lost reply can delay confirmation but cannot cause another debit. | `ledger/event.go` Meter, `ledger/ledger.go` claimIntent and Persist, `ledger/pipeline.go` Finish, detached and retryDue |
| A positive charge commits the fact, one receipt, both account changes and intent deletion together. An unknown amount retires the intent with a fact but no receipt or debit. | `ledger/ledger.go` Persist, `ledger/settle.go` settle |
| Exhaustion leaves work pending. Startup marks open intents orphaned and preserves reconciliation marks without creating charges. | `ledger/pipeline.go` mark, retryDue, Drain and Start |

The model assumes one process, exclusive startup, one unique UUID and one terminal producer. A dispatch represents the whole relay attempt sequence. SQL transactions are atomic. Commit and reply are separate steps. The model allows one initial attempt and `len(delays)` retries, ignoring elapsed time. Crashes clear memory.

Each frozen payload has a symbolic digest: `priced` for a positive charge of one unit, `unknown` for a missing amount, `changed` for a conflict. Zero amounts and undispatched terminals are outside the graph. `TestTerminalPersistence` also checks the stored reconciliation payload. The model does not prove eventual progress, concurrent admissions, routing retries, pricing arithmetic, PostgreSQL behavior or arbitrary Go schedules.

## Read and maintain

Read a failure left to right. The first path is shortest by action count. For a positive charge, `commit Persist -> lose Persist reply -> commit Persist` must leave one receipt and one debit even before the final acknowledgement. Compare the printed states with the mapped code and reproduce the path in the SQLite tests. Report a feasible violation rather than weakening the check.

After edits, diff the mapped code from the sync commit. Update actions, bounds and bridge paths for changed behavior. Change a promise only with evidence of a contract change. Check that a deliberate break fails, restore it and rerun. Advance the sync commit only after confirming the mapping. Use `/maintain-formal-verification-skill` for changes that skipped this check.
