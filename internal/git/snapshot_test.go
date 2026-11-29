//go:build !js

package git

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A snapshot shows what changed in a folder since, without writing to the folder or its own .git.
func TestSnapshots(t *testing.T) {
	ctx := context.Background()
	s := &Snapshots{Dir: filepath.Join(t.TempDir(), "snapshots")}
	write := func(dir, name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := func(fc []FileChange) []string {
		var out []string
		for _, f := range fc {
			out = append(out, f.Status+" "+f.Path)
		}
		slices.Sort(out)
		return out
	}

	// A folder outside git: the usual dependency folders are left out.
	plain := filepath.Join(t.TempDir(), "plain")
	write(plain, "keep.txt", "one\n")
	write(plain, "gone.txt", "bye\n")
	write(plain, "node_modules/x/index.js", "dep\n")
	base, err := s.Take(ctx, plain, "refs/solo/t1/start")
	if err != nil {
		t.Fatal(err)
	}
	write(plain, "keep.txt", "one\ntwo\n")
	write(plain, "new.txt", "hi\n")
	write(plain, "node_modules/x/index.js", "dep 2\n")
	os.Remove(filepath.Join(plain, "gone.txt"))
	fc, err := s.Changes(ctx, plain, base)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(fc); strings.Join(got, ",") != "A new.txt,D gone.txt,M keep.txt" {
		t.Fatalf("changes %v", got)
	}
	d, err := s.Diff(ctx, plain, base, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d, "+two") || !strings.Contains(d, "+hi") || strings.Contains(d, "node_modules") {
		t.Fatalf("diff:\n%s", d)
	}
	if _, err := os.Stat(filepath.Join(plain, ".git")); err == nil {
		t.Fatal("the folder got a .git")
	}
	// A second snapshot under the same ref follows the first.
	if _, err := s.Take(ctx, plain, "refs/solo/t1/start"); err != nil {
		t.Fatal(err)
	}
	if out, err := Run(ctx, plain, "--git-dir="+s.GitDir(plain), "rev-list", "--count", "refs/solo/t1/start"); err != nil || out != "2" {
		t.Fatalf("history %q %v", out, err)
	}

	// A repository with no commits: its .gitignore applies, and nothing is added to its refs or index.
	repo := filepath.Join(t.TempDir(), "repo")
	os.MkdirAll(repo, 0o755)
	if _, err := Run(ctx, repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	write(repo, ".gitignore", "Saved/\n")
	write(repo, "Saved/log.txt", "log\n")
	write(repo, "main.cpp", "int main() {}\n")
	base, err = s.Take(ctx, repo, "refs/solo/t2/start")
	if err != nil {
		t.Fatal(err)
	}
	write(repo, "main.cpp", "int main() { return 0; }\n")
	write(repo, "Saved/log.txt", "log 2\n")
	if fc, err = s.Changes(ctx, repo, base); err != nil || strings.Join(paths(fc), ",") != "M main.cpp" {
		t.Fatalf("changes %v %v", paths(fc), err)
	}
	if refs, _ := Run(ctx, repo, "for-each-ref"); refs != "" {
		t.Fatalf("the repository got refs: %s", refs)
	}
	if st, _ := Run(ctx, repo, "status", "--porcelain"); !strings.Contains(st, "?? main.cpp") {
		t.Fatalf("the repository's index changed: %s", st)
	}
	if HasCommits(ctx, repo) {
		t.Fatal("the repository has commits now")
	}

	// Dropping a thread's snapshots removes its refs only.
	if err := s.Drop(ctx, plain, "refs/solo/t1/"); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, plain, "--git-dir="+s.GitDir(plain), "rev-parse", "--verify", "-q", "refs/solo/t1/start"); err == nil {
		t.Fatal("the ref is still there")
	}
	if _, err := Run(ctx, repo, "--git-dir="+s.GitDir(repo), "rev-parse", "--verify", "-q", "refs/solo/t2/start"); err != nil {
		t.Fatal("another folder's snapshot went too")
	}
}
