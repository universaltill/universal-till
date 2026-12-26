# A till registers itself in every country

The country list that stopped this is removed (`enroll.DenyCountries`, with its guard reason). Every other guard is
unchanged: release build, demo, never-register, stopped, setup, notice, replica.

Merge after the matching ut-cloud change is live: an older cloud answers such a till 403, and the loop then stops until
a restart.

Tests: guard table, `EnsureRegistered`, start-up check-in; red first (`ReportingAllowed = false, "country_denied"`).

Independent review: approved.
