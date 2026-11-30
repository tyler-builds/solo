//go:build !js

package core

// A card's folders after it started. Its leads add a repository the task turns out to need (add_repo)
// or take off one it doesn't (remove_repo); the builder works in the added ones on the card's branch,
// and hears of the change with its next instructions (CardState.Folders, toBuilder).
//
// Claude keys a session by its folder, so the card's sessions never move: the folder they run in
// (CardState.Dir) and each part's worktree (Part.Home) are fixed when the card's worktrees are first
// made (pinLayoutLocked). A card that started with one repository keeps it where it was, and the
// repositories added to it go in its threadDir, outside the session's folder (outsideDirs).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
	"github.com/tyler-builds/solo/internal/git"
	"github.com/tyler-builds/solo/internal/store"
)

// The card tools that change a card's folders. Unlike the others, they take effect at once and don't
// end the lead's turn.
const (
	toolAddRepo    = "add_repo"
	toolRemoveRepo = "remove_repo"
)

// folderTools are the card tools that change a card's folders.
func folderTools() []agent.ToolSpec {
	repo := func(desc string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"repo"},
			"properties": map[string]any{"repo": map[string]any{"type": "string", "description": desc}}})
		return b
	}
	return []agent.ToolSpec{
		{Name: toolAddRepo,
			Description: "Add a repository to this card when the task needs one it doesn't have. Before the builder's first brief, it only joins the card's list: its worktree is made, with the others', when you call brief_builder. After that, Solo makes a git worktree of it at once, on the card's branch, from the latest commit of its default branch, and tells you its path; the builder hears of it with its next instructions. Either way, say in the builder's instructions what to do there. It takes effect at once and doesn't end your turn.",
			InputSchema: repo("The repository's folder name or path, as Solo knows it.")},
		{Name: toolRemoveRepo,
			Description: "Take a repository off this card when the task doesn't need it. Before the builder's first brief, it only leaves the card's list, and any of them can, Solo's guess too, as long as one stays: add the right one first. After that, Solo removes its worktree; its branch goes too, unless it has commits, which keeps it, and the folder the card's sessions run in, a repository with an open pull request and the card's only repository stay, and nothing is removed while the builder works. It takes effect at once and doesn't end your turn.",
			InputSchema: repo("The repository's folder name or path, one of the card's.")},
	}
}

// folderTool serves a lead's add_repo or remove_repo at once: unlike the other card tools, it isn't
// queued for the end of the turn, and doesn't count as the turn's call.
func (c *Core) folderTool(t *thread, name string, args json.RawMessage) (string, bool) {
	var in struct {
		Repo string `json:"repo"`
	}
	if json.Unmarshal(args, &in) != nil {
		return "The arguments aren't valid JSON.", true
	}
	if in.Repo = strings.TrimSpace(in.Repo); in.Repo == "" {
		return "repo is empty: name a repository by its folder name or path.", true
	}
	c.mu.Lock()
	id := ""
	if b, _, cs := c.cardOfLocked(t.row.ID); b != nil && cs != nil && t.row.Kind == store.KindLead {
		id = b.row.ID
	}
	c.mu.Unlock()
	if id == "" {
		return "This card is gone.", true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var text string
	var err error
	if name == toolAddRepo {
		text, err = c.addCardPart(ctx, id, in.Repo)
		if err != nil {
			return "Not added: " + err.Error(), true
		}
	} else {
		text, err = c.removeCardPart(ctx, id, in.Repo)
		if err != nil {
			return "Not removed: " + err.Error(), true
		}
	}
	return text + " This doesn't end your turn.", false
}

// cardFolderCheckLocked says why a card's folders can't change now, or nil. Call with c.mu held.
func cardFolderCheckLocked(b *thread) error {
	if b == nil || b.card() == nil {
		return fmt.Errorf("this card is gone")
	}
	if b.cardOver || Finished(b.row.Status) || !b.row.DoneAt.IsZero() {
		return fmt.Errorf("this card's work is over (landed, marked done or discarded), so its folders stay as they are")
	}
	if b.inPlace() {
		return fmt.Errorf("this card works directly in %s, not in a git worktree, so it can't take other folders; a task across folders needs a card of its own, which the user adds", b.parts[0].Repo)
	}
	return nil
}

// knownRepos lists the repositories Solo knows, for a lead that named one it doesn't.
func (c *Core) knownRepos() string {
	repos := c.RepoPaths()
	if len(repos) == 0 {
		return "none"
	}
	return strings.Join(repos, ", ")
}

// addCardPart adds a repository to a card (by its builder): a worktree of it on the card's branch, from
// the latest commit of its default branch. It returns what the lead is told.
func (c *Core) addCardPart(ctx context.Context, builderID, name string) (string, error) {
	repo, err := c.ResolveRepo(name)
	if err != nil {
		if dir, ok := c.ResolvePlain(name); ok {
			return "", fmt.Errorf("%w. Ask the user (report with need \"input\") if the task can't do without it", aloneErr(dir))
		}
		return "", fmt.Errorf("%w. The repositories Solo knows: %s", err, c.knownRepos())
	}
	if !git.HasCommits(ctx, repo) {
		return "", fmt.Errorf("%w. Ask the user (report with need \"input\") if the task can't do without it", aloneErr(repo))
	}

	c.mu.Lock()
	b := c.threads[builderID]
	if err := cardFolderCheckLocked(b); err != nil {
		c.mu.Unlock()
		return "", err
	}
	for _, p := range b.parts {
		if p.Repo == repo {
			c.mu.Unlock()
			if p.Worktree == "" {
				return "", fmt.Errorf("%s is already on the card", repo)
			}
			return "", fmt.Errorf("%s is already on the card, at %s", repo, p.Worktree)
		}
	}
	if cs := b.card(); cs.Deferred {
		// Nothing is made before the first brief: the list changes, and makeWorktrees makes them all.
		b.parts = append(b.parts, &part{Part: Part{Repo: repo}, changed: -1})
		return c.deferredChangeLocked(b, fmt.Sprintf("Added %s to the card. Its worktree is made, with the others', when you brief the builder.", repo))
	}
	if b.parts[0].Worktree == "" {
		// Its worktrees aren't made yet: startWorker makes this one with the others. Once it has begun
		// to, it has the list it makes them from.
		if b.row.Status != StatusQueued {
			c.mu.Unlock()
			return "", fmt.Errorf("the card is still starting; try again in a moment")
		}
		b.parts = append(b.parts, &part{Part: Part{Repo: repo, Branch: b.parts[0].Branch}, changed: -1})
		err := c.saveLocked(b)
		v := c.viewLocked(b)
		c.mu.Unlock()
		if err != nil {
			return "", err
		}
		c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
		return fmt.Sprintf("Added %s to the card; its worktree is made when the card starts.", repo), nil
	}
	c.pinLayoutLocked(b) // before the count of its parts changes what the layout would be
	if err := c.saveLocked(b); err != nil {
		c.mu.Unlock()
		return "", err
	}
	branch := b.parts[0].Branch
	path := c.addedPartPath(b.row, b.repos(), repo)
	kept := slices.Contains(b.card().Kept, repo)
	c.mu.Unlock()

	base, err := git.LatestBase(ctx, repo, "")
	if err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Base(repo), err)
	}
	if base.FetchErr != nil {
		c.addNotice(builderID, "warning", fmt.Sprintf("Couldn't fetch %s of %s from origin, so it starts from the last copy fetched.", base.Branch, filepath.Base(repo)))
	}
	var wt git.Worktree
	if _, err := git.Run(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch); err == nil {
		if !kept {
			return "", fmt.Errorf("%s already has a branch named %s that isn't this card's, so the card's work can't go there; ask the user (report with need \"input\") what to do", repo, branch)
		}
		// remove_repo kept the branch for its commits: the card picks it up again.
		if wt, err = git.RestoreWorktree(ctx, repo, path, branch, base.Ref); err != nil {
			return "", fmt.Errorf("making %s's worktree: %w", filepath.Base(repo), err)
		}
		if wt.BaseCommit, err = git.Run(ctx, repo, "merge-base", base.Ref, branch); err != nil {
			wt.BaseCommit = ""
		}
	} else if wt, err = git.AddWorktree(ctx, repo, path, branch, base.Ref); err != nil {
		return "", fmt.Errorf("making %s's worktree: %w", filepath.Base(repo), err)
	}

	c.mu.Lock()
	b = c.threads[builderID]
	err = cardFolderCheckLocked(b)
	if err == nil && slices.ContainsFunc(b.parts, func(p *part) bool { return p.Repo == repo }) {
		err = fmt.Errorf("%s is already on the card", repo)
	}
	if err != nil { // it changed meanwhile: what was made goes again
		c.mu.Unlock()
		_ = git.RemoveWorktree(ctx, repo, wt.Path, branch, !kept)
		return "", err
	}
	b.parts = append(b.parts, &part{Part: Part{Repo: repo, Worktree: wt.Path, Branch: branch, BaseBranch: base.Branch,
		BaseCommit: wt.BaseCommit, Home: wt.Path}, changed: -1})
	cs := b.card()
	cs.Kept = slices.DeleteFunc(cs.Kept, func(r string) bool { return r == repo })
	from := fmt.Sprintf("created from %s (commit %s)", base.Ref, shortCommit(wt.BaseCommit))
	if kept {
		from = fmt.Sprintf("the card's branch kept from before, with its commits (it started from %s)", shortCommit(wt.BaseCommit))
	}
	cs.Folders += fmt.Sprintf("- Added %s: its worktree is %s, on branch %s, %s.\n", repo, wt.Path, branch, from)
	c.setCardLocked(b, *cs)
	v := c.viewLocked(b)
	c.mu.Unlock()
	c.addNotice(builderID, "info", fmt.Sprintf("Working on branch %s from %s in %s too.", branch, base.Ref, filepath.Base(repo)))
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	go c.countChanges(builderID)
	return fmt.Sprintf("Added %s to the card. Its worktree is %s, on branch %s, %s. The builder hears of it with its next instructions: say in them what to do there.",
		repo, wt.Path, branch, from), nil
}

// removeCardPart takes a repository off a card (by its builder): its worktree goes, and its branch
// unless it has commits. It returns what the lead is told.
func (c *Core) removeCardPart(ctx context.Context, builderID, name string) (string, error) {
	c.mu.Lock()
	b := c.threads[builderID]
	if err := cardFolderCheckLocked(b); err != nil {
		c.mu.Unlock()
		return "", err
	}
	p := b.part(name)
	if p == nil {
		repos := strings.Join(b.repos(), ", ")
		c.mu.Unlock()
		return "", fmt.Errorf("%s isn't on the card; its repositories are %s", name, repos)
	}
	if len(b.parts) == 1 {
		c.mu.Unlock()
		return "", fmt.Errorf("%s is the card's only repository, so it stays; add the one the task needs with add_repo first", p.Repo)
	}
	if cs := b.card(); cs.Deferred {
		// Nothing was made for it: it only leaves the list.
		b.parts = slices.DeleteFunc(b.parts, func(x *part) bool { return x == p })
		return c.deferredChangeLocked(b, fmt.Sprintf("Removed %s from the card; nothing was made for it.", p.Repo))
	}
	c.pinLayoutLocked(b) // before the count of its parts changes what the layout would be
	dir := c.sessionDir(b.row)
	if p.Worktree != "" && (p.Worktree == dir || p.Home == dir) {
		c.mu.Unlock()
		return "", fmt.Errorf("%s's worktree is the folder the card's sessions run in, so it stays; tell the builder to leave it alone instead", p.Repo)
	}
	if p.prOpen() {
		c.mu.Unlock()
		return "", fmt.Errorf("%s has an open pull request (%s), so it stays until that is merged or closed", p.Repo, p.PR.URL)
	}
	if b.inTurn {
		c.mu.Unlock()
		return "", fmt.Errorf("the builder is working, perhaps in %s; remove it once the builder has finished", p.Repo)
	}
	// Off the card at once, so nothing else (a count of its changes, a merge) reaches for it.
	gone := p.Part
	b.parts = slices.DeleteFunc(b.parts, func(x *part) bool { return x == p })
	title := b.row.Title
	err := c.saveLocked(b)
	c.mu.Unlock()
	if err != nil {
		return "", err
	}

	// Edits it didn't commit are committed, so taking its worktree away loses nothing; the branch stays
	// when it has commits of its own.
	keep := false
	if gone.Worktree != "" {
		if _, err := os.Stat(gone.Worktree); err == nil {
			if _, err := git.CommitAll(ctx, gone.Worktree, uncommittedPrefix+title); err != nil {
				c.log.Warn("card: keeping a removed repository's work", "repo", gone.Repo, "err", err)
				keep = true
			}
		}
	}
	if _, err := git.Run(ctx, gone.Repo, "rev-parse", "--verify", "-q", "refs/heads/"+gone.Branch); err == nil && !keep {
		n, err := git.Run(ctx, gone.Repo, "rev-list", "--count", gone.BaseCommit+".."+gone.Branch)
		keep = gone.BaseCommit == "" || err != nil || n != "0"
	}
	rmErr := git.RemoveWorktree(ctx, gone.Repo, gone.Worktree, gone.Branch, !keep)
	if rmErr != nil {
		c.log.Warn("card: removing a repository's worktree", "repo", gone.Repo, "err", rmErr)
	} else if d, ok := threadsFolder(filepath.Join(c.worktreesDir(), "threads"), gone.Worktree); ok && d != dir {
		// The card's folder of added worktrees goes when the last of them does (os.Remove keeps it while
		// it holds any), so threadDir falls back to the title, and nothing is left behind if it changed.
		_ = os.Remove(d)
	}

	what := fmt.Sprintf("its worktree %s is gone", gone.Worktree)
	if gone.Worktree == "" {
		what = "it had no worktree yet"
	} else if rmErr != nil {
		what = fmt.Sprintf("Solo couldn't remove its worktree %s (%v), so leave it alone", gone.Worktree, rmErr)
	}
	if keep {
		what += fmt.Sprintf("; its branch %s has commits, so it is kept, and add_repo puts it back on the card", gone.Branch)
	}
	c.mu.Lock()
	b = c.threads[builderID]
	var v ThreadView
	if b != nil {
		if cs := b.card(); cs != nil {
			if keep && !slices.Contains(cs.Kept, gone.Repo) {
				cs.Kept = append(cs.Kept, gone.Repo)
			}
			cs.Folders += fmt.Sprintf("- Removed %s: %s. Don't work in it.\n", gone.Repo, what)
			c.setCardLocked(b, *cs)
		}
		v = c.viewLocked(b)
	}
	c.mu.Unlock()
	notice := fmt.Sprintf("Took %s off the card: %s.", filepath.Base(gone.Repo), what)
	c.addNotice(builderID, "info", notice)
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	go c.countChanges(builderID)
	return fmt.Sprintf("Removed %s from the card: %s. The builder hears of it with its next instructions.", gone.Repo, what), nil
}

// deferredChangeLocked saves a change to the list of a deferred card's repositories, announces it,
// and returns what the lead is told: text, and the list now. Call with c.mu held; it unlocks.
func (c *Core) deferredChangeLocked(b *thread, text string) (string, error) {
	b.row.UpdatedAt = now()
	err := c.saveLocked(b)
	v := c.viewLocked(b)
	repos := strings.Join(b.repos(), ", ")
	c.mu.Unlock()
	if err != nil {
		return "", err
	}
	c.notify(Change{Kind: ChangeThread, ThreadID: b.row.ID, PrevStatus: v.Status, Status: v.Status})
	return fmt.Sprintf("%s The card's repositories now: %s.", text, repos), nil
}

// shortCommit is a commit's first 12 characters, as git shows one.
func shortCommit(c string) string { return c[:min(len(c), 12)] }
