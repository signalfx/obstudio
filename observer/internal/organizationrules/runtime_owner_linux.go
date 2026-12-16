package organizationrules

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func ownsRuntimeConnection(ctx context.Context, pid int, server, client netip.AddrPort) (bool, error) {
	process := "/proc/" + strconv.Itoa(pid)
	for _, table := range []string{"tcp", "tcp6"} {
		inode, err := runtimeSocketInode(ctx, filepath.Join(process, "net", table), server, client)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if inode == "" {
			continue
		}
		fds, err := os.Open(filepath.Join(process, "fd"))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		defer fds.Close()
		for {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			names, err := fds.Readdirnames(128)
			for _, name := range names {
				link, linkErr := os.Readlink(filepath.Join(fds.Name(), name))
				if linkErr == nil && link == "socket:["+inode+"]" {
					return true, nil
				}
			}
			if err != nil {
				break
			}
		}
	}
	return false, nil
}

func runtimeSocketInode(ctx context.Context, path string, server, client netip.AddrPort) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) > 9 && fields[3] == "01" && fields[9] != "0" &&
			sameRuntimeEndpoint(parseProcTCPAddress(fields[1]), server) &&
			sameRuntimeEndpoint(parseProcTCPAddress(fields[2]), client) {
			return fields[9], nil
		}
	}
	return "", scanner.Err()
}

func parseProcTCPAddress(value string) netip.AddrPort {
	host, port, found := strings.Cut(value, ":")
	if !found || len(host) != 8 && len(host) != 32 {
		return netip.AddrPort{}
	}
	var address [16]byte
	if _, err := hex.Decode(address[:], []byte(host)); err != nil {
		return netip.AddrPort{}
	}
	for offset := 0; offset < len(host)/2; offset += 4 {
		word := address[offset : offset+4]
		binary.BigEndian.PutUint32(word, binary.NativeEndian.Uint32(word))
	}
	number, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}
	}
	if len(host) == 8 {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(address[:4])), uint16(number))
	}
	return netip.AddrPortFrom(netip.AddrFrom16(address), uint16(number))
}
