package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// capture returns stdout on success. On failure, include the operation and any
// stderr that Output saved on the ExitError. An exit status alone cannot
// distinguish a bad GitHub token from a network failure.
func capture(what string, argv ...string) ([]byte, error) {
	out, err := exec.Command(argv[0], argv[1:]...).Output()
	if err != nil {
		return nil, withStderr(what, err)
	}
	return out, nil
}

// runQuiet discards stdout and supplies stdin when nonempty. Capture stderr
// explicitly because Cmd.Run leaves ExitError.Stderr empty.
func runQuiet(what, stdin string, argv ...string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s: %w\n%s", what, err, msg)
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// runIn runs argv in dir and includes stderr on failure.
func runIn(what, dir string, argv ...string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s: %w\n%s", what, err, msg)
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// withStderr adds the operation to err and keeps multiline diagnostics on
// separate lines.
func withStderr(what string, err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			return fmt.Errorf("%s: %w\n%s", what, err, msg)
		}
	}
	return fmt.Errorf("%s: %w", what, err)
}
