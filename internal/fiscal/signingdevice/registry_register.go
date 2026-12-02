//go:build tsecryptovision || tsesim

package signingdevice

// Register adds a driver; called from init() of tagged files.
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	drivers[name] = f
}
