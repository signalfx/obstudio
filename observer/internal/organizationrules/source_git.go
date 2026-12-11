package organizationrules

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// GitSourceAdapter works with Git checkouts from any repository host.
type GitSourceAdapter struct{}

func gitSourceCommand(ctx context.Context, directory string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = directory
	return command
}

func (GitSourceAdapter) Revision(ctx context.Context, directory string) (string, error) {
	data, err := gitSourceCommand(ctx, directory, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("read candidate commit: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

func (GitSourceAdapter) Files(ctx context.Context, directory string) ([]string, error) {
	data, err := gitSourceCommand(ctx, directory, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, err
	}
	return strings.Split(string(data), "\x00"), nil
}

func (GitSourceAdapter) trackedFiles(ctx context.Context, directory string) ([]string, error) {
	data, err := gitSourceCommand(ctx, directory, "ls-files", "-z", "--cached", "--deduplicate").Output()
	if err != nil {
		return nil, err
	}
	return strings.Split(string(data), "\x00"), nil
}

func (GitSourceAdapter) ValidateRevision(revision string) error {
	if !regexp.MustCompile(`^[0-9a-f]{40,64}$`).MatchString(revision) {
		return errors.New("revision must be the exact candidate Git commit SHA")
	}
	return nil
}

func (GitSourceAdapter) RequireClean(ctx context.Context, directory string) error {
	if err := gitSourceCommand(ctx, directory, "diff", "--quiet", "--no-ext-diff", "--no-textconv", "HEAD", "--", ".", ":(exclude).observe", ":(exclude).obstudio").Run(); err != nil {
		return errors.New("candidate working tree differs from the exact commit")
	}
	files, err := gitSourceCommand(ctx, directory, "ls-files", "-z", "--others", "--exclude-standard").Output()
	if err != nil {
		return err
	}
	for _, name := range strings.Split(string(files), "\x00") {
		if name != "" && !strings.HasPrefix(name, ".observe/") && !strings.HasPrefix(name, ".obstudio/") {
			return errors.New("candidate contains untracked source outside the exact commit")
		}
	}
	return nil
}
