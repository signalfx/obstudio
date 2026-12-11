//go:build !unix

package organizationrules

import "os"

func openReadOnlyFile(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
