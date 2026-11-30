package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tyler-builds/solo/internal/git"
)

// deferredCard adds a card that names no folder, with proj and db known, and waits for its briefer
// to ask the user (the fake briefer asks about an "unclear" task instead of briefing). It returns the
// card, its briefer, Solo's guess and the other repository.
func deferredCard(t *testing.T, e *env, prompt string) (v ThreadView, briefer *thread, guess, other string) {
	t.Helper()
	db := extraRepo(t, e, "db")
	v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Title: "Fix it", Prompt: prompt, FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.Card == nil || !v.Card.Deferred || len(v.Parts) != 1 {
		t.Fatalf("a card that names no folder isn't deferred: %+v, parts %+v", v.Card, v.Parts)
	}
	v = waitCard(t, e.c, v.ID, reviewed)
	e.c.mu.Lock()
	briefer = e.c.threads[v.Card.Lead]
	e.c.mu.Unlock()
	guess, other = v.Parts[0].Repo, db
	if guess == db {
		other = e.repo
	}
	return v, briefer, guess, other
}

// brieferParams are the session parameters of a card's lead.
func brieferParams(e *env, lead *thread) (cwd string, dirs []string) {
	e.c.mu.Lock()
	row := lead.row
	e.c.mu.Unlock()
	p := e.c.leadParams(row)
	return p.Cwd, p.AdditionalDirectories
}

// branches are a repository's local branches.
func branches(t *testing.T, repo string) string {
	t.Helper()
	out, err := git.Run(context.Background(), repo, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// worktrees counts a repository's worktrees, its checkout included.
func worktrees(t *testing.T, repo string) int {
	t.Helper()
	out, err := git.Run(context.Background(), repo, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(out, "worktree ")
}

// A card that names no folder makes nothing while its briefer plans: no worktree, no branch. The
// briefer runs in a folder of its own, outside every repository, reads all of the user's folders, and
// is told Solo's guess is only a guess.
func TestCardDeferredPlanning(t *testing.T) {
	e := cardEnv(t)
	v, briefer, guess, other := deferredCard(t, e, "unclear change")
	if v.Card.Need != BriefNeedInput || !v.Card.Deferred || v.HasWorktree || v.Dir != "" {
		t.Fatalf("card %+v, worktree %v, dir %q", v.Card, v.HasWorktree, v.Dir)
	}
	for _, p := range v.Parts {
		if p.Worktree != "" || p.Branch != "" {
			t.Fatalf("part %+v", p.Part)
		}
	}
	for _, r := range []string{guess, other} {
		if b := branches(t, r); b != "main" || worktrees(t, r) != 1 {
			t.Fatalf("%s has branches %q and %d worktrees", r, b, worktrees(t, r))
		}
	}
	cwd, dirs := brieferParams(e, briefer)
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		t.Fatalf("the briefer's folder %s: %v", cwd, err)
	}
	if cwd != e.c.threadDir(v.Thread) || within(cwd, guess) || within(cwd, other) {
		t.Fatalf("the briefer runs in %s", cwd)
	}
	if !slices.Contains(dirs, e.root) {
		t.Fatalf("the briefer's additional directories %v lack the settings folder %s", dirs, e.root)
	}
	// The card's title may change after it is made (nameTitle); the briefer's folder doesn't.
	e.c.mu.Lock()
	e.c.threads[v.ID].row.Title = "A better title"
	e.c.mu.Unlock()
	if again, _ := brieferParams(e, briefer); again != cwd {
		t.Fatalf("the briefer moved from %s to %s", cwd, again)
	}
	plan := firstUserText(t, e, briefer.row.ID)
	for _, want := range []string{"Nothing is made for this card yet", "Solo's guess is " + guess + ", and it is only a guess",
		"- " + filepath.Base(guess) + ": " + guess, "- " + filepath.Base(other) + ": " + other, "only read them",
		"add_repo and remove_repo", "Their worktrees are made when you brief the builder", `report with need "input"`} {
		if !strings.Contains(plan, want) {
			t.Errorf("the planning message lacks %q:\n%s", want, plan)
		}
	}
	if !strings.Contains(cardTools(CardBriefer)[3].Description, "Before the builder's first brief") {
		t.Error("add_repo doesn't say what it does before the first brief")
	}
}

// firstUserText is the first message the thread was sent.
func firstUserText(t *testing.T, e *env, id string) string {
	t.Helper()
	items, _ := e.c.Items(context.Background(), id, 0)
	for _, it := range items {
		var d UserData
		if it.Kind == ItemUser && it.Decode(&d) == nil {
			return d.Text
		}
	}
	return ""
}

// The briefer swaps Solo's wrong guess for the right repository, then briefs: only that one gets a
// worktree, on the card's branch, and the builder runs in it. The briefer's folder never moves.
func TestCardDeferredWrongGuess(t *testing.T) {
	e := cardEnv(t)
	ctx := context.Background()
	v, briefer, guess, other := deferredCard(t, e, "unclear change")
	cwd, _ := brieferParams(e, briefer)
	call := func(name, repo string) string {
		t.Helper()
		text, isErr := e.c.leadTool(briefer, name, json.RawMessage(`{"repo":"`+filepath.Base(repo)+`"}`))
		if isErr {
			t.Fatalf("%s %s: %s", name, repo, text)
		}
		return text
	}
	if text, isErr := e.c.leadTool(briefer, toolRemoveRepo, json.RawMessage(`{"repo":"`+filepath.Base(guess)+`"}`)); !isErr ||
		!strings.Contains(text, "only repository") {
		t.Fatalf("removing the only repository: %q", text)
	}
	if text := call(toolAddRepo, other); !strings.Contains(text, "made, with the others', when you brief the builder") {
		t.Fatalf("add_repo told %q", text)
	}
	call(toolRemoveRepo, guess)
	v, _ = e.c.Thread(v.ID)
	if len(v.Parts) != 1 || v.Parts[0].Repo != other || v.HasWorktree || v.Card.Folders != "" {
		t.Fatalf("before the brief: parts %+v, card %+v", v.Parts, v.Card)
	}
	if b := branches(t, other); b != "main" {
		t.Fatalf("add_repo made a branch before the brief: %q", b)
	}

	e.c.leadDone(v.ID, leadReply{kind: "brief", body: "write fix.txt done"}, 0, nil)
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && v.Card.Brief == "write fix.txt done" })
	if v.Card.Deferred || len(v.Parts) != 1 {
		t.Fatalf("after the brief: card %+v, parts %+v", v.Card, v.Parts)
	}
	p := v.Parts[0]
	if p.Worktree != e.c.partWorktreePath(v.Thread, []string{other}, 0) || git.CurrentBranch(ctx, p.Worktree) != p.Branch || p.Branch == "" {
		t.Fatalf("part %+v on %q", p.Part, git.CurrentBranch(ctx, p.Worktree))
	}
	if b := branches(t, guess); b != "main" || worktrees(t, guess) != 1 {
		t.Fatalf("the dropped guess has branches %q and %d worktrees", b, worktrees(t, guess))
	}
	if got := e.c.openParams(v.Thread).Cwd; got != p.Worktree || e.c.sessionDir(v.Thread) != p.Worktree {
		t.Fatalf("the builder runs in %s, not %s", got, p.Worktree)
	}
	if b, err := os.ReadFile(filepath.Join(p.Worktree, "fix.txt")); err != nil || string(b) != "done\n" {
		t.Fatalf("fix.txt %q %v", b, err)
	}
	if brief := firstUserText(t, e, v.ID); brief != "write fix.txt done" {
		t.Fatalf("the builder's brief %q", brief)
	}
	if after, _ := brieferParams(e, briefer); after != cwd {
		t.Fatalf("the briefer moved from %s to %s at the brief", cwd, after)
	}

	if err := e.c.Done(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Restore(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	v, _ = e.c.Thread(v.ID)
	after, _ := brieferParams(e, briefer)
	if after != cwd || v.Parts[0].Worktree != p.Worktree || e.c.sessionDir(v.Thread) != p.Worktree {
		t.Fatalf("restored: briefer in %s (was %s), worktree %s (was %s)", after, cwd, v.Parts[0].Worktree, p.Worktree)
	}
	if _, err := os.Stat(after); err != nil {
		t.Fatalf("the briefer's folder after a restore: %v", err)
	}
}

// Two repositories at the brief get the folder layout of a thread across repositories, and the
// builder is told both worktrees.
func TestCardDeferredTwoRepos(t *testing.T) {
	e := cardEnv(t)
	v, briefer, _, other := deferredCard(t, e, "unclear change")
	if text, isErr := e.c.leadTool(briefer, toolAddRepo, json.RawMessage(`{"repo":"`+filepath.Base(other)+`"}`)); isErr {
		t.Fatal(text)
	}
	e.c.leadDone(v.ID, leadReply{kind: "brief", body: "write fix.txt done"}, 0, nil)
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && v.Card.Brief == "write fix.txt done" })
	dir := e.c.threadDir(v.Thread)
	if len(v.Parts) != 2 || e.c.sessionDir(v.Thread) != dir {
		t.Fatalf("parts %+v, session in %s", v.Parts, e.c.sessionDir(v.Thread))
	}
	instr := workerInstructions(v.Thread, "")
	for _, p := range v.Parts {
		if p.Worktree != filepath.Join(dir, filepath.Base(p.Repo)) || p.Branch != v.Parts[0].Branch {
			t.Fatalf("part %+v", p.Part)
		}
		if !strings.Contains(instr, "- "+p.Worktree+": a worktree of "+p.Repo) {
			t.Fatalf("the builder's instructions lack %s:\n%s", p.Worktree, instr)
		}
	}
}

// A worktree that can't be made at the brief leaves nothing half-made, and the card says why.
func TestCardDeferredWorktreeFails(t *testing.T) {
	e := cardEnv(t)
	v, briefer, guess, other := deferredCard(t, e, "unclear change")
	if text, isErr := e.c.leadTool(briefer, toolAddRepo, json.RawMessage(`{"repo":"`+filepath.Base(other)+`"}`)); isErr {
		t.Fatal(text)
	}
	// The branch the card would take is taken in the repository added last, so the first one's
	// worktree is made and must go again.
	taken := "solo/" + git.Slug(v.Title) + "-" + v.ID[:6]
	if _, err := git.Run(context.Background(), other, "branch", taken); err != nil {
		t.Fatal(err)
	}
	e.c.leadDone(v.ID, leadReply{kind: "brief", body: "write fix.txt done"}, 0, nil)
	v, _ = e.c.Thread(v.ID)
	if v.Card.Phase != CardReview || v.Card.Need != BriefNeedBlocked || !strings.Contains(v.Card.Review, "couldn't make the card's worktrees") ||
		!v.Card.Deferred || v.HasWorktree {
		t.Fatalf("card %+v, worktree %v", v.Card, v.HasWorktree)
	}
	if b := branches(t, guess); b != "main" || worktrees(t, guess) != 1 {
		t.Fatalf("%s kept branches %q and %d worktrees", guess, b, worktrees(t, guess))
	}
	if b := branches(t, other); b != "main\n"+taken || worktrees(t, other) != 1 {
		t.Fatalf("%s has branches %q and %d worktrees", other, b, worktrees(t, other))
	}
	if brief := firstUserText(t, e, v.ID); brief != "" {
		t.Fatalf("the builder was sent %q", brief)
	}
}

// A card that names its folder, or @-mentions it, still gets its worktree before its briefer plans,
// and the briefer runs in it.
func TestCardNamedFolderNotDeferred(t *testing.T) {
	e := cardEnv(t)
	extraRepo(t, e, "db")
	for _, spec := range []WorkerSpec{
		{Repo: "proj", Title: "Named", Prompt: "unclear change", FromUser: true},
		{Title: "Mentioned", Prompt: "unclear change in @db", FromUser: true},
	} {
		v, err := e.c.CreateWorker(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		// The fake briefer asks the user instead of briefing: a worktree now was made before it.
		v = waitCard(t, e.c, v.ID, reviewed)
		if v.Card.Deferred || !v.HasWorktree || v.Card.Need != BriefNeedInput {
			t.Fatalf("%s: card %+v, worktree %v", spec.Title, v.Card, v.HasWorktree)
		}
		e.c.mu.Lock()
		lead := e.c.threads[v.Card.Lead]
		e.c.mu.Unlock()
		if cwd, _ := brieferParams(e, lead); cwd != v.Parts[0].Worktree || lead.card().Dir != "" {
			t.Fatalf("%s: the briefer runs in %s, not the worktree %s", spec.Title, cwd, v.Parts[0].Worktree)
		}
	}
}

// A deferred card reloaded while its briefer waits on the user is briefed and built after the restart.
func TestCardDeferredSurvivesRestart(t *testing.T) {
	e := cardEnv(t)
	v, _, _, _ := deferredCard(t, e, "unclear change")
	e.c.Close()
	e.c = e.open(t)
	e.c.ResumeInterrupted()
	if v2, _ := e.c.Thread(v.ID); v2.Card == nil || !v2.Card.Deferred || v2.HasWorktree || v2.Status != StatusIdle {
		t.Fatalf("reloaded: card %+v, worktree %v, status %s", v2.Card, v2.HasWorktree, v2.Status)
	}
	if err := e.c.Send(context.Background(), v.ID, "write fix.txt done"); err != nil {
		t.Fatal(err)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return reviewed(v) && v.Card.Brief == "write fix.txt done" })
	if v.Card.Deferred || !v.HasWorktree {
		t.Fatalf("card %+v, worktree %v", v.Card, v.HasWorktree)
	}
	if b, err := os.ReadFile(filepath.Join(v.Parts[0].Worktree, "fix.txt")); err != nil || string(b) != "done\n" {
		t.Fatalf("fix.txt %q %v", b, err)
	}
}
