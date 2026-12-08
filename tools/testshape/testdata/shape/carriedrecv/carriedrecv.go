// Package carriedrecv calls outside code that can call back a module
// function only through what its arguments carry: a receiver, a parameter,
// or neither.
package carriedrecv

import (
	"os"

	"example.com/shape/nested/flags"
)

// defaults takes touch in the setup, so every test's reach holds it.
var defaults = &flags.Set{Hook: touch}

func touch(name string) error {
	_, err := os.ReadFile(name)
	return err
}
