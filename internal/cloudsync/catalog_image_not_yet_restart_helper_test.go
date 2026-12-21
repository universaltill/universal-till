package cloudsync

// simulateTillRestart stands for a till restart: the grace's first-seen time
// lives in the database (review 1220 S2), so the process keeps nothing about
// waiting set_catalog_image directives that a restart could lose.
func simulateTillRestart() {}
