package carriedrecv

import (
	"testing"

	"example.com/shape/nested/flags"
)

func TestFunction(t *testing.T) { _ = flags.Bool("verbose") }

func TestMethod(t *testing.T) { _ = defaults.Bool("verbose") }

func TestRegistered(t *testing.T) {
	flags.Func(touch)
	flags.Parse()
}
