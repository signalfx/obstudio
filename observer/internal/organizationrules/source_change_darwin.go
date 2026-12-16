package organizationrules

import (
	"os"
	"syscall"
	"time"
)

func sourceChangeTime(_ *os.Root, _ string, info os.FileInfo) time.Time {
	stamp := info.Sys().(*syscall.Stat_t).Ctimespec
	return time.Unix(stamp.Unix())
}
