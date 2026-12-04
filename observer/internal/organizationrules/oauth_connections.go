package organizationrules

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

func lockOAuthCredential(ctx context.Context, root, id string) (*os.File, error) {
	if !connectionIDPattern.MatchString(id) {
		return nil, errors.New("invalid OAuth connection ID")
	}
	directory := filepath.Join(root, "oauth-locks")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, errors.New("cannot open the OAuth connection lock")
	}
	file, err := os.OpenFile(filepath.Join(directory, id+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("cannot open the OAuth connection lock")
	}
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			_ = file.Close()
			return nil, ctx.Err()
		}
		if sourceLock(file) == nil {
			return file, nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
