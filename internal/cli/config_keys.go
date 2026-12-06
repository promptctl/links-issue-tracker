package cli

import (
	"fmt"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/config"
)

// unknownConfigKeyWarnings is the line each unknown key adds to the command's
// output, after the line saying which layers' keys could not be checked. The
// message is true whether the key is a misspelling, a removed setting, or one a
// newer lit reads.
func unknownConfigKeyWarnings(unknown []config.UnknownKey, err error) string {
	var b strings.Builder
	if err != nil {
		fmt.Fprintf(&b, "warning: config keys were not checked: %v\n", err)
	}
	for _, key := range unknown {
		fmt.Fprintf(&b, "warning: %s sets %q, which this version of lit does not read, so it has no effect\n", key.File, key.Key)
	}
	return b.String()
}
