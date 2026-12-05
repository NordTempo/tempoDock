package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// prePush is the git hook `make hooks` installs: make check before every
// push, in the worktree that pushes.
const prePush = `#!/bin/sh
# Installed by make hooks (scripts/check/hook.go): runs make check before
# a push. git push --no-verify skips it once; delete this file to stop.
exec make check
`

// installHook writes the pre-push hook into the repository's hooks
// directory (core.hooksPath when set; shared by all its worktrees). It
// leaves a different hook already there alone.
func installHook(root string) error {
	dir, err := git(root, "rev-parse", "--git-path", "hooks")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	hook := filepath.Join(dir, "pre-push")
	switch old, err := os.ReadFile(hook); {
	case err == nil && string(old) == prePush:
		fmt.Println("ok: pre-push hook already installed at", hook)
		return nil
	case err == nil:
		return fmt.Errorf("%s exists and isn't make hooks' hook: remove it or add `make check` to it", hook)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(hook, []byte(prePush), 0o755); err != nil {
		return err
	}
	fmt.Println("ok: pre-push hook installed at", hook, "(git push --no-verify skips it)")
	return nil
}
