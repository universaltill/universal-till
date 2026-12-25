# tax-tr 0.1.2: every refusal carries a reason code

**Why.** The till now treats a refund refusal without a definite code as unknown and keeps the refund open (universal-till PR 3128). This plugin exited 1 with no
output, so every plain refusal would have locked the sale's refunds.

**Change.** `okc.RefundRefusal` / `okc.SaleRefusal` map the driver error to a `decline_code`; `ErrNotConnected` splits "never connected" from "sent, no answer".

**Risks to check**
- `ok:false` from a bridge is taken as final. The bridge protocol told bridges to answer `ok:false` instead of timing out; it is tightened in ut-docs PR 8775:
  `ok:false` only when the device certainly did not take the request, otherwise close the connection.
- A SALE that was sent and got no clear answer is now `outcome_unknown` (was a plain decline). The sale stays locked and a retry repeats the same `request_id`, which
  the device must answer with the first receipt. No sale is recorded without a receipt, as before.
- The same code works on an older till, which already knows `outcome_unknown`.

**Tests**: `okc/outcome_test.go` against the simulator, red first (`answer "": unexpected end of JSON input`). No real device.

Independent review: pending.
