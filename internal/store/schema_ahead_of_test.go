package store

import (
	"errors"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/storage"
)

// A remote head's verdict is the open's: a head above this binary's schema is
// ahead, and it is read-only exactly when this binary may not write it — its
// minimum writer schema is above this binary's support or unreadable, or its
// shape lacks what this binary writes. A newer head this binary may write is
// ahead and writable, which the reconcile replays onto. Its version alone
// never makes it read-only.
func TestARemoteHeadIsReadOnlyOnlyWhenThisBinaryMayNotWriteIt(t *testing.T) {
	t.Parallel()
	const max = 12
	head := func(version int64, op operability) remoteSchema {
		op.workspaceSchema, op.maxSupported = version, max
		return remoteSchema{version: version, known: true, op: op}
	}
	newer := func(minWriter int64, readOnly bool) storage.RemoteSchemaAhead {
		return storage.RemoteSchemaAhead{RemoteSchema: max + 1, BinarySupportedMax: max, MinWriterSchema: minWriter, ReadOnly: readOnly}
	}
	for _, tc := range []struct {
		name   string
		remote remoteSchema
		want   storage.RemoteSchemaAhead
	}{
		{"a remote this store holds no head of", unknownRemoteSchema(), storage.RemoteSchemaAhead{}},
		{"a head at this binary's schema", head(max, operability{}), storage.RemoteSchemaAhead{}},
		{"a head below this binary's schema", head(max-3, operability{}), storage.RemoteSchemaAhead{}},
		{"a newer head declaring no minimum writer", head(max+1, operability{}), newer(0, false)},
		{"a newer head whose minimum writer is this binary's schema", head(max+1, operability{minWriterSchema: max}), newer(max, false)},
		{"a newer head whose minimum writer is above this binary's schema", head(max+1, operability{minWriterSchema: max + 1}), newer(max+1, true)},
		{"a newer head whose minimum writer cannot be read", head(max+1, operability{minWriterSchemaErr: errors.New("not a version")}), newer(0, true)},
		{"a newer head lacking a column this binary writes", head(max+1, operability{missingShape: []string{"issues.title"}}), newer(0, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := schemaAheadOf(tc.remote); got != tc.want {
				t.Fatalf("schemaAheadOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}
