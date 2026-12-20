package cloudsync

// simulateTillRestart drops everything the process keeps in memory about
// waiting set_catalog_image directives, as a till restart does.
func simulateTillRestart() { notYetSeen.Clear() }
