package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/git"
)

// A thread in three repositories with a pull request open in each, one of which merges while the
// other two are in review: the merged one's work has landed, so nothing offers to open a pull request
// or merge it again, though its branch still differs from where it started. New commits on that
// branch after are new work, which it offers to land.
func TestMergedPartIsNotOfferedAgain(t *testing.T) {
	gh := fakeGHMulti(t)
	e := newEnv(t)
	ctx := context.Background()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, name := range []string{"client", "api", "db"} {
		r := filepath.Join(e.root, name)
		os.MkdirAll(r, 0o755)
		run(r, "init", "-q", "-b", "main")
		run(r, "commit", "-q", "--allow-empty", "-m", "init")
		origin := filepath.Join(e.root, name+".git")
		run(e.root, "clone", "-q", "--bare", r, origin)
		run(r, "remote", "add", "origin", origin)
		run(r, "config", "solo.forge", "github")
	}
	e.c.RescanRepos()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repos: []string{"client", "api", "db"}, Title: "Audit export", Prompt: "write client/app.go hi"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, e.c, v.ID, StatusIdle)
	for _, msg := range []string{"write api/handler.go hi", "write db/0042_audit.sql create"} {
		if err := e.c.Send(ctx, v.ID, msg); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, e.c, v.ID, StatusIdle)
	}
	wait := func(what string, ok func(ThreadView) bool) ThreadView {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if v, _ = e.c.Thread(v.ID); ok(v) {
				return v
			}
		}
		t.Fatalf("%s: parts %+v", what, v.Parts)
		return v
	}
	wait("counted", func(v ThreadView) bool { return v.CanOpenPR && v.Parts[2].Changed == 1 && v.Parts[2].CanOpenPR })

	setViewMulti(t, gh, "OPEN", "BLOCKED")
	if prs, err := e.c.OpenPRFor(ctx, v.ID, "", false); err != nil || len(prs) != 3 {
		t.Fatalf("opened %+v %v", prs, err)
	}
	// client's pull request (#1) merges; api's and db's stay in review.
	merged := `{"number":__NUM__,"url":"__URL__","state":"MERGED","isDraft":false,"autoMergeRequest":null,"mergeStateStatus":"UNKNOWN","reviewDecision":"","statusCheckRollup":[]}`
	if err := os.WriteFile(filepath.Join(gh, "view-1.json"), []byte(merged), 0o644); err != nil {
		t.Fatal(err)
	}
	e.c.CheckPRs(ctx)
	check := func(when string) {
		t.Helper()
		v, _ = e.c.Thread(v.ID)
		c := v.Parts[0]
		if c.PR == nil || c.PR.State != "merged" || c.Changed != 1 {
			t.Fatalf("%s: client %+v", when, c)
		}
		if c.CanOpenPR || c.CanMergeLocal || c.CanMerge || v.CanOpenPR || v.CanMergeLocal || v.CanMerge {
			t.Fatalf("%s: offers to land merged work again: thread open %t local %t merge %t, client %+v", when, v.CanOpenPR, v.CanMergeLocal, v.CanMerge, c)
		}
		if v.Status != StatusIdle || !v.Unlanded {
			t.Fatalf("%s: status %s, unlanded %t", when, v.Status, v.Unlanded)
		}
		if err := e.c.AddProposal(v.ID, "ship it"); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
	}
	if _, err := e.c.EnsureOrchestrator(); err != nil {
		t.Fatal(err)
	}
	check("after client's merged")
	e.c.countChanges(v.ID)
	check("after a recount")
	// A pull request seen merged before Solo recorded where (an older Solo) counts from the branch as
	// it is when next counted.
	e.c.mu.Lock()
	e.c.threads[v.ID].parts[0].Landed = ""
	e.c.mu.Unlock()
	e.c.countChanges(v.ID)
	check("after a recount with nothing recorded")
	e.c.mu.Lock()
	landed := e.c.threads[v.ID].parts[0].Landed
	e.c.mu.Unlock()
	if landed == "" {
		t.Fatal("where it merged wasn't recorded")
	}

	// New work on client's branch after its pull request merged is still to land.
	wt := v.Parts[0].Worktree
	os.WriteFile(filepath.Join(wt, "more.go"), []byte("more"), 0o644)
	run(wt, "add", "-A")
	run(wt, "commit", "-q", "-m", "more")
	e.c.countChanges(v.ID)
	v = wait("new work offered", func(v ThreadView) bool { return v.Parts[0].CanOpenPR && v.CanOpenPR })
	if v.Parts[1].CanOpenPR || v.Parts[2].CanOpenPR {
		t.Fatalf("open parts offered: %+v", v.Parts)
	}

	// The other two merging closes the thread only once client's new work has landed too: here it hasn't.
	setViewMulti(t, gh, "MERGED", "UNKNOWN")
	e.c.CheckPRs(ctx)
	if v, _ = e.c.Thread(v.ID); v.Status == StatusMerged {
		t.Fatal("merged with client's new work unlanded")
	}
}
