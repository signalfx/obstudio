package organizationrules

import (
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func sourceChangeTime(root *os.Root, name string, _ os.FileInfo) time.Time {
	file, err := root.Open(name)
	if err != nil {
		return time.Time{}
	}
	defer file.Close()
	// FILE_BASIC_INFO has four LARGE_INTEGER timestamps, followed by
	// the file attributes and alignment padding.
	var basic struct {
		Creation, Access, Write, Change int64
		Attributes, Padding             uint32
	}
	err = windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	if err != nil || basic.Change <= 0 {
		return time.Time{}
	}
	return time.Unix(basic.Change/10000000, (basic.Change%10000000)*100)
}
