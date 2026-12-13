// Shared interactive terminal confirmation prompt helper for destructive CLI commands.
package cmd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// confirmAction writes prompt to out and reads a single line from in, honoring ctx cancellation.
// Returns true only when the user answers "y" or "yes" (case-insensitive).
// Empty input or EOF is treated as declination without error.
func confirmAction(ctx context.Context, in io.Reader, out io.Writer, prompt string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return false, err
	}

	type scanResult struct {
		confirmed bool
		err       error
	}
	ch := make(chan scanResult, 1)
	go func() {
		scanner := bufio.NewScanner(in)
		if !scanner.Scan() {
			ch <- scanResult{confirmed: false, err: scanner.Err()}
			return
		}
		answer := strings.ToLower(strings.TrimSpace(scanner.Text()))
		ch <- scanResult{confirmed: answer == "y" || answer == "yes"}
	}()

	select {
	case <-ctx.Done():
		_, _ = fmt.Fprintln(out)
		return false, ctx.Err()
	case res := <-ch:
		return res.confirmed, res.err
	}
}
