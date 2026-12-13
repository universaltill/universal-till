package shopoverrides

// Effective is the value a shop runs with: its override, else the baseline
// the shop type gave it, else the registry default.
func Effective(d Doc, baseline map[string]string, key, registryDefault string) string {
	if v, ok := d.Get(KindSetting, key); ok {
		return v
	}
	if v, ok := baseline[key]; ok && v != "" {
		return v
	}
	return registryDefault
}
