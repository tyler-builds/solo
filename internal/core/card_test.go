package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/git"
	"github.com/tyler-builds/solo/internal/store"
)

// waitCard waits until the card (by its builder) satisfies ok.
func waitCard(t *testing.T, c *Core, id string, ok func(ThreadView) bool) ThreadView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		v, _ := c.Thread(id)
		if v.Card != nil && ok(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("card %+v, status %s", v.Card, v.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func reviewed(v ThreadView) bool { return v.Card.Phase == CardReview && !v.InTurn }

func TestCardLeadBriefsAndReviews(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	e.c.UpdateSettings(func(s *Settings) {
		s.CardBriefModel, s.CardBriefEffort, s.CardReviewModel, s.CardReviewEffort = "opus", "medium", "fable", "high"
	})
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Card == nil || v.Card.Lead == "" || v.Card.Phase != CardPlanning || v.Card.Ask != "write hello.txt hi there" {
		t.Fatalf("new card %+v", v.Card)
	}
	lead, ok := e.c.Thread(v.Card.Lead)
	if !ok || lead.Kind != store.KindLead || lead.IsWorker || lead.Model != "opus" || lead.Effort != "medium" ||
		lead.Card.Builder != v.ID || lead.Card.Role != CardBriefer {
		t.Fatalf("briefer %+v", lead)
	}

	v = waitCard(t, e.c, v.ID, reviewed)
	if v.Card.Review != "✓ Reviewed: wrote hello.txt" || v.Card.Need != BriefNeedReview || v.Card.Rounds != 0 ||
		v.Card.Brief != "write hello.txt hi there" {
		t.Fatalf("card %+v", v.Card)
	}
	// The review is a session of its own, on the review model, told what was asked and briefed.
	reviewer, ok := e.c.Thread(v.Card.Reviewer)
	if !ok || reviewer.ID == lead.ID || reviewer.Model != "fable" || reviewer.Effort != "high" || reviewer.Card.Role != CardReviewer {
		t.Fatalf("reviewer %+v", reviewer)
	}
	ritems, _ := e.c.Items(ctx, reviewer.ID, 0)
	var rfirst UserData
	for _, it := range ritems {
		if it.Kind == ItemUser {
			it.Decode(&rfirst)
			break
		}
	}
	if !strings.HasPrefix(rfirst.Text, "The user asked:\n\nwrite hello.txt hi there\n\nThe builder was told:") {
		t.Fatalf("reviewer's first message %q", rfirst.Text)
	}
	if _, err := os.Stat(filepath.Join(v.WorktreePath, "hello.txt")); err != nil {
		t.Fatal("the builder didn't write the file:", err)
	}
	// The builder heard the lead's brief, from Solo; the lead worked in the builder's worktree.
	items, _ := e.c.Items(ctx, v.ID, 0)
	var first UserData
	for _, it := range items {
		if it.Kind == ItemUser {
			it.Decode(&first)
			break
		}
	}
	if first.Text != "write hello.txt hi there" || first.From != FromSolo {
		t.Fatalf("builder's first message %+v", first)
	}

	// The user's reply goes to the lead, which briefs the builder again.
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool {
		return reviewed(v) && v.Card.Ask == "write more.txt again" && strings.Contains(v.Card.Review, "more.txt")
	})
	if _, err := os.Stat(filepath.Join(v.WorktreePath, "more.txt")); err != nil {
		t.Fatal("the reply didn't reach the builder:", err)
	}
	heard := func(id string) bool {
		items, _ := e.c.Items(ctx, id, 0)
		for _, it := range items {
			var d UserData
			if it.Kind == ItemUser && it.Decode(&d) == nil && strings.HasPrefix(d.Text, "The user replied:") {
				return true
			}
		}
		return false
	}
	if !heard(reviewer.ID) || heard(lead.ID) {
		t.Fatalf("the reply went to the reviewer: %v, the briefer: %v", heard(reviewer.ID), heard(lead.ID))
	}
	if v.Card.Reviewer != reviewer.ID {
		t.Fatal("a second review made a second reviewer")
	}
}

func TestCardLeadAnswersBuilder(t *testing.T) {
	e := cardEnv(t)
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: "ask", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if v.Card.Review != "✓ Reviewed: Tabs" {
		t.Fatalf("card %+v", v.Card)
	}
}

func TestCardLeadAsksUser(t *testing.T) {
	e := cardEnv(t)
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: "unclear change", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if v.Card.Need != BriefNeedInput || v.Card.Review != "Needs you: which page?" || v.HasTranscript {
		t.Fatalf("card %+v, builder started %v", v.Card, v.HasTranscript)
	}
}

func TestCardModel(t *testing.T) {
	s := Settings{OrchestratorModel: "opus", OrchestratorEffort: "high"}
	if m, e := s.CardModel(CardBriefer); m != "opus" || e != "high" {
		t.Fatalf("default briefer %s/%s", m, e)
	}
	s.CardReviewModel = "fable"
	if m, e := s.CardModel(CardReviewer); m != "fable" || e != "" {
		t.Fatalf("reviewer %s/%s", m, e)
	}
	s.CardBriefEffort = "low"
	if m, e := s.CardModel(CardBriefer); m != "opus" || e != "low" {
		t.Fatalf("briefer with effort %s/%s", m, e)
	}
}

func TestLeadInstructions(t *testing.T) {
	s := Settings{}
	if got := leadInstructions(s, CardReviewer); got != DefaultCardReviewerPrompt {
		t.Fatalf("default reviewer instructions:\n%s", got)
	}
	s.CardBriefPrompt = "Brief tersely."
	if got := leadInstructions(s, CardBriefer); got != "Brief tersely." {
		t.Fatalf("custom briefer instructions:\n%s", got)
	}
	// What moves the card is in the tools, whatever the prompt says.
	var names []string
	for _, tool := range cardTools(CardReviewer) {
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "send_back,report,brief_builder,answer_builder" {
		t.Fatalf("reviewer tools %v", names)
	}
	for _, tool := range cardTools(CardBriefer) {
		if tool.Name == toolFix {
			t.Fatal("the briefer can send the builder back")
		}
	}
}

func TestLeadToolChecks(t *testing.T) {
	e := cardEnv(t)
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: "unclear change", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	waitCard(t, e.c, v.ID, reviewed)
	rid, _, err := e.c.reviewerFor(v.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.c.mu.Lock()
	r := e.c.threads[rid]
	e.c.mu.Unlock()
	call := func(name, args string) (string, bool) { return e.c.leadTool(r, name, json.RawMessage(args)) }
	if text, isErr := call(toolAnswer, `{"answer":"x"}`); !isErr || !strings.Contains(text, "isn't waiting") {
		t.Errorf("answer with no question: %q", text)
	}
	if text, isErr := call(toolReport, `{"message":"hi","need":"maybe"}`); !isErr || !strings.Contains(text, "need is") {
		t.Errorf("bad need: %q", text)
	}
	e.c.updateCard(v.ID, func(cs *CardState) { cs.Rounds = cardMaxRounds })
	if text, isErr := call(toolFix, `{"what_to_fix":"x"}`); !isErr || !strings.Contains(text, "report instead") {
		t.Errorf("fix past the limit: %q", text)
	}
	// Briefing the builder from a review is sending it back, so it counts against the limit too.
	e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = CardReviewing })
	if text, isErr := call(toolBrief, `{"instructions":"x"}`); !isErr || !strings.Contains(text, "report instead") {
		t.Errorf("brief from a review past the limit: %q", text)
	}
	if text, isErr := call(toolReport, `{"message":"All done.","need":"review"}`); isErr || !strings.HasPrefix(text, "Queued") {
		t.Errorf("report: %q", text)
	}
	if text, isErr := call(toolBrief, `{"instructions":"more"}`); !isErr || !strings.Contains(text, "already called") {
		t.Errorf("second call: %q", text)
	}
	b, _ := e.c.Thread(v.Card.Lead)
	e.c.mu.Lock()
	briefer := e.c.threads[b.ID]
	e.c.mu.Unlock()
	if text, isErr := e.c.leadTool(briefer, toolFix, json.RawMessage(`{"what_to_fix":"x"}`)); !isErr || !strings.Contains(text, "Only the reviewer") {
		t.Errorf("briefer sending back: %q", text)
	}
}

// Discarding a card ends its leads' sessions, and the turns they cut off move nothing.
func TestDiscardClosesLeads(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	lead, _ := e.c.Thread(v.Card.Lead)
	reviewer, _ := e.c.Thread(v.Card.Reviewer)
	if e.c.agent.Has(lead.SessionID) {
		t.Error("the briefer's session is still open after the reviewer took over")
	}
	if !e.c.agent.Has(reviewer.SessionID) {
		t.Fatal("the reviewer has no session")
	}
	if err := e.c.Discard(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if e.c.agent.Has(reviewer.SessionID) {
		t.Error("the reviewer's session is still open after discarding")
	}
	e.c.mu.Lock()
	over := e.c.threads[v.ID].cardOver
	e.c.mu.Unlock()
	if !over {
		t.Error("the discarded card isn't marked over")
	}
}

// cardEnv is newEnv with the fake claude as the claude that the card's leads (on claudesdk) run.
func cardEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	exe, _ := os.Executable()
	if err := e.c.UpdateSettings(func(s *Settings) { s.ClaudePath = exe }); err != nil {
		t.Fatal(err)
	}
	return e
}

// A card on a repository with no commits yet, as git init leaves one, has no branch to start a
// worktree from, so it works directly in the folder, like one outside git. Its leads still brief and
// review it: the reviewer compares snapshots of the folder, which Changes and Diff show too.
func TestCardOnRepoWithNoCommits(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	fresh := filepath.Join(e.root, "fresh")
	os.MkdirAll(fresh, 0o755)
	if _, err := git.Run(ctx, fresh, "init", "-q", "-b", "master"); err != nil {
		t.Fatal(err)
	}
	// A commit outside any branch, as T3 Code keeps its checkpoints, isn't one to start a worktree from.
	const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	checkpoint, err := git.Run(ctx, fresh, "-c", "user.name=T3", "-c", "user.email=t3@example.com", "commit-tree", emptyTree, "-m", "checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, fresh, "update-ref", "refs/t3/checkpoints/0", checkpoint); err != nil {
		t.Fatal(err)
	}
	e.c.RescanRepos()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "fresh", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Card == nil || v.Card.Lead == "" {
		t.Fatalf("an in-place card without a lead: %+v", v.Card)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if !v.InPlace || v.HasWorktree || v.Branch != "" || v.Error != "" || !v.HasSnapshot {
		t.Fatalf("thread %+v", v)
	}
	if v.Card.Review != "✓ Reviewed: wrote hello.txt" {
		t.Fatalf("card %+v", v.Card)
	}
	if b, err := os.ReadFile(filepath.Join(fresh, "hello.txt")); err != nil || string(b) != "hi there\n" {
		t.Fatalf("hello.txt %q %v", b, err)
	}
	ritems, _ := e.c.Items(ctx, v.Card.Reviewer, 0)
	var told UserData
	for _, it := range ritems {
		if it.Kind == ItemUser {
			it.Decode(&told)
			break
		}
	}
	gitDir := e.c.snaps.GitDir(fresh)
	if !strings.Contains(told.Text, "git --git-dir='"+gitDir+"' diff "+v.Parts[0].Snapshot+" ") {
		t.Fatalf("the reviewer wasn't told how to see the changes:\n%s", told.Text)
	}
	fc, err := e.c.Changes(ctx, v.ID)
	if err != nil || len(fc) != 1 || fc[0].Path != "hello.txt" || fc[0].Status != "A" {
		t.Fatalf("changes %+v %v", fc, err)
	}
	if d, err := e.c.Diff(ctx, v.ID); err != nil || !strings.Contains(d, "+hi there") {
		t.Fatalf("diff %q %v", d, err)
	}
	// The snapshots are Solo's own: the repository still has only T3's ref, and no commits.
	if refs, _ := git.Run(ctx, fresh, "for-each-ref", "--format=%(refname)"); refs != "refs/t3/checkpoints/0" {
		t.Fatalf("the repository's refs: %s", refs)
	}
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return v.Changed == 1 })
	if _, err := e.c.CreateWorker(ctx, WorkerSpec{Repos: []string{"fresh", "proj"}, Prompt: "both", FromUser: true}); err == nil || !strings.Contains(err.Error(), "no commits") {
		t.Fatalf("across fresh and proj: %v", err)
	}
	// Done drops the card's snapshots; the folder keeps its work.
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, fresh, "--git-dir="+gitDir, "rev-parse", "--verify", "-q", "refs/solo/"+v.ID+"/start"); err == nil {
		t.Fatal("the snapshot outlived the card")
	}
	if v, _ := e.c.Thread(v.ID); v.HasSnapshot {
		t.Fatal("a done card still has a snapshot")
	}
	if _, err := os.Stat(filepath.Join(fresh, "hello.txt")); err != nil {
		t.Fatal("Done touched the folder:", err)
	}
}

// The screenshots in the builder's report are kept on the card, to show with the review, and the
// reviewer is told the user sees them. The user's next ask starts without them.
func TestCardKeepsBuilderShots(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	shot := filepath.Join(e.root, "after shot.png")
	writePNG(t, shot, 40, 20)
	// The fake builder echoes its brief, which is the ask, so its report shows the image.
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "UI", FromUser: true,
		Prompt: "Done. ![the form after](<" + filepath.ToSlash(shot) + ">)"})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if len(v.Card.Shots) != 1 || v.Card.Shots[0].Alt != "the form after" ||
		filepath.Dir(v.Card.Shots[0].Path) != filepath.Join(e.dataDir, "attachments") {
		t.Fatalf("shots %+v", v.Card.Shots)
	}
	items, _ := e.c.Items(ctx, v.Card.Reviewer, 0)
	told := false
	for _, it := range items {
		var d UserData
		if it.Kind == ItemUser && it.Decode(&d) == nil && strings.Contains(d.Text, "The user sees the 1 screenshots") {
			told = true
		}
	}
	if !told {
		t.Error("the reviewer wasn't told the user sees the screenshots")
	}

	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && v.Card.Ask == "write more.txt again" })
	if len(v.Card.Shots) != 0 {
		t.Fatalf("a new ask kept the old shots %+v", v.Card.Shots)
	}
}

// The user's message to a card that is done reopens it: discarded, it gets a new worktree, and the
// reply goes to its lead, which briefs the builder and reviews the work again.
func TestCardReopensOnMessage(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if err := e.c.Discard(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ = e.c.Thread(v.ID); v.Status != StatusDiscarded || v.DoneAt.IsZero() {
		t.Fatalf("discarded card %s, done at %v", v.Status, v.DoneAt)
	}
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool {
		return reviewed(v) && v.Card.Ask == "write more.txt again" && strings.Contains(v.Card.Review, "more.txt")
	})
	if Finished(v.Status) || !v.DoneAt.IsZero() || !v.HasWorktree {
		t.Fatalf("reopened card %s, done at %v, worktree %v", v.Status, v.DoneAt, v.HasWorktree)
	}
	if _, err := os.Stat(filepath.Join(v.WorktreePath, "more.txt")); err != nil {
		t.Fatal("the reply didn't reach the builder:", err)
	}
}

// A card whose own pull request merged is reopened by a message, and stays open: Solo doesn't link the
// merged pull request again and close the card, cutting off the lead answering the reply.
func TestCardReopenedAfterItsPRMerged(t *testing.T) {
	gh := fakeGHOwn(t)
	e := cardEnv(t)
	withOrigin(t, e)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	waitCard(t, e.c, v.ID, reviewed)
	mergedByOwnPR(t, e, gh, v.ID, 17)

	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool {
		return reviewed(v) && v.Card.Ask == "write more.txt again" && strings.Contains(v.Card.Review, "more.txt")
	})
	e.c.countChanges(v.ID)
	v, _ = e.c.Thread(v.ID)
	if Finished(v.Status) || !v.DoneAt.IsZero() || !v.HasWorktree || v.PR != nil {
		t.Fatalf("reopened card %s, done at %v, worktree %v, PR %+v", v.Status, v.DoneAt, v.HasWorktree, v.PR)
	}
	for _, id := range []string{v.Card.Lead, v.Card.Reviewer} {
		if l, _ := e.c.Thread(id); l.Status == StatusFailed {
			t.Fatalf("lead %s failed: %s", l.Title, l.Error)
		}
	}
}

// A thread marked done is reopened by the user's message too.
func TestDoneThreadReopensOnMessage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, e.c, v.ID, StatusIdle)
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	if !v.DoneAt.IsZero() || v.Summary != "wrote more.txt" {
		t.Fatalf("thread %s, done at %v, summary %q", v.Status, v.DoneAt, v.Summary)
	}
}
