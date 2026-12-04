package organizationrules

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Local verification builds the audited Go source itself. A supplied old
// executable cannot stand in for the code described by the audit inventory.
func prepareGoApplication(parent context.Context, directory string, app ApplicationInput, config RuntimeConfig) (ApplicationInput, func(), error) {
	noop := func() {}
	if app.GoPackage == "" {
		return app, noop, errors.New("local runtime requires goPackage build inputs; prebuilt commands cannot prove the audited source")
	}
	if app.GoPackage != "." && (!strings.HasPrefix(app.GoPackage, "./") || strings.Contains(app.GoPackage, "..") || strings.ContainsAny(app.GoPackage, "\x00\r\n")) {
		return app, noop, errors.New("goPackage must be . or a relative package inside the audited application")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return app, noop, err
	}
	info, err := root.Stat(app.GoPackage)
	root.Close()
	if err != nil || !info.IsDir() {
		return app, noop, errors.New("Go package is unavailable inside the audited application")
	}
	tool := config.GoBinary
	if tool == "" {
		tool, err = exec.LookPath("go")
		if err != nil {
			return app, noop, errors.New("Go toolchain unavailable; configure goBinary or add Go to PATH")
		}
	}
	temporary, err := os.MkdirTemp("", "obstudio-go-application-*")
	if err != nil {
		return app, noop, err
	}
	cleanup := func() { os.RemoveAll(temporary) }
	binary := filepath.Join(temporary, "application")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(config.TimeoutSeconds)*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, tool, "build", "-mod=readonly", "-o", binary, app.GoPackage)
	command.Dir = directory
	command.Env = rulesChildEnvironment("")
	output := &boundedOutput{limit: 64 << 10}
	command.Stdout = output
	command.Stderr = output
	if err := command.Run(); err != nil {
		cleanup()
		if ctx.Err() != nil {
			return app, noop, errors.New("audited Go application build timed out or was interrupted")
		}
		return app, noop, fmt.Errorf("audited Go application build failed (%v): %s", err, strings.TrimSpace(output.String()))
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		cleanup()
		return app, noop, err
	}
	app.Command = []string{binary}
	app.artifact = Digest(data)
	return app, cleanup, nil
}
