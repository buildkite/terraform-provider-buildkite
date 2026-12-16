package buildkite

import (
	"errors"
	"os"
)

// Buildkite returns the token only once. Never overwrite a previous handoff.
func writeAgentTokenFile(path, token string) error {
	if token == "" {
		return errors.New("Buildkite returned an empty agent token")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(token)
	return errors.Join(writeErr, f.Close())
}
