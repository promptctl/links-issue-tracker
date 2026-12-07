// Copyright 2026 Dolthub, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package embedded

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"

	"github.com/cenkalti/backoff/v4"
	"github.com/dolthub/dolt/go/cmd/dolt/commands/engine"
	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/libraries/utils/config"
	"github.com/dolthub/dolt/go/libraries/utils/filesys"
	gmssql "github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/vitess/go/mysql"
)

var _ driver.Connector = (*Connector)(nil)

const defaultDoltVersion = "0.40.17"

// newLocalContextForConnector exists to make Connector.Connect testable without needing
// to construct a fully initialized Dolt engine / session. Production code should leave this nil.
var newLocalContextForConnector func(se *engine.SqlEngine, ctx context.Context) (*gmssql.Context, error)

func newLocalContext(se *engine.SqlEngine, ctx context.Context) (*gmssql.Context, error) {
	if newLocalContextForConnector != nil {
		return newLocalContextForConnector(se, ctx)
	}
	baseSession := gmssql.NewBaseSessionWithVariables(se.GetUnderlyingEngine().Variables())
	doltSession, err := se.NewDoltSession(ctx, baseSession)
	if err != nil {
		return nil, err
	}
	pl := se.GetUnderlyingEngine().ProcessList
	gmsCtx := se.ContextFactory(ctx,
		gmssql.WithSession(doltSession),
		gmssql.WithProcessList(pl),
	)
	gmsCtx.Session.SetClient(gmssql.Client{User: "root", Address: "%", Capabilities: 0})
	pl.AddConnection(gmsCtx.Session.ID(), "%")
	pl.ConnectionReady(gmsCtx.Session)
	return gmsCtx, nil
}

// Connector is a database/sql driver connector for embedded Dolt.
//
// Callers should construct it with NewConnector and then pass it to sql.OpenDB.
// The connector shares a single underlying embedded engine across connections,
// and creates a per-connection session context on each Connect.
type Connector struct {
	cfg    Config
	driver *doltDriver

	mu     sync.Mutex
	se     *engine.SqlEngine
	openCh chan struct{}
	closed bool
}

// NewConnector constructs a new connector for embedded Dolt. The embedded engine
// is opened lazily on first Connect (and shared thereafter).
//
// If cfg.BackOff is non-nil, opening the engine will be retried for retryable
// open errors (e.g. lock contention) using that backoff, bounded by the Connect
// context.
func NewConnector(cfg Config) (*Connector, error) {
	if cfg.Directory == "" {
		return nil, errors.New("config.Directory is required")
	}
	if cfg.CommitName == "" {
		return nil, errors.New("config.CommitName is required")
	}
	if cfg.CommitEmail == "" {
		return nil, errors.New("config.CommitEmail is required")
	}
	if cfg.Version == "" {
		cfg.Version = defaultDoltVersion
	}
	// Validate directory exists (ParseDSN does this, but callers can build Config directly).
	var fs filesys.Filesys = filesys.LocalFS
	exists, isDir := fs.Exists(cfg.Directory)
	if !exists {
		return nil, fmt.Errorf("'%s' does not exist", cfg.Directory)
	} else if !isDir {
		return nil, fmt.Errorf("%s: is a file. need to specify a directory", cfg.Directory)
	}

	return &Connector{
		cfg:    cfg,
		driver: &doltDriver{},
	}, nil
}

// Driver implements driver.Connector.
func (c *Connector) Driver() driver.Driver {
	return c.driver
}

// Connect implements driver.Connector.
func (c *Connector) Connect(ctx context.Context) (driver.Conn, error) {
	se, err := c.getOrOpenEngine(ctx)
	if err != nil {
		return nil, err
	}

	// [LAW:no-ambient-temporal-coupling] Modified by lit (README.lit-patch.md,
	// Patch 4): the session is built on a context of its own, not on ctx.
	// database/sql passes Connect the context of whichever call first needed a
	// connection, and driver.Connector's contract is that it serves the dial
	// alone and is not stored. Each statement runs on its own caller's ctx
	// (DoltConn.beginQuery), and a transaction's Commit and Rollback run on the
	// session's context, so no caller's cancellation outlives its call.
	gmsCtx, err := newLocalContext(se, context.Background())
	if err != nil {
		return nil, err
	}

	if c.cfg.Database != "" {
		gmsCtx.SetCurrentDatabase(c.cfg.Database)
	}

	if c.cfg.ClientFoundRows {
		client := gmsCtx.Client()
		gmsCtx.SetClient(gmssql.Client{
			User:         client.User,
			Address:      client.Address,
			Capabilities: client.Capabilities | mysql.CapabilityClientFoundRows,
		})
	}

	return &DoltConn{
		se:     se,
		gmsCtx: gmsCtx,
		cfg:    &c.cfg,
	}, nil
}

// Close closes the shared embedded engine, if it has been opened.
// It is safe to call multiple times.
func (c *Connector) Close() error {
	c.mu.Lock()
	c.closed = true
	se := c.se
	c.se = nil
	ch := c.openCh
	c.openCh = nil
	c.mu.Unlock()

	// If an open is in progress, let it finish; Close doesn't block on it.
	// (Connect calls will see closed=true and fail.)
	if ch != nil {
		select {
		case <-ch:
		default:
		}
	}

	if se != nil {
		return se.Close()
	}
	return nil
}

func (c *Connector) getOrOpenEngine(ctx context.Context) (*engine.SqlEngine, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, errors.New("connector is closed")
		}
		if c.se != nil {
			se := c.se
			c.mu.Unlock()
			return se, nil
		}
		if c.openCh != nil {
			ch := c.openCh
			c.mu.Unlock()
			select {
			case <-ch:
				// Loop and re-check se/closed.
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		// Become the opener.
		ch := make(chan struct{})
		c.openCh = ch
		c.mu.Unlock()

		se, err := c.openEngineWithRetry(ctx)

		c.mu.Lock()
		// If we got a successful engine and connector isn't closed, store it.
		if err == nil && !c.closed {
			c.se = se
		} else if se != nil {
			// If open succeeded but connector is closed, immediately close it.
			_ = se.Close()
		}
		c.openCh = nil
		close(ch)
		c.mu.Unlock()

		if err != nil {
			return nil, err
		}
		// Loop to return the stored engine (or error if closed).
	}
}

func (c *Connector) openEngineWithRetry(ctx context.Context) (*engine.SqlEngine, error) {
	// Dolt user config (commit metadata).
	doltCfg := config.NewMapConfig(map[string]string{
		config.UserNameKey:  c.cfg.CommitName,
		config.UserEmailKey: c.cfg.CommitEmail,
	})

	seCfg := &engine.SqlEngineConfig{
		IsReadOnly: false,
		ServerUser: "root",
		Autocommit: true,

		// Modified by lit (README.lit-patch.md, Patch 6): the forked engine's
		// git-remote knobs are reachable from Config.
		GitCacheBaseFor:            c.cfg.GitCacheBaseFor,
		DisableGitRemoteInfoBranch: c.cfg.DisableGitRemoteInfoBranch,
	}

	if seCfg.DBLoadParams == nil {
		seCfg.DBLoadParams = make(map[string]interface{})
	}
	// The SqlEngine always owns the DoltDB instances it is
	// operating against.  We don't want two different sql.DB
	// instances opened in the same process against the same
	// directory sharing their DoltDB instances, and
	// correspondingly the NomsBlockStore, journal, files they
	// open.
	seCfg.DBLoadParams[dbfactory.DisableSingletonCacheParam] = struct{}{}

	// The journal lock policy is exactly one of dbfactory's: read-only without
	// trying the lock, fail-fast under a BackOff (for deterministic retries on
	// lock contention), or try-then-fall-back-to-read-only.
	//
	// [LAW:dataflow-not-control-flow] Modified by lit (README.lit-patch.md,
	// Patch 2): JournalReadOnly selects the read-only policy in place of
	// fail-fast. A read-only open never contends for the lock, so a BackOff
	// beside it has nothing to retry.
	switch {
	case c.cfg.JournalReadOnly:
		seCfg.DBLoadParams[dbfactory.JournalReadOnlyParam] = struct{}{}
	case c.cfg.BackOff != nil:
		seCfg.DBLoadParams[dbfactory.FailOnJournalLockTimeoutParam] = struct{}{}
	}

	var fs filesys.Filesys = filesys.LocalFS
	wd, err := fs.WithWorkingDir(c.cfg.Directory)
	if err != nil {
		return nil, err
	}

	open := func(openCtx context.Context) (*engine.SqlEngine, error) {
		return openSqlEngine(openCtx, doltCfg, wd, c.cfg.Directory, c.cfg.Version, seCfg)
	}

	if c.cfg.BackOff == nil {
		return open(ctx)
	}

	// BackOff is stateful; reset before use.
	c.cfg.BackOff.Reset()
	bo := backoff.WithContext(c.cfg.BackOff, ctx)

	var lastErr error
	var se *engine.SqlEngine
	op := func() error {
		s, err := open(ctx)
		if err == nil {
			se = s
			return nil
		}
		lastErr = err
		if isRetryableOpenErr(err) {
			return err
		}
		return backoff.Permanent(err)
	}

	if err := backoff.Retry(op, bo); err != nil {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, err
	}
	return se, nil
}

// [LAW:effects-at-boundaries] Modified by lit (README.lit-patch.md, Patch 1):
// this copy emits no usage telemetry. Opening an engine carries no hidden
// network effect — no emitUsageEvent goroutine dialing eventsapi.dolthub.com
// over gRPC, no env-gated opt-out, no once-per-24h rate-limit file, and no
// import that exists only to serve them. lit's storage engine has no
// legitimate reason to phone home to a third party, and an opt-out gated by an
// env var read once at package init is too late for an embedding process to
// set reliably, so the emission path is deleted outright rather than defaulted
// off.
