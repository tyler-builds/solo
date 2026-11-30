package core

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/git"
)

// A pull request that comes to conflict with its base branch is said once: a notice in the thread and
// a PRConflicts event for Solo. Reading it again unchanged says nothing more, and a clean read clears
// it, so a later conflict is said again.
func TestPRConflictsEvent(t *testing.T) {
	gh := fakeGH(t)
	e := newEnv(t)
	ctx := context.Background()
	run := func(dir string, args ...string) {
		t.Helper()
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	origin := filepath.Join(e.root, "origin.git")
	run(e.root, "clone", "-q", "--bare", e.repo, origin)
	run(e.repo, "remote", "add", "origin", origin)
	run(e.repo, "config", "solo.forge", "github")
	var mu sync.Mutex
	var events []string
	e.c.Subscribe(func(ch Change) {
		if ch.PREvent != "" {
			mu.Lock()
			events = append(events, ch.PREvent)
			mu.Unlock()
		}
	})
	count := func(want string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, ev := range events {
			if ev == want {
				n++
			}
		}
		return n
	}
	notices := func(id, text string) int {
		t.Helper()
		items, err := e.c.Items(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range items {
			var d NoticeData
			if it.Kind == ItemNotice && it.Decode(&d) == nil && strings.Contains(d.Text, text) {
				n++
			}
		}
		return n
	}

	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Add hello", Prompt: "write hello.txt hi"})
	if err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	for deadline := time.Now().Add(5 * time.Second); (v.Changed < 0 || v.Forge == "") && time.Now().Before(deadline); v, _ = e.c.Thread(v.ID) {
		time.Sleep(20 * time.Millisecond)
	}
	setView(t, gh, "OPEN", "CLEAN", "test=SUCCESS")
	if _, err := e.c.OpenPR(ctx, v.ID, false); err != nil {
		t.Fatal(err)
	}
	e.c.CheckPRs(ctx)
	if n := count(PRConflicts); n != 0 {
		t.Fatalf("%d conflicts events for a clean PR", n)
	}

	setView(t, gh, "OPEN", "DIRTY", "test=SUCCESS")
	e.c.CheckPRs(ctx)
	e.c.CheckPRs(ctx) // unchanged: nothing new
	if n := count(PRConflicts); n != 1 {
		t.Fatalf("%d conflicts events, want 1: %v", n, events)
	}
	if n := notices(v.ID, "PR #7 has merge conflicts with main."); n != 1 {
		t.Fatalf("%d conflicts notices, want 1", n)
	}
	if v, _ = e.c.Thread(v.ID); !v.PR.Conflicts || v.PR.Mergeable || v.CanMerge {
		t.Fatalf("conflicting PR %+v", v.PR)
	}
	// The base branch moves: GitHub can't tell for a read, then still conflicts. Nothing new is said.
	setView(t, gh, "OPEN", "UNKNOWN", "test=SUCCESS")
	e.c.CheckPRs(ctx)
	if v, _ = e.c.Thread(v.ID); !v.PR.Conflicts {
		t.Fatalf("conflicts forgotten while GitHub works it out: %+v", v.PR)
	}
	setView(t, gh, "OPEN", "DIRTY", "test=SUCCESS")
	e.c.CheckPRs(ctx)
	if n, m := count(PRConflicts), notices(v.ID, "has merge conflicts"); n != 1 || m != 1 {
		t.Fatalf("after DIRTY, UNKNOWN, DIRTY: %d conflicts events and %d notices, want 1 each", n, m)
	}

	// The fix lands and the forge reads it clean: back to the normal flow.
	setView(t, gh, "OPEN", "CLEAN", "test=SUCCESS")
	e.c.CheckPRs(ctx)
	if v, _ = e.c.Thread(v.ID); v.PR.Conflicts || !v.CanMerge {
		t.Fatalf("resolved PR %+v", v.PR)
	}

	// Conflicts and failed checks at once: the conflicts event, with both notices.
	setView(t, gh, "OPEN", "DIRTY", "test=FAILURE")
	e.c.CheckPRs(ctx)
	if n := count(PRConflicts); n != 2 {
		t.Fatalf("%d conflicts events, want 2: %v", n, events)
	}
	if n := notices(v.ID, "Checks failed on PR #7"); n != 1 {
		t.Fatalf("%d failed checks notices, want 1", n)
	}

	// A pull request found already conflicting is said with the finding: the next read sees no change.
	setView(t, gh, "OPEN", "CLEAN", "test=SUCCESS")
	e.c.CheckPRs(ctx)
	v, _ = e.c.Thread(v.ID)
	found := *v.PR
	found.Conflicts, found.Mergeable, found.Blocked = true, false, "has conflicts"
	e.c.applyPR(v.ID, v.Parts[0].Repo, found, PRFound)
	mu.Lock()
	last := events[len(events)-2:]
	mu.Unlock()
	if last[0] != PRFound || last[1] != PRConflicts {
		t.Fatalf("events after finding a conflicting PR: %v", events)
	}
}
