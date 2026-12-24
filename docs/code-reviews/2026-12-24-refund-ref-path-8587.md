# Refund reference in the URL path (ut-docs#8587)

**Change.** `connect.relay_refund.ref` of exactly `/params/<name>` is read from the relay call's path
parameter instead of the body (`internal/paybroker/relay.go`, `refundReference`). Contract:
`payment-provider-contract.md`, core seams section G (Proposed).

**Why it matters for money.** Core must see which payment a refund names. With such a `ref` the old code looked in
the *body*, so a body field `params.id` with the right payment passed the check while the URL could name another one.
The red test showed that call reaching the cloud. Now the value that goes into the URL is the one checked.

**Risks to look at**
- A provider with a body field really called `params` can no longer name it with a two-part pointer. No plugin does.
- The cloud checks the amount ceiling, not the reference (as for every relay provider); the till is the only reference check.

**Tests.** Red first: `reference only in body: err = <nil>, want ErrForeignPI`, `a refused refund reached the cloud`.
Green: `go test ./internal/paybroker/`. Not tested against a provider: only against a fake.

Independent review: pending.
