package organizationrules

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"strconv"
	"time"
)

var errRuntimePortUnowned = errors.New("could not confirm the application owns its HTTP connection")

type runtimeProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	done    chan struct{}
	exitErr error
	address string
}

func chooseRuntimePort() (int, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return port, listener.Close()
}

func startRuntimeApplication(ctx context.Context, directory string, app ApplicationInput, environmentForAttempt func() ([]string, error), choosePort func() (int, error)) (*runtimeProcess, net.Conn, error) {
	for range 3 {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		environment, err := environmentForAttempt()
		if err != nil {
			return nil, nil, err
		}
		port, err := choosePort()
		if err != nil {
			return nil, nil, err
		}
		cmd := exec.CommandContext(ctx, app.Command[0], app.Command[1:]...)
		cmd.Dir = directory
		cmd.Env = append(environment, "PORT="+strconv.Itoa(port))
		boundConversionProcess(cmd)
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		appProcess, err := launchRuntimeProcess(cmd, address)
		if err != nil {
			return nil, nil, err
		}
		conn, err := appProcess.waitForConnection(ctx)
		if err == nil {
			return appProcess, conn, nil
		}
		if cleanupErr := appProcess.stop(); cleanupErr != nil {
			return nil, nil, errors.Join(err, cleanupErr)
		}
		if ctx.Err() != nil || !errors.Is(err, errRuntimePortUnowned) {
			return nil, nil, err
		}
	}
	return nil, nil, fmt.Errorf("%w after retrying with a different port", errRuntimePortUnowned)
}

func launchRuntimeProcess(cmd *exec.Cmd, address string) (*runtimeProcess, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stdin.Close()
		return nil, fmt.Errorf("start verification application: %w", err)
	}
	process := &runtimeProcess{cmd: cmd, stdin: stdin, done: make(chan struct{}), address: address}
	go func() {
		process.exitErr = cmd.Wait()
		close(process.done)
	}()
	return process, nil
}

func (p *runtimeProcess) stop() error {
	_ = p.stdin.Close()
	_ = p.cmd.Cancel()
	select {
	case <-p.done:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("application cleanup did not finish")
	}
}

func (p *runtimeProcess) waitForConnection(ctx context.Context) (net.Conn, error) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	dialer := net.Dialer{Timeout: time.Second}
	for {
		conn, err := dialer.DialContext(ctx, "tcp4", p.address)
		if err == nil {
			if err := p.confirmConnection(ctx, conn); err != nil {
				conn.Close()
				return nil, err
			}
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("application readiness timed out or was interrupted")
		case <-p.done:
			// A listener may become reachable between the dial above and the
			// application's failed bind. Retry only when the port is occupied.
			conn, err := dialer.DialContext(ctx, "tcp4", p.address)
			if err == nil {
				conn.Close()
				return nil, errRuntimePortUnowned
			}
			return nil, fmt.Errorf("application exited before ready: %v", p.exitErr)
		case <-ticker.C:
		}
	}
}

func (p *runtimeProcess) confirmConnection(ctx context.Context, conn net.Conn) error {
	// A handshake can finish while the server is still initializing, before
	// it accepts the socket. Keep this socket until the readiness deadline.
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	server := conn.RemoteAddr().(*net.TCPAddr).AddrPort()
	client := conn.LocalAddr().(*net.TCPAddr).AddrPort()
	for {
		owns, err := ownsRuntimeConnection(ctx, p.cmd.Process.Pid, server, client)
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w before readiness ended: %v", errRuntimePortUnowned, ctx.Err())
		case <-p.done:
			return errRuntimePortUnowned
		default:
		}
		if err != nil {
			return fmt.Errorf("inspect application connection ownership: %w", err)
		}
		if owns {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w before readiness ended: %v", errRuntimePortUnowned, ctx.Err())
		case <-p.done:
			return errRuntimePortUnowned
		case <-ticker.C:
		}
	}
}

func sameRuntimeEndpoint(left, right netip.AddrPort) bool {
	return left.Port() == right.Port() && left.Addr().Unmap() == right.Addr().Unmap()
}
