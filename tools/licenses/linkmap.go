package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// [LAW:single-enforcer] Release checks compare the link map with nativeLibs.
// Zig's LLD map names the archive and member for each linked section. Restrict
// the check to C++ and unwinding runtime families, including GNU alternatives
// that would require new inventory entries if the toolchain changed.
var cppArchive = regexp.MustCompile(`(?:^|[/[:space:]])(lib(?:c\+\+|unwind|stdc\+\+|supc\+\+|gcc(?:_s|_eh)?)[^/([:space:]]*\.a)\(`)

func checkLinkMap(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := verifyLinkMap(f); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func verifyLinkMap(r io.Reader) error {
	want := map[string]string{}
	for _, lib := range nativeLibs {
		if lib.archive != "" {
			want[lib.archive] = lib.name
		}
	}
	seen := map[string]bool{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		for _, match := range cppArchive.FindAllStringSubmatch(scanner.Text(), -1) {
			seen[match[1]] = true
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read link map: %w", err)
	}
	var problems []string
	for _, archive := range sortedKeys(want) {
		if !seen[archive] {
			problems = append(problems, fmt.Sprintf("%s (%s) is absent", archive, want[archive]))
		}
	}
	for _, archive := range sortedKeys(seen) {
		if _, ok := want[archive]; !ok {
			problems = append(problems, fmt.Sprintf("%s has no native inventory entry", archive))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("C++ runtime linkage disagrees with the native inventory: %s", strings.Join(problems, "; "))
	}
	return nil
}
