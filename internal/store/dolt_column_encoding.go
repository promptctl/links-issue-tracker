package store

import (
	"github.com/dolthub/dolt/go/libraries/doltcore/schema/typeinfo"
)

// Dolt creates TEXT, BLOB and JSON columns adaptive-encoded by default, and a
// table schema holding such a column carries a marker that every Dolt older
// than that default refuses to read ("table has unknown fields"). Every
// released lit up to v0.29.0 embeds such a Dolt, and checkouts on different
// lit versions share one remote: a table or column this lit created
// adaptive-encoded would lock all of them out of the store, the stepped-down
// store included. lit stores small strings, which adaptive encoding exists to
// inline, so address encoding costs it nothing. Columns already
// adaptive-encoded keep reading as they are; this governs only the columns
// lit creates. It can go once no lit that may share a remote predates
// adaptive encoding; scripts/cross-version-check.sh is the check that a
// released lit still reads what this lit writes.
//
// [LAW:no-shared-mutable-globals] typeinfo.UseAdaptiveEncoding is Dolt's
// process-wide switch; this init is its single owner and sets it once, before
// the store package can create a table.
func init() {
	typeinfo.UseAdaptiveEncoding = false
}
