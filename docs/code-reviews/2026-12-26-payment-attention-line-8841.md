# Review record: a line on every page while a card payment needs a manager (ut-docs#8841)

**Why.** Payments needing attention is a card inside Settings. Nothing pointed to it, so a paid payment without a sale could wait unseen. universal-till #3136 lists
more of them (a cleared sale at once, an approved payment after a restart) and never sends those back by itself, so somebody must notice.

**What.** `GET /ui/payment-attention-line`, loaded by `base.html` on every page, polled every 60 seconds and asked again at once when a payment is settled (`HX-Trigger`).
Every page, not only the start page: which page comes after sign-in depends on the till's mode. It counts with `attentionLegs`, the function the card itself uses. It needs the refund
permission and the Settings page, as the card does. It has no dismiss button, no amount, and does not use the notification centre (off by default).

**Look at**
1. Cost: one more small request per page and per minute. The query uses `idx_pleg_state`; for anyone without the permissions nothing is read.
2. The poll does not keep a session awake: it is in both poll lists of `internal/auth/middleware.go`.
3. `hx-preserve`: after a change of user without a full page load the line can be up to 60 seconds old. It shows a number only.
4. Refunds already decided (the lower part of the card) are not counted.
5. The two golden sets under `internal/pages/testdata` got the new line of `base.html` by hand, as for earlier lines.

**Tests.** `internal/pages/payment_attention_line_test.go`, red first (404, and no mount in `base.html`). With the permission check removed it fails.

**Looked at in a browser** (throwaway till, sign-in off, two waiting payments): 1024x600, 1280x800, 360x740 and Arabic at 1024x600. The line is 64 to 67 pixels high,
Pay and the basket stay on the screen, nothing scrolls sideways, and the button leads to the two rows. On a phone the second sentence is left out: with it the
line took 139 pixels. Not looked at with a real sign-in; the access rule is covered by the Go test.

**After the independent review (2026-12-26, approved for 13672be32).** When the list cannot be read, the answer is 204, so a line that is shown stays. Before, the empty
answer took it away for up to 60 seconds. Red first: `TestPaymentAttentionLineStaysWhenTheListCannotBeRead`.

Approved for 706cca1dd.

**Merged with #3136 (ut-docs#6577), and three texts corrected after its sandbox run.**
- After New sale on an unclear payment the message also says: "If the card machine still asks for the old amount, cancel it there before the next payment." It is always shown, because New sale does not wait for the plugin, and not
  every plugin can stop the machine (SumUp, ut-docs#8848). The words begin with "if", so they are right for every plugin. The English help page and the CHANGELOG say the same; the other help languages do not have this section.
- A row on the list whose sale was cleared says so. Before, it said that the till had restarted.
- Red first: `TestNewSale_CancelsAPaymentThatMayStillBeWaiting`.
- A locked sale whose payment plugin gives no answer to the status question (the call fails; one that runs out of time keeps the old text, because Pay again can still settle it) has its own text: New sale, look at the payment at the provider, update the
  plugin. Only the text differs: the sale stays locked and nothing is charged or sent back. An answer "pending" keeps the text that asks for Pay again. The reason is a SumUp plugin older than
  1.14.5, so the CHANGELOG says to update it first. Red first: `TestTender_LockedSaleSaysWhatToDoWhenThePluginGivesNoAnswer`. The self-order screen keeps its own text.

Independent review of this step: pending.
