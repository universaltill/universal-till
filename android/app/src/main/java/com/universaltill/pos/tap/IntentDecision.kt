package com.universaltill.pos.tap

/** The PaymentIntent statuses the decision table distinguishes; anything else is [OTHER] (processing, requires_capture...). */
enum class IntentStatus { REQUIRES_PAYMENT_METHOD, CANCELED, SUCCEEDED, OTHER }

/**
 * The retrieve-result decision table, factored out of StripeTerminalReader (ut-docs#7093) so the phone Tap to Pay
 * adapter and the on-reader Apps on Devices adapter use ONE copy (ADR-0235 D4: the adapters hold no decisions).
 *
 * Same table as the iOS coordinator: money that moved on this key is never collected again, never reported declined,
 * and a mismatch on an untouched intent is a plain refusal. Pure, so the JVM tests pin every row.
 */
object IntentDecision {
    /**
     * [id] is the intent's id (null = take [knownId], the client secret's prefix). [intentAmount]/[intentCurrency] are
     * what the read-back intent holds; [session] is what the cloud said it created; [amountMinor]/[currency] what the
     * sale asked for.
     */
    fun fromRetrieved(
        knownId: String,
        id: String?,
        status: IntentStatus,
        intentAmount: Long,
        intentCurrency: String,
        latestChargeId: String?,
        session: CloudSession,
        amountMinor: Long,
        currency: String,
    ): IntentResult {
        val iid = id ?: knownId
        val same =
            intentAmount == amountMinor &&
                intentCurrency.equals(currency, ignoreCase = true) &&
                (session.amountMinor == null || session.amountMinor == amountMinor) &&
                (session.currency == null || session.currency.equals(currency, ignoreCase = true))
        return when (status) {
            IntentStatus.REQUIRES_PAYMENT_METHOD -> if (same) IntentResult.Created(iid) else IntentResult.Failed("not_ready")
            IntentStatus.CANCELED -> IntentResult.Failed("intent_canceled")
            IntentStatus.SUCCEEDED ->
                if (same) IntentResult.Settled(iid, latestChargeId, null, null) else IntentResult.Unresolved(iid, "amount_mismatch")
            // processing, requires_capture, requires_confirmation, anything unrecognised
            IntentStatus.OTHER -> IntentResult.Unresolved(iid, if (same) "outcome_unknown" else "amount_mismatch")
        }
    }

    /** The read-back itself failed: the intent may exist and may have moved money. */
    fun readFailed(knownId: String): IntentResult = IntentResult.Unresolved(knownId, "outcome_unknown")
}
