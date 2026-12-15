package pages

// Test-only helpers of the #7087 marker (kept out of the binary: the deadcode
// guard counts a helper only tests call as unreachable).

func (s *replacePendingStore) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

func (s *replacePendingStore) reset() {
	s.mu.Lock()
	s.m = nil
	s.mu.Unlock()
}
