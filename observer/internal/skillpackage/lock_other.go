//go:build !unix && !windows

package skillpackage

import (
	"errors"
	"os"
)

func lockFile(_ *os.File) error {
	return errors.New("project skill installation requires filesystem locks on this platform")
}
