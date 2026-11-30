package forge

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// fakeCLI is a gh or glab that answers every command with what answer holds, so a test can change
// the answer between reads.
func fakeCLI(t *testing.T, k Kind) (*Client, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	dir := t.TempDir()
	answer := filepath.Join(dir, "answer.json")
	script := "#!/bin/sh\ncat '" + answer + "'\n"
	path := filepath.Join(dir, "cli")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Client{Kind: k, Path: path}, answer
}

func TestViewConflicts(t *testing.T) {
	ctx := context.Background()
	t.Run("github", func(t *testing.T) {
		c, answer := fakeCLI(t, GitHub)
		pr := PR{Kind: GitHub, URL: "https://github.com/acme/proj/pull/7", Number: 7}
		for _, tc := range []struct {
			status    string
			conflicts bool
			blocked   string
		}{
			{"DIRTY", true, "has conflicts"},
			{"CLEAN", false, ""},
			{"DIRTY", true, "has conflicts"},
			{"BEHIND", false, "behind its base branch"},
		} {
			j := `{"number":7,"url":"https://github.com/acme/proj/pull/7","state":"OPEN","isDraft":false,"autoMergeRequest":null,` +
				`"mergeStateStatus":"` + tc.status + `","reviewDecision":"","statusCheckRollup":[]}`
			if err := os.WriteFile(answer, []byte(j), 0o644); err != nil {
				t.Fatal(err)
			}
			var err error
			if pr, err = c.View(ctx, t.TempDir(), pr); err != nil {
				t.Fatal(err)
			}
			if pr.Conflicts != tc.conflicts || pr.Blocked != tc.blocked || pr.Mergeable != (tc.status == "CLEAN") {
				t.Fatalf("%s: conflicts %t, blocked %q, mergeable %t", tc.status, pr.Conflicts, pr.Blocked, pr.Mergeable)
			}
		}
	})
	t.Run("gitlab", func(t *testing.T) {
		c, answer := fakeCLI(t, GitLab)
		pr := PR{Kind: GitLab, URL: "https://gitlab.com/acme/proj/-/merge_requests/7", Number: 7}
		for _, tc := range []struct {
			status    string
			conflicts bool
			blocked   string
		}{
			{"conflict", true, "has conflicts"},
			{"mergeable", false, ""},
			{"conflict", true, "has conflicts"},
			{"need_rebase", false, "needs a rebase"},
		} {
			j := `{"iid":7,"web_url":"https://gitlab.com/acme/proj/-/merge_requests/7","state":"opened","draft":false,` +
				`"detailed_merge_status":"` + tc.status + `"}`
			if err := os.WriteFile(answer, []byte(j), 0o644); err != nil {
				t.Fatal(err)
			}
			var err error
			if pr, err = c.View(ctx, t.TempDir(), pr); err != nil {
				t.Fatal(err)
			}
			if pr.Conflicts != tc.conflicts || pr.Blocked != tc.blocked {
				t.Fatalf("%s: conflicts %t, blocked %q", tc.status, pr.Conflicts, pr.Blocked)
			}
		}
	})
}
