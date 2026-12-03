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
	if strings.Join(names, ",") != "send_back,report,brief_builder,answer_builder,add_repo,remove_repo" {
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

// A brief that names a model and effort (the user asked for them) puts the builder on them before its
// first turn: its session starts on them. A later brief from a reply changes the model again, keeping
// the effort when it names none.
func TestCardBriefSetsBuilderModel(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	e.c.UpdateSettings(func(s *Settings) { s.WorkerModel = "sonnet" })
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repo: "proj", Prompt: "model:Fable/High write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if v.Model != "fable" || v.Effort != "high" || v.ActualModel != "fable" || v.Card.Brief != "write hello.txt hi there" {
		t.Fatalf("builder on %s/%s (session %s), brief %q", v.Model, v.Effort, v.ActualModel, v.Card.Brief)
	}
	if p := e.c.openParams(v.Thread); p.Model != "fable" || p.Effort != "high" {
		t.Fatalf("builder's session params %s/%s", p.Model, p.Effort)
	}
	if _, err := os.Stat(filepath.Join(v.WorktreePath, "hello.txt")); err != nil {
		t.Fatal("the builder didn't write the file:", err)
	}

	if err := e.c.Send(ctx, v.ID, "model:haiku write more.txt again"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && strings.Contains(v.Card.Review, "more.txt") })
	if v.Model != "haiku" || v.Effort != "high" || v.ActualModel != "haiku" {
		t.Fatalf("builder after the reply on %s/%s (session %s)", v.Model, v.Effort, v.ActualModel)
	}
}

// With no model named, the builder runs on Settings' worker model.
func TestCardBriefKeepsSettingsModel(t *testing.T) {
	e := cardEnv(t)
	e.c.UpdateSettings(func(s *Settings) { s.WorkerModel, s.WorkerEffort = "sonnet", "medium" })
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if p := e.c.openParams(v.Thread); v.Model != "sonnet" || v.Effort != "" || v.ActualModel != "sonnet" || p.Effort != "medium" {
		t.Fatalf("builder on %s/%s (session %s, effort %s)", v.Model, v.Effort, v.ActualModel, p.Effort)
	}
}

// A model or effort Solo doesn't take is a tool error that queues nothing: the builder never starts.
func TestCardBriefBadModel(t *testing.T) {
	e := cardEnv(t)
	e.c.UpdateSettings(func(s *Settings) { s.WorkerModel = "sonnet" })
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: "model:gpt-5/high write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	if v.HasTranscript || v.Model != "sonnet" || v.Effort != "" || v.Card.Brief != "" || v.Card.Need != BriefNeedInput {
		t.Fatalf("builder started %v on %s/%s, card %+v", v.HasTranscript, v.Model, v.Effort, v.Card)
	}
	e.c.mu.Lock()
	lead := e.c.threads[v.Card.Lead]
	e.c.mu.Unlock()
	for _, args := range []string{
		`{"instructions":"x","model":"gpt-5"}`,
		`{"instructions":"x","model":"fable high"}`,
		`{"instructions":"x","model":"fable","effort":"extreme"}`,
	} {
		text, isErr := e.c.leadTool(lead, toolBrief, json.RawMessage(args))
		e.c.mu.Lock()
		queued := lead.leadAction != nil
		e.c.mu.Unlock()
		if !isErr || queued || !strings.Contains(text, "Nothing was queued") {
			t.Errorf("%s: %q, queued %v", args, text, queued)
		}
	}
}

func TestCheckModel(t *testing.T) {
	for _, c := range []struct{ model, effort, wantModel, wantEffort string }{
		{"", "", "", ""},
		{"Fable", "High", "fable", "high"},
		{" opus ", "", "opus", ""},
		{"sonnet[1m]", "max", "sonnet[1m]", "max"},
		{"claude-fable-5-2", "xhigh", "claude-fable-5-2", "xhigh"},
		{"us.anthropic.claude-opus-5-5-v1:0", "", "us.anthropic.claude-opus-5-5-v1:0", ""},
		{"", "low", "", "low"},
	} {
		m, e, err := CheckModel(c.model, c.effort)
		if err != nil || m != c.wantModel || e != c.wantEffort {
			t.Errorf("CheckModel(%q, %q) = %q, %q, %v", c.model, c.effort, m, e, err)
		}
	}
	for _, c := range [][2]string{{"gpt-5", ""}, {"claude", ""}, {"claude-", ""}, {"Claude-", ""}, {"claude-5-5", ""}, {"us.anthropic.claude", ""}, {"fable high", ""}, {"Fable High", ""}, {"", "extreme"}, {"opus", "default"}} {
		if _, _, err := CheckModel(c[0], c[1]); err == nil {
			t.Errorf("CheckModel(%q, %q) took it", c[0], c[1])
		}
	}
}

// brief_builder from a review is sending the builder back, and still puts it on the model asked for:
// its session restarts on it, keeping its context.
func TestCardSendBackSetsBuilderModel(t *testing.T) {
	e := cardEnv(t)
	e.c.UpdateSettings(func(s *Settings) { s.WorkerModel = "sonnet" })
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	e.c.mu.Lock()
	r := e.c.threads[v.Card.Reviewer]
	e.c.mu.Unlock()
	e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = CardReviewing })
	if text, isErr := e.c.leadTool(r, toolBrief, json.RawMessage(`{"instructions":"write more.txt again","model":"opus","effort":"low"}`)); isErr {
		t.Fatal(text)
	}
	e.c.mu.Lock()
	action := r.leadAction
	r.leadAction = nil
	e.c.mu.Unlock()
	if action == nil || action.kind != "fix" || action.model != "opus" || action.effort != "low" {
		t.Fatalf("queued %+v", action)
	}
	e.c.leadDone(v.ID, *action, 0, nil) // as cardSettled does at the end of the reviewer's turn
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && strings.Contains(v.Card.Review, "more.txt") })
	if v.Card.Rounds != 1 || v.Model != "opus" || v.Effort != "low" || v.ActualModel != "opus" {
		t.Fatalf("builder on %s/%s (session %s), rounds %d", v.Model, v.Effort, v.ActualModel, v.Card.Rounds)
	}
	if p := e.c.openParams(v.Thread); p.Model != "opus" || p.Effort != "low" || !p.Resume {
		t.Fatalf("builder's session params %+v", p)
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
// reviewer is told the user sees them. They stay with that review while the user's reply is worked on;
// the review of the reply comes with the screenshots of the builder's reports since, here none.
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

	reviewAt := v.Card.ReviewAt
	if err := e.c.Send(ctx, v.ID, "write more.txt again"); err != nil {
		t.Fatal(err)
	}
	// Until the reply's review replaces it, the last review keeps its screenshots.
	if now, _ := e.c.Thread(v.ID); now.Card.ReviewAt.Equal(reviewAt) && len(now.Card.Shots) != 1 {
		t.Fatalf("the reply dropped the review's shots: %+v", now.Card.Shots)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && v.Card.ReviewAt.After(reviewAt) })
	if v.Card.Ask != "write more.txt again" || len(v.Card.Shots) != 0 || len(v.Card.Reported) != 0 {
		t.Fatalf("the reply's review kept the old shots: %+v", v.Card)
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

// extraRepo makes another repository next to proj, with a commit on main, and has Solo find it.
func extraRepo(t *testing.T, e *env, name string) string {
	t.Helper()
	r := filepath.Join(e.root, name)
	os.MkdirAll(r, 0o755)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		if _, err := git.Run(context.Background(), r, args...); err != nil {
			t.Fatal(err)
		}
	}
	e.c.RescanRepos()
	return r
}

// reviewedCard makes a card on proj and waits for its first review; it returns the card and its
// reviewer.
func reviewedCard(t *testing.T, e *env) (ThreadView, *thread) {
	t.Helper()
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Title: "Hello", Prompt: "write hello.txt hi there", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	e.c.mu.Lock()
	r := e.c.threads[v.Card.Reviewer]
	e.c.mu.Unlock()
	if r == nil {
		t.Fatal("no reviewer")
	}
	return v, r
}

// where is where a card's sessions run: the builder's folder, and its reviewer's.
func where(t *testing.T, e *env, builderID string, r *thread) (builder, lead string) {
	t.Helper()
	v, _ := e.c.Thread(builderID)
	e.c.mu.Lock()
	row := r.row
	e.c.mu.Unlock()
	return e.c.openParams(v.Thread).Cwd, e.c.leadParams(row).Cwd
}

// A card's lead adds a repository: the builder works in a worktree of it on the card's branch, hears
// of it with its next brief, and the card's sessions stay where they were. Taking it off again removes
// the worktree, and a branch with commits is kept, for adding it back.
func TestCardAddAndRemoveRepo(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	lib := extraRepo(t, e, "lib")
	v, r := reviewedCard(t, e)
	bDir, lDir := where(t, e, v.ID, r)
	if bDir != v.WorktreePath || lDir != bDir {
		t.Fatalf("before: builder in %s, lead in %s, worktree %s", bDir, lDir, v.WorktreePath)
	}

	text, isErr := e.c.leadTool(r, toolAddRepo, json.RawMessage(`{"repo":"lib"}`))
	if isErr {
		t.Fatal(text)
	}
	v, _ = e.c.Thread(v.ID)
	if len(v.Parts) != 2 || v.Parts[1].Repo != lib {
		t.Fatalf("parts %+v", v.Parts)
	}
	added := v.Parts[1]
	if added.Worktree != filepath.Join(e.c.threadDir(v.Thread), "lib") || !strings.Contains(text, added.Worktree) ||
		!strings.Contains(text, "doesn't end your turn") {
		t.Fatalf("added at %s, told %q", added.Worktree, text)
	}
	if git.CurrentBranch(ctx, added.Worktree) != v.Parts[0].Branch || added.BaseBranch != "main" || added.BaseCommit == "" {
		t.Fatalf("added part %+v on branch %q", added.Part, git.CurrentBranch(ctx, added.Worktree))
	}
	if b, l := where(t, e, v.ID, r); b != bDir || l != lDir || v.Dir != bDir || e.c.sessionDir(v.Thread) != bDir {
		t.Fatalf("after adding: builder in %s, lead in %s, view dir %s; want %s", b, l, v.Dir, bDir)
	}
	e.c.mu.Lock()
	rrow := r.row
	e.c.mu.Unlock()
	lp := e.c.leadParams(rrow)
	if bp := e.c.openParams(v.Thread); len(bp.AdditionalDirectories) != 1 || bp.AdditionalDirectories[0] != added.Worktree ||
		len(lp.AdditionalDirectories) != 1 || lp.AdditionalDirectories[0] != added.Worktree {
		t.Fatalf("additional directories: builder %v, lead %v", bp.AdditionalDirectories, lp.AdditionalDirectories)
	}
	if !strings.Contains(workerInstructions(v.Thread, ""), "- "+added.Worktree+": a worktree of "+lib) {
		t.Fatalf("the builder's instructions don't list the added worktree:\n%s", workerInstructions(v.Thread, ""))
	}
	// Changes and Diff cover it.
	if err := os.WriteFile(filepath.Join(added.Worktree, "lib.txt"), []byte("lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fc, err := e.c.Changes(ctx, v.ID); err != nil || !slicesContainsPath(fc, "lib/lib.txt") {
		t.Fatalf("changes %+v %v", fc, err)
	}

	// The builder's next brief starts with what changed, once.
	e.c.leadDone(v.ID, leadReply{kind: "brief", body: "carry on"}, 0, nil)
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && v.Card.Brief == "carry on" })
	if v.Card.Folders != "" {
		t.Fatalf("the note outlived the brief: %q", v.Card.Folders)
	}
	brief := lastUserText(t, e, v.ID)
	if !strings.HasPrefix(brief, foldersNote+"- Added "+lib+": its worktree is "+added.Worktree+", on branch "+v.Parts[0].Branch) ||
		!strings.HasSuffix(brief, "\n\ncarry on") {
		t.Fatalf("the builder's brief:\n%s", brief)
	}

	// Taken off again, with a commit on its branch: the worktree goes, the branch stays.
	if _, err := git.CommitAll(ctx, added.Worktree, "lib"); err != nil {
		t.Fatal(err)
	}
	text, isErr = e.c.leadTool(r, toolRemoveRepo, json.RawMessage(`{"repo":"lib"}`))
	if isErr || !strings.Contains(text, "is kept") {
		t.Fatalf("remove: %q", text)
	}
	v, _ = e.c.Thread(v.ID)
	if len(v.Parts) != 1 || e.c.sessionDir(v.Thread) != bDir || v.Dir != bDir {
		t.Fatalf("after removing: parts %+v, session in %s", v.Parts, e.c.sessionDir(v.Thread))
	}
	if _, err := os.Stat(added.Worktree); !os.IsNotExist(err) {
		t.Fatalf("the removed worktree is still there: %v", err)
	}
	if !git.BranchExists(ctx, lib, added.Branch) || len(v.Card.Kept) != 1 || !strings.Contains(v.Card.Folders, "- Removed "+lib) {
		t.Fatalf("branch kept %v, card %+v", git.BranchExists(ctx, lib, added.Branch), v.Card)
	}
	// Added back, it picks the branch up again, with its commit.
	if text, isErr = e.c.leadTool(r, toolAddRepo, json.RawMessage(`{"repo":"lib"}`)); isErr {
		t.Fatal(text)
	}
	v, _ = e.c.Thread(v.ID)
	if b, err := os.ReadFile(filepath.Join(v.Parts[1].Worktree, "lib.txt")); err != nil || string(b) != "lib\n" || len(v.Card.Kept) != 0 {
		t.Fatalf("re-added: %q %v, kept %v", b, err, v.Card.Kept)
	}
	// Taken off with nothing of its own, its branch goes too.
	dir := v.Parts[1].Worktree
	if _, err := git.Run(ctx, dir, "reset", "-q", "--hard", v.Parts[1].BaseCommit); err != nil {
		t.Fatal(err)
	}
	if text, isErr = e.c.leadTool(r, toolRemoveRepo, json.RawMessage(`{"repo":"lib"}`)); isErr || strings.Contains(text, "is kept") {
		t.Fatalf("remove: %q", text)
	}
	if git.BranchExists(ctx, lib, added.Branch) {
		t.Fatal("the branch of a repository with no commits of its own was kept")
	}
	if b, _ := where(t, e, v.ID, r); b != bDir {
		t.Fatalf("the builder moved to %s", b)
	}
}

// slicesContainsPath reports whether the changes include the path.
func slicesContainsPath(fc []git.FileChange, path string) bool {
	for _, f := range fc {
		if f.Path == path {
			return true
		}
	}
	return false
}

// lastUserText is the last message the thread was sent.
func lastUserText(t *testing.T, e *env, id string) string {
	t.Helper()
	items, _ := e.c.Items(context.Background(), id, 0)
	var last UserData
	for _, it := range items {
		if it.Kind == ItemUser {
			it.Decode(&last)
		}
	}
	return last.Text
}

// What a lead can't do to a card's folders is refused, saying why, and none of it is the turn's call.
func TestCardRepoRefusals(t *testing.T) {
	e := cardEnv(t)
	extraRepo(t, e, "lib")
	plain := filepath.Join(e.root, "notes")
	os.MkdirAll(plain, 0o755)
	os.WriteFile(filepath.Join(plain, "a.md"), []byte("a"), 0o644)
	e.c.RescanRepos()
	v, r := reviewedCard(t, e)
	call := func(name, args string) (string, bool) { return e.c.leadTool(r, name, json.RawMessage(args)) }
	for _, c := range []struct{ name, args, want string }{
		{toolRemoveRepo, `{"repo":"proj"}`, "only repository"},
		{toolAddRepo, `{"repo":"nope"}`, "no repository named"},
		{toolAddRepo, `{"repo":"proj"}`, "already on the card"},
		{toolAddRepo, `{"repo":"notes"}`, "isn't in git"},
		{toolAddRepo, `{"repo":" "}`, "repo is empty"},
		{toolRemoveRepo, `{"repo":"lib"}`, "isn't on the card"},
	} {
		if text, isErr := call(c.name, c.args); !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s %s: %q", c.name, c.args, text)
		}
	}
	if text, isErr := call(toolAddRepo, `{"repo":"lib"}`); isErr {
		t.Fatal(text)
	}
	if text, isErr := call(toolRemoveRepo, `{"repo":"proj"}`); !isErr || !strings.Contains(text, "sessions run in") {
		t.Errorf("removing the session's folder: %q", text)
	}
	e.c.mu.Lock()
	e.c.threads[v.ID].inTurn = true
	e.c.mu.Unlock()
	if text, isErr := call(toolRemoveRepo, `{"repo":"lib"}`); !isErr || !strings.Contains(text, "builder is working") {
		t.Errorf("removing while the builder works: %q", text)
	}
	e.c.mu.Lock()
	e.c.threads[v.ID].inTurn = false
	e.c.mu.Unlock()
	// The turn's one call is still to come.
	if text, isErr := call(toolReport, `{"message":"Done.","need":"review"}`); isErr || !strings.HasPrefix(text, "Queued") {
		t.Fatalf("report after the folder tools: %q", text)
	}
	// They work alongside it, too.
	if text, isErr := call(toolRemoveRepo, `{"repo":"lib"}`); isErr {
		t.Fatalf("remove after report: %q", text)
	}
	e.c.mu.Lock()
	r.leadAction = nil
	e.c.mu.Unlock()
}

// A card that gained a repository is marked done and restored: every worktree comes back where it was,
// and its sessions run where they did.
func TestGrownCardRestores(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	extraRepo(t, e, "lib")
	v, r := reviewedCard(t, e)
	bDir, lDir := where(t, e, v.ID, r)
	if text, isErr := e.c.leadTool(r, toolAddRepo, json.RawMessage(`{"repo":"lib"}`)); isErr {
		t.Fatal(text)
	}
	v, _ = e.c.Thread(v.ID)
	paths := []string{v.Parts[0].Worktree, v.Parts[1].Worktree}
	folder := cardFolder(e, v.Thread)
	if filepath.Dir(paths[1]) != folder {
		t.Fatalf("added at %s, not in the card's folder %s", paths[1], folder)
	}
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s outlived Done: %v", p, err)
		}
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("the card's folder of worktrees outlived Done: %v", err)
	}
	if err := e.c.Restore(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	v, _ = e.c.Thread(v.ID)
	for i, p := range paths {
		if v.Parts[i].Worktree != p {
			t.Fatalf("part %d restored at %s, was %s", i, v.Parts[i].Worktree, p)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if b, l := where(t, e, v.ID, r); b != bDir || l != lDir {
		t.Fatalf("restored: builder in %s, lead in %s; was %s, %s", b, l, bDir, lDir)
	}
}

// cardFolder is where a card's added repositories go: threads/<slug>-<id> under the worktrees, named
// from the title it had when it made it.
func cardFolder(e *env, row store.Thread) string {
	return filepath.Join(e.c.worktreesDir(), "threads", "hello-"+row.ID[:6])
}

// renameCard changes a card's title, as nameTitle does.
func renameCard(t *testing.T, e *env, id, title string) {
	t.Helper()
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	th := e.c.threads[id]
	th.row.Title = title
	if err := e.c.saveLocked(th); err != nil {
		t.Fatal(err)
	}
}

// A card that started with one repository gains two more, its title changing in between: both go in
// the card's own folder, never the one every thread of its first repository shares, and Done leaves
// neither worktrees nor that folder behind.
func TestCardGainsTwoRepos(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	extraRepo(t, e, "lib")
	extraRepo(t, e, "util")
	v, r := reviewedCard(t, e)
	bDir, _ := where(t, e, v.ID, r)
	folder := cardFolder(e, v.Thread)
	add := func(name string) ThreadView {
		t.Helper()
		if text, isErr := e.c.leadTool(r, toolAddRepo, json.RawMessage(`{"repo":"`+name+`"}`)); isErr {
			t.Fatal(text)
		}
		v, _ := e.c.Thread(v.ID)
		if got := v.Parts[len(v.Parts)-1].Worktree; got != filepath.Join(folder, name) {
			t.Fatalf("%s added at %s, want it in %s", name, got, folder)
		}
		if e.c.threadDir(v.Thread) != folder || v.Dir != bDir || e.c.sessionDir(v.Thread) != bDir {
			t.Fatalf("after adding %s: threadDir %s, view dir %s, session in %s", name, e.c.threadDir(v.Thread), v.Dir, e.c.sessionDir(v.Thread))
		}
		return v
	}
	add("lib")
	renameCard(t, e, v.ID, "A new name for the card")
	v = add("util")
	if bp := e.c.openParams(v.Thread); len(bp.AdditionalDirectories) != 2 {
		t.Fatalf("additional directories %v", bp.AdditionalDirectories)
	}
	paths := []string{v.Parts[0].Worktree, v.Parts[1].Worktree, v.Parts[2].Worktree}
	shared := filepath.Dir(paths[0])
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(paths, folder) {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s outlived Done: %v", p, err)
		}
	}
	if v, _ = e.c.Thread(v.ID); e.c.threadDir(v.Thread) != folder {
		t.Fatalf("after Done: threadDir %s, want %s", e.c.threadDir(v.Thread), folder)
	}
	if err := e.c.Restore(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	v, _ = e.c.Thread(v.ID)
	for i, p := range paths {
		if v.Parts[i].Worktree != p {
			t.Fatalf("part %d restored at %s, was %s", i, v.Parts[i].Worktree, p)
		}
	}
	if filepath.Dir(v.Parts[0].Worktree) != shared {
		t.Fatalf("the first repository moved to %s", v.Parts[0].Worktree)
	}
}

// A card whose added repositories are all taken off again loses their folder with the last one, so a
// later title doesn't strand it, and the next one added goes in a folder named from the title now.
func TestCardAddedReposAllRemoved(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	extraRepo(t, e, "lib")
	v, r := reviewedCard(t, e)
	folder := cardFolder(e, v.Thread)
	call := func(name string) {
		t.Helper()
		if text, isErr := e.c.leadTool(r, name, json.RawMessage(`{"repo":"lib"}`)); isErr {
			t.Fatal(text)
		}
	}
	call(toolAddRepo)
	call(toolRemoveRepo)
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("the card's folder outlived its last added repository: %v", err)
	}
	renameCard(t, e, v.ID, "Renamed")
	call(toolAddRepo)
	v, _ = e.c.Thread(v.ID)
	again := filepath.Join(e.c.worktreesDir(), "threads", "renamed-"+v.ID[:6])
	if v.Parts[1].Worktree != filepath.Join(again, "lib") {
		t.Fatalf("added again at %s, want it in %s", v.Parts[1].Worktree, again)
	}
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{folder, again} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s outlived Done: %v", p, err)
		}
	}
}

// A thread across repositories that isn't a card keeps its layout: its session in the folder that
// holds their worktrees, and Restore puts them back there.
func TestMultiRepoThreadLayout(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	extraRepo(t, e, "lib")
	v, err := e.c.CreateWorker(ctx, WorkerSpec{Repos: []string{"proj", "lib"}, Title: "Both", Prompt: "write proj/a.txt hi"})
	if err != nil {
		t.Fatal(err)
	}
	v = waitStatus(t, e.c, v.ID, StatusIdle)
	dir := e.c.threadDir(v.Thread)
	check := func(when string) {
		t.Helper()
		if e.c.sessionDir(v.Thread) != dir || v.Dir != dir || len(e.c.openParams(v.Thread).AdditionalDirectories) != 0 {
			t.Fatalf("%s: session in %s, view dir %s, want %s", when, e.c.sessionDir(v.Thread), v.Dir, dir)
		}
		for i, name := range []string{"proj", "lib"} {
			if v.Parts[i].Worktree != filepath.Join(dir, name) || v.Parts[i].Home != "" {
				t.Fatalf("%s: part %+v", when, v.Parts[i].Part)
			}
		}
	}
	check("made")
	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Restore(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	v, _ = e.c.Thread(v.ID)
	check("restored")
}

// The reviewer is shown the commands the builder ran after its last edit since it was last briefed,
// with how they ended, and nothing that ran before that edit.
func TestBuilderRuns(t *testing.T) {
	bash := func(id, cmd, result string, isErr, done bool) *store.Item {
		in, _ := json.Marshal(map[string]any{"command": cmd})
		return item(ItemTool, ToolData{ID: id, Name: "Bash", Input: in, Result: result, IsError: isErr, Done: done})
	}
	edit := item(ItemTool, ToolData{Name: "Edit", Input: json.RawMessage(`{"file_path":"/w/a.go"}`), Done: true})
	items := []*store.Item{
		item(ItemUser, UserData{Text: "an earlier brief"}),
		bash("1", "go test ./old", "ok old", false, true),
		item(ItemUser, UserData{Text: "the latest brief"}),
		bash("2", "go test ./before-edit", "ok before", false, true),
		edit,
		bash("3", "go build ./...", "", false, true),
		bash("4", "go test ./internal/x", "FAIL x", true, true),
		bash("5", "go test ./internal/y", "Command running in background", false, true),
		item(ItemTask, TaskData{ToolUseID: "5", Status: "completed", Background: true}),
	}
	got := builderRuns(items)
	for _, want := range []string{"$ go build ./...", "$ go test ./internal/x\n(failed) FAIL x", "$ go test ./internal/y\n(it ran in the background and completed"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"./old", "before-edit"} {
		if strings.Contains(got, not) {
			t.Errorf("%q is listed:\n%s", not, got)
		}
	}
	if got := builderRuns(items[:5]); got != "" {
		t.Errorf("runs before the last edit are listed: %q", got)
	}
}
