//go:build unix

package organizationrules

import (
	"os"

	"golang.org/x/sys/unix"
)

func openReadOnlyFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
}
