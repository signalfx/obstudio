package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

type stagedSkillsInstall struct {
	destination string
	path        string
	priorDigest string
	mode        fs.FileMode
}

func pruneRetiredSkillSymlinks(skillsRoot, obstudioDir string, current fs.FS) error {
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(skillsRoot, entry.Name())
		destination, err := os.Readlink(link)
		if err != nil {
			return err
		}
		// The installer creates same-name relative links; preserve other forms.
		if destination != filepath.Join(filepath.Base(obstudioDir), entry.Name()) {
			continue
		}
		if _, err := fs.Stat(current, entry.Name()+"/SKILL.md"); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	return nil
}

func stageSkillsInstall(destination string) (*stagedSkillsInstall, error) {
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".obstudio-install-")
	if err != nil {
		return nil, err
	}
	update := &stagedSkillsInstall{destination: destination, path: stage, mode: 0755}
	info, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return update, nil
	}
	if err == nil && !info.IsDir() {
		err = errors.New("existing skills bundle must be a directory")
	}
	if err == nil {
		update.mode = info.Mode().Perm()
		update.priorDigest, err = copyManagedSkills(destination, stage)
	}
	if err != nil {
		update.close()
		return nil, err
	}
	return update, nil
}

func (update *stagedSkillsInstall) close() {
	if update.path != "" {
		_ = os.RemoveAll(update.path)
	}
}

func (update *stagedSkillsInstall) commit() (string, error) {
	return update.commitWithRename(os.Rename)
}

func (update *stagedSkillsInstall) commitWithRename(rename func(string, string) error) (string, error) {
	current, err := copyManagedSkills(update.destination, "")
	if errors.Is(err, os.ErrNotExist) && update.priorDigest == "" {
		err = nil
	}
	if err != nil {
		return "", err
	}
	if current != update.priorDigest {
		return "", errors.New("installed skills changed during update; retry without changing those files")
	}
	if err := os.Chmod(update.path, update.mode); err != nil {
		return "", err
	}
	backup := ""
	if update.priorDigest != "" {
		backupRoot := filepath.Join(filepath.Dir(filepath.Dir(update.destination)), skillBackupDirName)
		if err := os.MkdirAll(backupRoot, 0700); err != nil {
			return "", err
		}
		container, err := os.MkdirTemp(backupRoot, "bundle-")
		if err != nil {
			return "", err
		}
		backup = filepath.Join(container, filepath.Base(update.destination))
		if err := rename(update.destination, backup); err != nil {
			_ = os.Remove(container)
			return "", err
		}
	}
	if err := rename(update.path, update.destination); err != nil {
		if backup != "" {
			if restoreErr := rename(backup, update.destination); restoreErr != nil {
				return backup, fmt.Errorf("activate skills: %w; previous installation remains at %s: %v", err, backup, restoreErr)
			}
			_ = os.Remove(filepath.Dir(backup))
		}
		return "", err
	}
	update.path = ""
	return backup, nil
}

// Copy without following symlinks and hash the same bytes for the final
// concurrent-edit check. An empty destination performs only that check.
func copyManagedSkills(source, destination string) (string, error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return "", err
	}
	defer root.Close()
	digest := sha256.New()
	encoder := json.NewEncoder(digest)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := encoder.Encode([]any{name, uint32(info.Mode())}); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		if entry.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(filepath.Join(source, filepath.FromSlash(name)))
			if err != nil {
				return err
			}
			if err := encoder.Encode(link); err != nil {
				return err
			}
			if destination != "" {
				return os.Symlink(link, target)
			}
			return nil
		}
		if entry.IsDir() {
			if destination != "" {
				return os.Mkdir(target, info.Mode().Perm())
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported entry in installed skills: %s", name)
		}
		input, err := root.Open(name)
		if err != nil {
			return err
		}
		defer input.Close()
		fileDigest := sha256.New()
		var output *os.File
		writer := io.Writer(fileDigest)
		if destination != "" {
			output, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
			if err != nil {
				return err
			}
			writer = io.MultiWriter(fileDigest, output)
		}
		_, copyErr := io.Copy(writer, input)
		if output != nil {
			copyErr = errors.Join(copyErr, output.Close())
		}
		if copyErr != nil {
			return copyErr
		}
		return encoder.Encode(hex.EncodeToString(fileDigest.Sum(nil)))
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
