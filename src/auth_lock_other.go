//go:build !linux

package main

import "sync"

// The NAS runtime and reset command run on Linux. Other platforms use this
// process-local lock for portable source tests.
var portableAdminLocks sync.Map

func lockAdminFile(folder string) (func(), error) {
	v, _ := portableAdminLocks.LoadOrStore(folder, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock, nil
}
