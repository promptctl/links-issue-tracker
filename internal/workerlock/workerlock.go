// Package workerlock is the lock every detached worker holds shared for its
// whole life: the spawner takes the hold, the worker inherits it, and the
// kernel releases it once the worker is gone.
package workerlock

import "path/filepath"

// name is the lock under the storage dir that every detached worker holds.
const name = ".links-detached-workers.lock"

// Path is the worker lock of the store at storageDir.
func Path(storageDir string) string { return filepath.Join(storageDir, name) }
