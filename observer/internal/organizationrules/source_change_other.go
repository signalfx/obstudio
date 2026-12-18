//go:build !linux && !darwin && !windows

package organizationrules

import (
	"os"
	"time"
)

func sourceChangeTime(*os.Root, string, os.FileInfo) time.Time { return time.Time{} }
