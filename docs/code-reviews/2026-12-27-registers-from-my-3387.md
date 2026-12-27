# Registers from Manage shop (ut-docs#3387, part 3)

Independent review: pending.

- `save_register` adds (`new_id`, `name`) or renames (`id`, `name`, `expect_name`); `retire_register` retires
  (`register_id`, `expect_name`). Main till only. Nothing is ever deleted.
- The cloud chooses the id of a new register, so the same message delivered twice adds one.
- A rename or retire names the register as the person saw it. Another name on the till: nothing changes, reason
  `registers.error.changed`.
- The till's own rules refuse a retire, through the same `POSRepo.RetireRegister` as its page: its own register, the last
  active one, an open shift, sales not sent yet. Each refusal carries the page's own text key.
- A name another register has, retired ones included, is refused with `registers.error.name_used`.

Known limit: the name is compared just before the write, not in the same transaction. A rename on the till in that moment
would be overwritten.

Personal data: a register's name is what the shop typed. The audit row holds the name.
