// Shared interactive terminal confirmation prompt helper for destructive CLI commands.
package cmd

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// confirmAction writes prompt to out and reads a single line from in.
// Returns true only when the user answers "y" or "yes" (case-insensitive).
// Empty input or EOF is treated as declination without error.
func confirmAction(in io.Reader, out io.Writer, prompt string) (bool, error) {
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return false, err
	}
	scanner := bufio.NewScanner(in)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return false, err
		}
		return false, nil
	}
	answer := strings.ToLower(strings.TrimSpace(scanner.Text()))
	return answer == "y" || answer == "yes", nil
}
