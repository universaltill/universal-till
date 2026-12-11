package plugins

// Loaded reports whether pluginID@version is compiled in this runtime.
func (w *WasmRuntime) Loaded(pluginID, version string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.modules[pluginID]
	return ok && w.versions[pluginID] == version
}
