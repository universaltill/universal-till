-- 149_customer_marketing_consent.sql — ut-docs#8120: a customer's marketing
-- consent. NULL = no consent (the default; nothing implies it); a UTC RFC 3339
-- time = consent given then. Personal data like the other contact columns: it
-- syncs to replicas in the admin bundle and is blanked on an erased shell.
ALTER TABLE customers ADD COLUMN marketing_consent_at TEXT;
