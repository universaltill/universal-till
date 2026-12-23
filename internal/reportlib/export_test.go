package reportlib

// Builds is how many rollups were built (not served from the cache).
func (c *AggregateCache) Builds() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.builds
}
