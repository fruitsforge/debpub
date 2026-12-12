// Shared initialization helpers for read-only CLI query commands (list, show).
package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"debpub/internal/repo"
)

// initQueryRunner loads config with flag precedence, validates required query flags,
// initializes the storage backend, and returns a ready-to-use repo.Querier.
func initQueryRunner(cmd *cobra.Command) (context.Context, *repo.Querier, error) {
	if err := loadConfigWithPrecedence(cmd); err != nil {
		return nil, nil, fmt.Errorf("config error: %w", err)
	}
	if cfg.Codename == "" {
		return nil, nil, errors.New("missing required --codename (-c) or codename in config file")
	}

	normalizeReadOnlyConfig(cfg)

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	backend, err := buildStorageBackend(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("storage backend error: %w", err)
	}

	return ctx, repo.NewQuerier(backend), nil
}
