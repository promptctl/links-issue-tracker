// Package flags is outside code whose calls differ in what they can call
// back: a method whose receiver carries a function, a function with the
// same parameters that carries none, and a function that keeps what it is
// handed for a later call that is handed nothing.
package flags

// Set calls its Hook on every flag it defines.
type Set struct{ Hook func(string) error }

// Bool defines a flag on s, calling s's Hook.
func (s *Set) Bool(name string) bool { return s.Hook(name) == nil }

// Bool defines a flag; its parameters carry no function, so it calls
// nothing back.
func Bool(name string) bool { return name != "" }

var registered []func(string) error

// Func keeps f for Parse.
func Func(f func(string) error) { registered = append(registered, f) }

// Parse calls every function Func kept.
func Parse() {
	for _, f := range registered {
		_ = f("")
	}
}
