package store

import (
	"github.com/pressly/goose/v3"

	"github.com/promptctl/links-issue-tracker/internal/version"
)

// schemaSupport is the schema support of the forward chain this store
// migrates by (environ.Env.Migrations): what this lit carries, as an open, a
// sync's schema-ahead verdict and the writer record read it.
// [LAW:one-source-of-truth]
func (s *Store) schemaSupport() version.SchemaSupport {
	return version.SupportOf(s.env.Migrations().Registry())
}

// newGooseProvider is goose's provider over the forward chain this store
// migrates by. It reads only the set's forward migrations, so no open ever
// applies a contract.
func (s *Store) newGooseProvider() (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectMySQL, s.db, s.env.Migrations().Forward())
}
