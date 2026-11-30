//go:build !js

package git

// Snapshots of folders that threads edit in place (no worktree of their own), so what a thread changed
// can still be shown and reviewed, the way t3code checkpoints a thread's turns. Each folder's snapshots
// live in a bare repository of Solo's own, with the folder as its work tree: nothing is written to the
// folder, nor to its own .git when it has one (t3code's refs there once made a repository with no
// commits look like it had some). A snapshot holds what git add -A would: the files the folder's
// .gitignore files don't ignore.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// snapshotExclude is left out of the snapshots of a folder that isn't in git, which has no ignore rules
// of its own beyond any .gitignore files: dependencies, caches and build output.
const snapshotExclude = `node_modules/
.venv/
venv/
__pycache__/
.cache/
.gradle/
target/
dist/
build/
Binaries/
Intermediate/
DerivedDataCache/
Saved/
`

// Snapshots keeps the snapshots in Dir, one bare repository for each folder.
type Snapshots struct {
	Dir string

	mu    sync.Mutex
	locks map[string]*sync.Mutex // by git dir: one git add at a time into a store's index
}

// GitDir is the repository that holds folder's snapshots.
func (s *Snapshots) GitDir(folder string) string {
	folder = filepath.Clean(folder)
	h := sha256.Sum256([]byte(folder))
	return filepath.Join(s.Dir, filepath.Base(folder)+"-"+hex.EncodeToString(h[:4])+".git")
}

func (s *Snapshots) lock(gitDir string) func() {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	l := s.locks[gitDir]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[gitDir] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// run runs git on folder's snapshot repository, with folder as its work tree.
func (s *Snapshots) run(ctx context.Context, folder string, args ...string) (string, error) {
	pre := []string{"--git-dir=" + s.GitDir(folder), "--work-tree=" + folder,
		"-c", "core.fsmonitor=false", "-c", "core.safecrlf=false",
		"-c", "user.name=Solo", "-c", "user.email=solo@localhost", "-c", "commit.gpgSign=false"}
	return Run(ctx, folder, append(pre, args...)...)
}

// tree writes what the folder holds now as a tree, and returns it. Call with the store's lock held.
func (s *Snapshots) tree(ctx context.Context, folder string) (string, error) {
	gd := s.GitDir(folder)
	if _, err := os.Stat(filepath.Join(gd, "HEAD")); err != nil {
		if err := os.MkdirAll(s.Dir, 0o755); err != nil {
			return "", err
		}
		if _, err := Run(ctx, s.Dir, "init", "-q", "--bare", gd); err != nil {
			return "", err
		}
	}
	// The folder's own exclusions when it is in git (its .gitignore files apply anyway), or else the
	// usual dependencies and build output. Written each time, as the folder's may change.
	exclude := snapshotExclude
	if b, err := os.ReadFile(filepath.Join(folder, ".git", "info", "exclude")); err == nil {
		exclude = string(b)
	} else if IsRepo(folder) {
		exclude = ""
	}
	if err := os.MkdirAll(filepath.Join(gd, "info"), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(gd, "info", "exclude"), []byte(exclude), 0o644); err != nil {
		return "", err
	}
	// --ignore-errors leaves out files it can't read (exit status 1) and takes the rest.
	if _, err := s.run(ctx, folder, "add", "-A", "--ignore-errors", "--", "."); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 1 {
			return "", err
		}
	}
	return s.run(ctx, folder, "write-tree")
}

// Take snapshots the folder as it is now, as a commit that ref (refs/solo/<thread>/<name>) then names,
// and returns the commit.
func (s *Snapshots) Take(ctx context.Context, folder, ref string) (string, error) {
	defer s.lock(s.GitDir(folder))()
	tree, err := s.tree(ctx, folder)
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree, "-m", "solo snapshot " + ref}
	if prev, err := s.run(ctx, folder, "rev-parse", "--verify", "-q", ref+"^{commit}"); err == nil && prev != "" {
		args = append(args, "-p", prev)
	}
	commit, err := s.run(ctx, folder, args...)
	if err != nil {
		return "", err
	}
	if _, err := s.run(ctx, folder, "update-ref", ref, commit); err != nil {
		return "", err
	}
	return commit, nil
}

// Changes lists what changed in the folder since the snapshot base.
func (s *Snapshots) Changes(ctx context.Context, folder, base string) ([]FileChange, error) {
	defer s.lock(s.GitDir(folder))()
	tree, err := s.tree(ctx, folder)
	if err != nil {
		return nil, err
	}
	numstat, err := s.run(ctx, folder, "diff-tree", "-r", "--numstat", "-z", "--no-renames", base, tree)
	if err != nil {
		return nil, err
	}
	names, err := s.run(ctx, folder, "diff-tree", "-r", "--name-status", "-z", "--no-renames", base, tree)
	if err != nil {
		return nil, err
	}
	byPath, order := parseChanges(numstat, names)
	out := make([]FileChange, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	return out, nil
}

// Diff is the unified diff of the folder since the snapshot base, with every path under prefix when
// it isn't "" (as DiffPrefixed).
func (s *Snapshots) Diff(ctx context.Context, folder, base, prefix string) (string, error) {
	defer s.lock(s.GitDir(folder))()
	tree, err := s.tree(ctx, folder)
	if err != nil {
		return "", err
	}
	args := []string{"diff", "--no-color", "--no-ext-diff"}
	if prefix != "" {
		args = append(args, "--src-prefix=a/"+prefix+"/", "--dst-prefix=b/"+prefix+"/")
	}
	return s.run(ctx, folder, append(args, base, tree)...)
}

// Drop removes the refs under prefix (refs/solo/<thread>/), so their snapshots can be collected.
func (s *Snapshots) Drop(ctx context.Context, folder, prefix string) error {
	gd := s.GitDir(folder)
	if _, err := os.Stat(gd); err != nil {
		return nil
	}
	defer s.lock(gd)()
	refs, err := Run(ctx, gd, "--git-dir="+gd, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range strings.Split(refs, "\n") {
		if r != "" {
			if _, err := Run(ctx, gd, "--git-dir="+gd, "update-ref", "-d", r); err != nil {
				errs = append(errs, err)
			}
		}
	}
	_, _ = Run(ctx, gd, "--git-dir="+gd, "-c", "gc.autoDetach=false", "gc", "--auto", "--quiet")
	return errors.Join(errs...)
}
