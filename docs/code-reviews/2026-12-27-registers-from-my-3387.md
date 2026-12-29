# Registers from Manage shop (ut-docs#3387, part 3)

Independent review: `ad619dbce31664caa`, 27 December. **Approved** at `6d4b4c8fdfcb458b475a4bef3fc183725df2d6c5`, after
three rounds that were not (`dec058cd8`, `44feb676d`, `0b6dca093`); the answers are below. The two commits on top are
**approved** at `ee16b24b439413e6b2ad76bbd331df0e17522f22`, no findings.

When a register is free:

- Shifts stay on the till they were opened on, and a manager can put a till on another register after it joined. So each
  additional till reports over the link the registers it sells on: the one it is set to and any with a shift open there
  (`fleetlink.Report.Registers`). It does so on connect, at once when the register is changed, and at the usual check.
- A person's retire, from my. or on the Registers page, needs every enrolled till to be linked now and on another
  register. On it: `registers.error.retire_in_use`. Off, or too old to report: `registers.error.retire_tills_unknown`.
  Compared in the retire's own transaction (`RetireOpts.TillsOn`).
- A till that became the main till still has its own row in its list and does not ask itself. Its own register and open
  shifts have refusals of their own; every other till is still asked. At the approved hash, becoming the main
  till still cleared the till's own register, as before. The next commit keeps it, as ADR-0234 says (`sync.till_register_id`):
  nobody is asked for what the till knows, and its register is refused as its own.
- A new link starts without what the till said over the old one, and opening a shift is told to the main till at once.
- No exception for a register that looks quiet: the sales of an additional till arrive on the main till without their
  register (`applyJournal`), so a busy one can look unused.
- The way out for a lost till needs no internet: removing it on the main till retires its register, or frees it when
  unsent sales held it. An old entry of the account counts as on no register.
- Known: a till removed online that was seen here in the last day has no Remove button (ut-docs#7305), so its register
  waits up to a day. A till that is moved within the seconds before the main till notices a dead link is not seen.
- Not in this change, and older than it: the automatic clean-up and the retire that follows removing a till go by the
  register a till joined with. They can retire one another till was moved to; the clean-up's 30 days without a sale have
  the weakness above. Own card, ut-docs#9001, for 0.48.0.

Other answers: `new_id` must be a UUID. The new texts have their entries in `web/i18n-meta/en.meta.json`.

What it does:

- `save_register` adds (`new_id`, `name`) or renames (`id`, `name`, `expect_name`); `retire_register` retires
  (`register_id`, `expect_name`). Main till only. Nothing is ever deleted.
- The cloud chooses the id of a new register, so the same message delivered twice adds one.
- A rename or retire names the register as the person saw it. Another name on the till: nothing changes, reason
  `registers.error.changed`. The name is compared in the UPDATE itself, so a rename at the till in the same moment is
  never overwritten.
- The till's own rules refuse a retire, through the same `POSRepo.RetireRegister` as its page: its own register, the last
  active one, an open shift, sales not sent yet. Each refusal carries the page's own text key.
- A name another register has, retired ones included, is refused with `registers.error.name_used`.

Personal data: a register's name is what the shop typed. The audit row holds the name.
