package keypull

// Statuses lists every label held. Test-only: production code reads one
// label at a time through Status, so the deadcode baseline stays clean.
func (c *Client) Statuses() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, v := range c.status {
		out = append(out, v)
	}
	return out
}
