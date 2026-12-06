//go:build unix

package organizationrules

import (
	"os"

	"golang.org/x/sys/unix"
)

func sourceLock(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
