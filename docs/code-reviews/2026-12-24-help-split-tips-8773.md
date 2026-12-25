# Self-check: tips and staff pools get their own help topic (ut-docs#8773)

Date: 2026-12-24. Written by the author of the change. **Independent review: pending.**

- `web/help/en/reports.md` was 62,983 characters with its header. The cloud help index refuses a topic over 60,000, so its refresh failed. Nobody had a card or a pull request for it.
- The two sections "Worker tip and service-charge payouts (Tips tab)" and "Yüzde usulü pool distribution (Türkiye)" moved word for word to a new topic, `web/help/en/tips.md`. `reports.md` links to it and is 53,000 characters now.
- Compared line by line: only the header keywords, the picture's file name and the two "see Report retention above" references differ. Those two are links to the Reports topic now.
- The picture `reports-payees.png` is the same file under the name `tips-payees.png`, because a picture must carry its topic's name. No screen changed and nothing was captured again.
- The `?` button on the Reports page still opens the Reports topic, which links to the new one.
- The German, Turkish, Persian and Arabic Reports topics keep their own tips sections. In those languages the new topic shows in English until it is translated.

Risk: ut-cloud serves only the topics in `internal/helpdocs/allowlist.txt`. Until `tips` is added there, the assistant connector cannot find this text.
