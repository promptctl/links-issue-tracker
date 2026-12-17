package main

import (
	"strings"
	"testing"
)

func TestLinkMapMatchesNativeRuntimeInventory(t *testing.T) {
	t.Parallel()
	valid := `
  100 100 10 4 /cache/libc++.a(string.o):(.text)
  100 100 10 4 /cache/libc++abi.a(cxa.o):(.text)
  100 100 10 4 /cache/libunwind.a(unwind.o):(.text)
`
	for _, tc := range []struct {
		name, text, want string
	}{
		{"complete", valid, ""},
		{"missing", strings.ReplaceAll(valid, "libc++abi.a", "other.a"), "libc++abi.a"},
		{"unexpected", valid + "\n /cache/libunwind-new.a(new.o):(.text)", "libunwind-new.a"},
		{"GNU runtime", valid + "\n /cache/libstdc++.a(exception.o):(.text)", "libstdc++.a"},
		{"empty", "", "libc++.a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyLinkMap(strings.NewReader(tc.text))
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("verifyLinkMap = %v, want error containing %q", err, tc.want)
			}
		})
	}
}
