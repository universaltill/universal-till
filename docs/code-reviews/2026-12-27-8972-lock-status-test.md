# Review record: the stock dialog's keyboard test scrolls on every try (ut-docs#8972)

**Problem.** "item + stock: Save / Submit are not covered by the on-screen
keyboard" failed on main on all three tries and held v0.46.3. The till was
right. 60 ms after the keyboard opens the till scrolls the typed field back
into view (`web/public/osk.js`). The test scrolled to Submit once. When the
till's scroll came second, Submit was out of view and stayed there.

**Change.** Test only: the scroll to Submit is inside `expect.poll`, so each
try scrolls first and then measures. What is checked is unchanged.

**Proof.** With the order forced, the old test fails 3 of 3 and the repaired
one passes 3 of 3 (comment on the card). CI runs the repaired test 20 times,
and once with a Submit that cannot be scrolled, which must fail. That proof is
a commit of its own on the draft PR and is taken out before the merge.

**Other tests.** All tests that scroll near an open keyboard were read. None
has this fault: `payment-overlay-osk-1385` already scrolls on every try,
`pin-dialog-above-osk-5304` scrolls to the field the till itself scrolls to,
and the others scroll before the keyboard opens or measure nothing after it.
