//go:build !linux && !darwin && !windows

package organizationrules

import (
	"context"
	"errors"
	"net/netip"
)

func ownsRuntimeConnection(context.Context, int, netip.AddrPort, netip.AddrPort) (bool, error) {
	return false, errors.New("native application connection ownership is unavailable on this platform")
}
