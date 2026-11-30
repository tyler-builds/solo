package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/git"
)

// cardPR gives a card's builder an open pull request, read clean, then conflicting when conflicts is
// set: the PRConflicts event, as a poll of the forge raises it.
func cardPR(e *env, v ThreadView, conflicts bool) {
	pr := forge.PR{Kind: forge.GitHub, URL: "https://github.com/acme/proj/pull/7", Number: 7, State: forge.StateOpen,
		Checks: forge.ChecksPassing, Mergeable: !conflicts, Conflicts: conflicts}
	if conflicts {
		pr.Blocked = "has conflicts"
	}
	e.c.applyPR(v.ID, v.Parts[0].Repo, pr, "")
}

// builderMessages counts the messages a card's builder was sent.
func builderMessages(t *testing.T, e *env, id string) int {
	t.Helper()
	items, _ := e.c.Items(context.Background(), id, 0)
	n := 0
	for _, it := range items {
		if it.Kind == ItemUser {
			n++
		}
	}
	return n
}

// A card waiting on the user's review whose pull request comes to conflict goes back to work by
// itself: its builder is told to merge the base in, and the reviewer, told the round was automatic,
// writes its review again. Once is all: a pull request that still conflicts after it sends nothing
// more.
func TestCardResolvesConflicts(t *testing.T) {
	e := cardEnv(t)
	v, r := reviewedCard(t, e)
	cardPR(e, v, false)
	cardPR(e, v, true)
	v, _ = e.c.Thread(v.ID)
	if v.Card.Phase != CardBuilding || v.Card.Rounds != 0 || v.Card.Conflicts != CardConflictsResolving ||
		!strings.Contains(v.Card.Brief, "PR #7 conflicts with main and can't merge") ||
		!strings.Contains(v.Card.Brief, "merge origin/main into the branch") ||
		!strings.Contains(v.Card.Brief, "Don't push or merge the pull request") {
		t.Fatalf("card after the conflicts %+v", v.Card)
	}
	if n := noticesWith(t, e, v.ID, "Solo asked the builder to resolve the conflicts."); n != 1 {
		t.Fatalf("%d notices", n)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if v.Card.Conflicts != "" || !strings.HasPrefix(v.Card.Review, "✓ Reviewed:") {
		t.Fatalf("card after the conflicts round %+v", v.Card)
	}
	if got := lastUserText(t, e, r.row.ID); !strings.Contains(got, "This round was automatic, not the user's: PR #7 conflicted with main") ||
		!strings.Contains(got, "Your review updates your last one") {
		t.Fatalf("the reviewer was told %q", got)
	}

	// It still conflicts after the builder's try: no new event, so nothing more is sent.
	sent := builderMessages(t, e, v.ID)
	cardPR(e, v, true)
	e.c.leadDone(v.ID, leadReply{kind: "report", need: BriefNeedReview, body: "Reviewed again."}, 0, nil)
	time.Sleep(100 * time.Millisecond)
	if v, _ = e.c.Thread(v.ID); v.Card.Phase != CardReview || builderMessages(t, e, v.ID) != sent {
		t.Fatalf("sent again: card %+v, %d messages, had %d", v.Card, builderMessages(t, e, v.ID), sent)
	}
}

// With Settings at "Just notify me", a card only shows its conflicts.
func TestCardConflictsNotify(t *testing.T) {
	e := cardEnv(t)
	e.c.UpdateSettings(func(s *Settings) { s.OnChecksFail = ChecksNotify })
	v, _ := reviewedCard(t, e)
	cardPR(e, v, false)
	cardPR(e, v, true)
	if v, _ = e.c.Thread(v.ID); v.Card.Phase != CardReview || v.Card.Conflicts != "" || !v.PR.Conflicts {
		t.Fatalf("card %+v", v.Card)
	}
}

// A card at work when its pull request comes to conflict keeps them for the lead's next plain review,
// and then goes straight to its builder without announcing the review; one that reads clean by then
// sends nothing, and one whose review needs the user keeps them for the review after.
func TestCardConflictsWait(t *testing.T) {
	e := cardEnv(t)
	v, _ := reviewedCard(t, e)
	var ready atomic.Int32
	e.c.Subscribe(func(ch Change) {
		if ch.CardReady && ch.ThreadID == v.ID {
			ready.Add(1)
		}
	})
	busy := func() { e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = CardReviewing }) }
	review := func(need string) {
		e.c.leadDone(v.ID, leadReply{kind: "report", need: need, body: "The work, reviewed."}, 0, nil)
	}
	conflicts := func() string { v, _ := e.c.Thread(v.ID); return v.Card.Conflicts }

	// Reads clean again before the review: nothing is sent.
	busy()
	cardPR(e, v, false)
	cardPR(e, v, true)
	if v, _ := e.c.Thread(v.ID); v.Card.Phase != CardReviewing || conflicts() != CardConflictsWaiting {
		t.Fatalf("at work %+v", v.Card)
	}
	cardPR(e, v, false)
	sent := builderMessages(t, e, v.ID)
	review(BriefNeedReview)
	if v, _ := e.c.Thread(v.ID); v.Card.Phase != CardReview || conflicts() != "" || builderMessages(t, e, v.ID) != sent {
		t.Fatalf("clean by the review: %+v", v.Card)
	}

	// A review that needs the user keeps them; the next plain one hands them over, unannounced.
	busy()
	cardPR(e, v, true)
	review(BriefNeedInput)
	if v, _ := e.c.Thread(v.ID); v.Card.Phase != CardReview || conflicts() != CardConflictsWaiting {
		t.Fatalf("after a review that needs input %+v", v.Card)
	}
	busy()
	ready.Store(0)
	review(BriefNeedReview)
	v, _ = e.c.Thread(v.ID)
	if v.Card.Phase != CardBuilding || conflicts() != CardConflictsResolving || v.Card.Review != "The work, reviewed." ||
		!strings.Contains(v.Card.Brief, "conflicts with main") {
		t.Fatalf("after the plain review %+v", v.Card)
	}
	if n := ready.Load(); n != 0 {
		t.Fatalf("the review was announced %d times before the builder went back to work", n)
	}
	waitCard(t, e.c, v.ID, reviewed)
}

func noticesWith(t *testing.T, e *env, id, text string) int {
	t.Helper()
	items, _ := e.c.Items(context.Background(), id, 0)
	n := 0
	for _, it := range items {
		var d NoticeData
		if it.Kind == ItemNotice && it.Decode(&d) == nil && strings.Contains(d.Text, text) {
			n++
		}
	}
	return n
}

// A branch that merged its moved base in counts its changes from where it took the base, so only its
// own files show; one that didn't keeps where it started.
func TestBaseCommitFollowsMergedBase(t *testing.T) {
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
	origin := filepath.Join(e.root, "origin.git")
	run(e.root, "clone", "-q", "--bare", e.repo, origin)
	run(e.repo, "remote", "add", "origin", origin)
	run(e.repo, "fetch", "-q", "origin")

	worker := func(title, file string) ThreadView {
		t.Helper()
		v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: title, Prompt: "write " + file + " hi"})
		if err != nil {
			t.Fatal(err)
		}
		v = waitStatus(t, e.c, v.ID, StatusIdle)
		run(v.WorktreePath, "add", "-A")
		run(v.WorktreePath, "commit", "-q", "-m", title)
		return v
	}
	merged, kept := worker("Merges", "mine.txt"), worker("Keeps", "own.txt")
	started := merged.Parts[0].BaseCommit

	// Others' work lands on main.
	os.WriteFile(filepath.Join(e.repo, "theirs.txt"), []byte("theirs\n"), 0o644)
	run(e.repo, "add", "-A")
	run(e.repo, "commit", "-q", "-m", "theirs")
	run(e.repo, "push", "-q", "origin", "main")
	run(merged.WorktreePath, "fetch", "-q", "origin")
	run(merged.WorktreePath, "merge", "-q", "--no-edit", "origin/main")

	e.c.recount(merged.ID)
	e.c.recount(kept.ID)
	v, _ := e.c.Thread(merged.ID)
	want := run(merged.WorktreePath, "merge-base", "HEAD", "origin/main")
	if v.Parts[0].BaseCommit != want || want == started {
		t.Fatalf("base commit %s, want %s (started at %s)", v.Parts[0].BaseCommit, want, started)
	}
	fc, err := git.Changes(ctx, v.WorktreePath, v.Parts[0].BaseCommit)
	if err != nil {
		t.Fatal(err)
	}
	if len(fc) != 1 || fc[0].Path != "mine.txt" || v.Changed != 1 {
		t.Fatalf("changes %+v, counted %d", fc, v.Changed)
	}
	if k, _ := e.c.Thread(kept.ID); k.Parts[0].BaseCommit != kept.Parts[0].BaseCommit {
		t.Fatalf("a branch that didn't merge the base moved from %s to %s", kept.Parts[0].BaseCommit, k.Parts[0].BaseCommit)
	}
	// Saved: a restart reads the moved base.
	e.c.mu.Lock()
	row := e.c.threads[merged.ID].row
	e.c.mu.Unlock()
	if row.BaseCommit != want {
		t.Fatalf("row base commit %s", row.BaseCommit)
	}
}
