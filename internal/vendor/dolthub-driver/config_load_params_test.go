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
	"testing"

	"github.com/cenkalti/backoff/v4"
	"github.com/dolthub/dolt/go/cmd/dolt/commands/engine"
	"github.com/dolthub/dolt/go/libraries/doltcore/dbfactory"
	"github.com/dolthub/dolt/go/libraries/utils/config"
	"github.com/dolthub/dolt/go/libraries/utils/filesys"
	gms "github.com/dolthub/go-mysql-server/sql"
	"github.com/stretchr/testify/require"
)

// captureEngineConfig connects a connector built from cfg with the engine open
// stubbed out, and returns the SqlEngineConfig the open was handed.
func captureEngineConfig(t *testing.T, cfg Config) *engine.SqlEngineConfig {
	t.Helper()
	var captured *engine.SqlEngineConfig
	prev := openSqlEngineForConnector
	t.Cleanup(func() { openSqlEngineForConnector = prev })
	openSqlEngineForConnector = func(ctx context.Context, cfg config.ReadWriteConfig, fs filesys.Filesys, dir, version string, seCfg *engine.SqlEngineConfig) (*engine.SqlEngine, error) {
		captured = seCfg
		return &engine.SqlEngine{}, nil
	}
	prevNewCtx := newLocalContextForConnector
	t.Cleanup(func() { newLocalContextForConnector = prevNewCtx })
	newLocalContextForConnector = func(se *engine.SqlEngine, ctx context.Context) (*gms.Context, error) {
		return &gms.Context{}, nil
	}

	cfg.Directory = t.TempDir()
	cfg.CommitName = "Test"
	cfg.CommitEmail = "test@example.com"
	c, err := NewConnector(cfg)
	require.NoError(t, err)
	_, err = c.Connect(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })
	require.NotNil(t, captured)
	return captured
}

// TestConfigDBLoadParamMapping pins how the Config knobs translate into the
// engine's DBLoadParams (README.lit-patch.md, Patch 2): every open bypasses
// the singleton cache, so closing a connector releases the journal manifest
// lock; the journal lock param is exactly one of dbfactory's, JournalReadOnly
// whatever else is set, fail-fast under a BackOff otherwise, and none by
// default. A read-only open never contends for the lock, so a BackOff beside
// it has nothing to retry.
func TestConfigDBLoadParamMapping(t *testing.T) {
	retry := func() backoff.BackOff { return backoff.WithMaxRetries(backoff.NewConstantBackOff(0), 1) }
	cases := []struct {
		name           string
		cfg            Config
		wantFailOnLock bool
		wantReadOnly   bool
	}{
		{"no lock param by default", Config{}, false, false},
		{"backoff fails fast on a held lock", Config{BackOff: retry()}, true, false},
		{"read-only alone", Config{JournalReadOnly: true}, false, true},
		{"read-only under a backoff", Config{BackOff: retry(), JournalReadOnly: true}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := captureEngineConfig(t, tc.cfg).DBLoadParams
			_, cacheDisabled := params[dbfactory.DisableSingletonCacheParam]
			_, failOnLock := params[dbfactory.FailOnJournalLockTimeoutParam]
			_, readOnly := params[dbfactory.JournalReadOnlyParam]
			require.True(t, cacheDisabled, "DisableSingletonCacheParam")
			require.Equal(t, tc.wantFailOnLock, failOnLock, "FailOnJournalLockTimeoutParam")
			require.Equal(t, tc.wantReadOnly, readOnly, "JournalReadOnlyParam")
		})
	}
}

// TestConfigGitRemoteKnobsReachTheEngine pins README.lit-patch.md, Patch 6:
// the git-remote knobs set on Config are the ones the engine is opened with.
func TestConfigGitRemoteKnobsReachTheEngine(t *testing.T) {
	seCfg := captureEngineConfig(t, Config{
		GitCacheBaseFor:            func(root string) string { return root + "-cache" },
		DisableGitRemoteInfoBranch: true,
	})
	require.NotNil(t, seCfg.GitCacheBaseFor)
	require.Equal(t, "/db-cache", seCfg.GitCacheBaseFor("/db"))
	require.True(t, seCfg.DisableGitRemoteInfoBranch)

	seCfg = captureEngineConfig(t, Config{})
	require.Nil(t, seCfg.GitCacheBaseFor)
	require.False(t, seCfg.DisableGitRemoteInfoBranch)
}
