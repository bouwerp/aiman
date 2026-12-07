//go:build windows

package google

// lockCredentials is a no-op: serve runs on Unix hosts, and this file
// only keeps the package building elsewhere. Store still renames atomically.
func lockCredentials(string) (func(), error) { return func() {}, nil }
