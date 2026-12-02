package signingdevice

// HasSession reports a live wizard session (tests only: nothing in the product
// needs it; the idle TTL is applied first, as every other entry point does).
func (w *Wizard) HasSession() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireLocked()
	return w.s != nil
}
