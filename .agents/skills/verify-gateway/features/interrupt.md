# Interrupt and continue a response

A client can interrupt a live response without losing an already delivered completion.

## Sub-features

- `ack-order` handles early, late, missing and foreign acknowledgments.
- `invalid-suffix` closes the socket on an invalid frame without undoing a delivered completion.
- `disconnect` distinguishes completion from an unconfirmed interruption.

## How to get to it (user POV)

Open `/v1/responses` over WebSocket. Send `response.create`, wait for `response.created`, then send `response.interrupt` with that response ID.

## Driving it with verify

Preconditions: `"$v" interrupt` can open local WebSocket pairs.

- **ACK order.** `TestWSInterruptOrder` checks 8 cases. The client sees both frames in the order sent. In either order, a completed response or an accepted interruption costs `0.006` and leaves `9.994`. A failed acknowledgment of an interrupted response costs zero and leaves `10`. Only completed/failed and interrupted/accepted return the socket to the pool.
- **Invalid frame.** `TestInterruptInvalidSuffix` checks 15 cases across five interrupt states. An out-of-order frame, an ACK without an ID or metadata for another response closes the connection and discards the socket. A delivered completion stays completed. Other states report `invalid_interrupt_event`.
- **Continue.** In `"$v" interrupt`, `TestInterrupt` checks that matching acknowledgments allow reuse and a foreign ID fails. `TestWSContinuationBeforeAck` checks the completed turn settles before the next create proceeds.
- **Disconnect.** `TestWSCompletedDisconnectDuringAck` preserves the delivered charge of `0.006`. Both `TestWSInterruptedDisconnectDuringAck` subtests record zero cost and discard the socket. The accepted and failed acknowledgments yield distinct upstream outcomes.

## Gotchas

Require passes in both `internal/ws` and `internal/relay`. Final usage does not prove delivery or acknowledgment.
