# Registers from Manage shop (ut-docs#3387, part 3)

Independent review: `ad619dbce31664caa`, 27 December. Not approved at `dec058cd8`; the answers are below, second round pending.

Answers to the review:

- Shifts stay on the till they were opened on, so the main till cannot see one on an additional till. A register is
  now not retired while its till is live (`registerTillLive`: enrolled, and not an old entry of the account), checked
  again in the transaction; reason `registers.error.retire_in_use`. The till's own Registers page has the same rule.
- With no account list at hand an enrolled till counts as live. The way out needs no internet: removing the till on the
  main till retires its register, or frees it when unsent sales held it.
- Known: a till removed online that was seen here in the last day has no Remove button (ut-docs#7305), so its register
  waits up to a day.
- `new_id` must be a UUID. The four new texts have their entries in `web/i18n-meta/en.meta.json`.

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
