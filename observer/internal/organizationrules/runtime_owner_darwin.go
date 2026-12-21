package organizationrules

import (
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func ownsRuntimeConnection(ctx context.Context, pid int, server, client netip.AddrPort) (bool, error) {
	id := strconv.Itoa(pid)
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-a", "-nP", "-p", id, "-iTCP", "-sTCP:ESTABLISHED", "-Fpn")
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = time.Second
	output := &boundedOutput{limit: 64 << 10}
	cmd.Stdout = output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(output.Bytes()) == 0 {
			return false, nil
		}
		return false, err
	}
	matchingProcess := false
	for _, line := range strings.Split(output.String(), "\n") {
		if strings.HasPrefix(line, "p") {
			matchingProcess = line[1:] == id
		}
		if !matchingProcess || !strings.HasPrefix(line, "n") {
			continue
		}
		local, remote, _ := strings.Cut(line[1:], "->")
		gotServer, serverErr := netip.ParseAddrPort(local)
		gotClient, clientErr := netip.ParseAddrPort(remote)
		if serverErr == nil && clientErr == nil && sameRuntimeEndpoint(gotServer, server) && sameRuntimeEndpoint(gotClient, client) {
			return true, nil
		}
	}
	return false, nil
}
