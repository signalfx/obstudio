package organizationrules

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

//go:embed relay/main.go
var containerRelaySource []byte

const (
	containerApplicationAddress = "127.0.0.1:18080"
	containerOTLPAddress        = "127.0.0.1:14318"
	containerSocketDirectory    = "/obstudio-sockets"
)

func buildContainerRelay(ctx context.Context, work, image, compiler, architecture string) (string, error) {
	dir := filepath.Join(work, "relay")
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), containerRelaySource, 0600); err != nil {
		return "", err
	}
	command, stop := ownedDockerCommand(ctx,
		"--network", "none", "--user", runtimeDockerUser(),
		"--mount", "type=bind,source="+dir+",target=/relay", "--workdir", "/relay",
		"--env", "GOOS=linux", "--env", "GOARCH="+architecture, "--env", "CGO_ENABLED=0",
		"--env", "GO111MODULE=off", "--env", "GOENV=off", "--env", "GOFLAGS=", "--env", "GOCACHEPROG=",
		"--env", "GOTOOLCHAIN=local", "--env", "GOCACHE=/tmp/go-cache", "--env", "GOMAXPROCS=2",
		"--entrypoint", compiler, image, "build", "-trimpath", "-o", "bridge", "main.go")
	defer stop()
	output := &boundedOutput{limit: 4096}
	command.Stdout, command.Stderr = output, output
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("compile the isolated runtime relay: %w: %s", err, output.String())
	}
	path := filepath.Join(dir, "bridge")
	if err := os.Chmod(path, 0555); err != nil {
		return "", err
	}
	return path, nil
}

func runtimeDockerUser() string {
	return strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
}

type containerRuntimeNetwork struct {
	name, sockets   string
	socketDirectory *os.File
	socketAddress   string
	command         *exec.Cmd
	stop            func()
	done            chan struct{}
	exitErr         error
}

func newContainerRuntimeNetwork(ctx context.Context, app *containerApplication) (*containerRuntimeNetwork, error) {
	if app == nil || app.relay == "" {
		return nil, errors.New("isolated runtime relay was not built")
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, errors.New("isolated runtime relay needs a verification deadline")
	}
	dir, err := os.MkdirTemp("", "obstudio-net-")
	if err != nil {
		return nil, err
	}
	socketAddress := dir
	var socketDirectory *os.File
	if runtime.GOOS == "linux" {
		// Linux socket addresses have a short length limit. Keep the bind
		// mount in the configured temp directory and use its open handle
		// for local socket operations.
		socketDirectory, err = os.Open(dir)
		if err != nil {
			_ = os.Remove(dir)
			return nil, err
		}
		socketAddress = "/proc/self/fd/" + strconv.FormatUint(uint64(socketDirectory.Fd()), 10)
	}
	name := "obstudio-relay-" + randomHex(12)
	command, stop := ownedDockerCommandNamed(ctx, name,
		"--network", "none", "--user", runtimeDockerUser(), "--memory", "64m", "--memory-swap", "64m", "--cpus", "1",
		"--mount", "type=bind,source="+dir+",target="+containerSocketDirectory,
		"--mount", "type=bind,source="+app.relay+",target=/obstudio/relay,readonly",
		"--entrypoint", "/obstudio/relay", app.image,
		containerSocketDirectory, containerApplicationAddress, containerOTLPAddress, strconv.FormatInt(deadline.UnixNano(), 10))
	return &containerRuntimeNetwork{
		name: name, sockets: dir, socketDirectory: socketDirectory, socketAddress: socketAddress,
		command: command, stop: stop,
	}, nil
}

func (network *containerRuntimeNetwork) start(ctx context.Context) error {
	output, err := network.command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := network.command.Start(); err != nil {
		return err
	}
	network.done = make(chan struct{})
	ready := make(chan bool, 1)
	go func() {
		reader := bufio.NewReader(io.LimitReader(output, 4096))
		line, err := reader.ReadString('\n')
		ready <- err == nil && line == "ready\n"
		_, _ = io.Copy(io.Discard, output)
		network.exitErr = network.command.Wait()
		close(network.done)
	}()
	select {
	case ok := <-ready:
		if !ok {
			return errors.New("isolated runtime relay could not start")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (network *containerRuntimeNetwork) listen() (net.Listener, error) {
	return net.Listen("unix", filepath.Join(network.socketAddress, "otlp.sock"))
}

func (network *containerRuntimeNetwork) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: time.Second}
	return dialer.DialContext(ctx, "unix", filepath.Join(network.socketAddress, "app.sock"))
}

func (network *containerRuntimeNetwork) waitForApplication(ctx context.Context, process *runtimeProcess) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := network.startupFailure(ctx, process); err != nil {
			return err
		}
		connection, err := network.dial(ctx, "tcp", process.address)
		if err == nil {
			connection.Close()
			return network.startupFailure(ctx, process)
		}
		select {
		case <-ctx.Done():
		case <-process.done:
		case <-network.done:
		case <-ticker.C:
		}
	}
}

func (network *containerRuntimeNetwork) startupFailure(ctx context.Context, process *runtimeProcess) error {
	if err := ctx.Err(); err != nil {
		return relayReadinessDeadline(err)
	}
	select {
	case <-process.done:
		return fmt.Errorf("application exited before ready: %v", process.exitErr)
	default:
	}
	select {
	case <-network.done:
		var exit *exec.ExitError
		if errors.As(network.exitErr, &exit) && exit.ExitCode() == 124 {
			return relayReadinessDeadline(context.DeadlineExceeded)
		}
		return errors.New("runtime relay exited before the application was ready")
	default:
		return nil
	}
}

func relayReadinessDeadline(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("application did not start listening before the verification deadline")
	}
	return fmt.Errorf("application readiness was interrupted: %w", err)
}

func (network *containerRuntimeNetwork) checkCapture() error {
	if _, err := os.Lstat(filepath.Join(network.sockets, "overflow")); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return errors.New("isolated runtime relay reached its connection limit")
	}
	select {
	case <-network.done:
		return errors.New("isolated runtime relay stopped before capture finished")
	default:
		return nil
	}
}

func (network *containerRuntimeNetwork) close() {
	if network.done != nil {
		network.stop()
		select {
		case <-network.done:
		case <-time.After(3 * time.Second):
			_ = network.command.Process.Kill()
		}
	}
	if network.socketDirectory != nil {
		_ = network.socketDirectory.Close()
	}
	_ = os.RemoveAll(network.sockets)
}
