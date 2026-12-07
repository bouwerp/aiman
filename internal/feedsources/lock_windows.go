//go:build windows

package feedsources

import "sync"

var lockMu sync.Mutex

// lockFile serialises writers in this process only: serve runs on Unix
// hosts, and this file keeps the package building elsewhere.
func lockFile(string) (func(), error) {
	lockMu.Lock()
	return lockMu.Unlock, nil
}
