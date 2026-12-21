//go:build !unix && !windows

package organizationrules

import (
	"errors"
	"os"
)

func sourceLock(_ *os.File) error {
	return errors.New("project skill installation requires filesystem locks on this platform")
}
