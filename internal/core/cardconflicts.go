//go:build !js

package core

// Merge conflicts on a board card's pull request. Solo's conversation hears nothing about cards, so the
// card handles them itself: its builder is briefed to merge the base branch in and resolve them, Solo
// pushes the commits when its turn ends, and the reviewer checks the merge and updates its review. It
// happens once per conflict (the PRConflicts event): a builder that couldn't resolve them leaves the
// card in Your turn with the reviewer's review, for the user.

import (
	"fmt"
	"path/filepath"
	"strings"
)

// cardConflicts acts on a PRConflicts event on a thread: for a card's builder, it hands the conflicts
// to the builder now when the card waits on the user's review, or else marks them for the next plain
// review (leadDone). Nothing for a plain thread, whose conflicts go to Solo, or with Settings at
// ChecksNotify, where the user handles them.
func (c *Core) cardConflicts(id string) {
	if c.Settings().OnChecksFail == ChecksNotify {
		return
	}
	c.mu.Lock()
	b, lead, cs := c.cardOfLocked(id)
	if b == nil || lead == nil || cs == nil || b != c.threads[id] || b.cardOver || cs.Conflicts == CardConflictsResolving {
		c.mu.Unlock()
		return
	}
	if cs.Phase != CardReview || cs.Need != BriefNeedReview || b.inTurn || Active(b.row.Status) {
		// At work, or waiting on the user's answer: the builder can't be sent anything now.
		cs.Conflicts = CardConflictsWaiting
		c.setCardLocked(b, *cs)
		c.mu.Unlock()
		return
	}
	text := c.resolveLocked(b, cs)
	c.mu.Unlock()
	c.sendResolve(id, text)
}

// conflictsAfterReview acts on a review the lead just wrote (r) when the card has conflicts waiting
// (CardConflictsWaiting): a plain review with a pull request that still conflicts hands them to the
// builder at once, keeping the review for after its turn without announcing it (it would show the
// user a card that goes straight back to work). A review that needs the user's answer keeps them
// waiting for the next; once no pull request conflicts, the mark goes. true when the builder was sent.
func (c *Core) conflictsAfterReview(builderID string, r leadReply) bool {
	c.mu.Lock()
	b, _, cs := c.cardOfLocked(builderID)
	if b == nil || cs == nil || cs.Conflicts != CardConflictsWaiting || b.cardOver {
		c.mu.Unlock()
		return false
	}
	if len(conflictingParts(b)) == 0 {
		cs.Conflicts = ""
		c.setCardLocked(b, *cs)
		c.mu.Unlock()
		return false
	}
	if r.need != BriefNeedReview || c.settings.OnChecksFail == ChecksNotify {
		c.mu.Unlock()
		return false
	}
	cs.Need, cs.Review, cs.ReviewAt = r.need, r.body, now()
	text := c.resolveLocked(b, cs)
	c.mu.Unlock()
	c.sendResolve(builderID, text)
	return true
}

// resolveLocked readies a card for its builder's conflicts round, saving it at CardBuilding so nothing
// else starts the builder meanwhile, and returns the builder's instructions. Rounds start over, so the
// reviewer can send it back if the resolution is wrong. Call with c.mu held.
func (c *Core) resolveLocked(b *thread, cs *CardState) string {
	text := resolveBrief(b)
	cs.Phase, cs.Brief, cs.Rounds, cs.Conflicts = CardBuilding, text, 0, CardConflictsResolving
	c.setCardLocked(b, *cs)
	return text
}

// sendResolve tells the user's thread and hands the builder its conflicts round, without waiting on
// it: the event that started it comes from the poller, which mustn't block on a message.
func (c *Core) sendResolve(builderID, text string) {
	if v, ok := c.Thread(builderID); ok {
		c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
	}
	c.addNotice(builderID, "info", "Solo asked the builder to resolve the conflicts.")
	go c.toBuilder(builderID, text, nil)
}

// conflictingParts are a thread's parts whose open pull request conflicts with its base. Call with
// c.mu held.
func conflictingParts(t *thread) []*part {
	var out []*part
	for _, p := range t.parts {
		if p.prOpen() && p.PR.Conflicts {
			out = append(out, p)
		}
	}
	return out
}

// resolveBrief is a builder's instructions for resolving its pull requests' conflicts. Call with c.mu
// held.
func resolveBrief(b *thread) string {
	ps := conflictingParts(b)
	var w strings.Builder
	multi := len(b.parts) > 1
	for _, p := range ps {
		with, merge := ConflictsBase(p.BaseBranch, p.PR)
		noun := fmt.Sprintf("%s #%d", p.PR.Kind.Noun(), p.PR.Number)
		if multi {
			noun = fmt.Sprintf("%s's %s (your worktree %s)", filepath.Base(p.Repo), noun, p.Worktree)
		}
		fmt.Fprintf(&w, "Your pull request %s conflicts with %s and can't merge. Resolve it: %s.\n", noun, with, ResolveSteps(merge))
	}
	w.WriteString("Don't push or merge the pull request: Solo pushes your commits when your turn ends. " +
		"Then report briefly what conflicted and how you resolved each one.")
	return w.String()
}

// resolvedNote tells the reviewer that the builder's turn was a conflicts round, which nobody asked for,
// so it checks the merge and keeps its review of the user's request. Call with c.mu held.
func resolvedNote(b *thread) string {
	ps := conflictingParts(b)
	if len(ps) == 0 { // read clean already: name the open ones
		for _, p := range b.parts {
			if p.prOpen() {
				ps = append(ps, p)
			}
		}
	}
	var what []string
	for _, p := range ps {
		with, _ := ConflictsBase(p.BaseBranch, p.PR)
		s := fmt.Sprintf("%s #%d", p.PR.Kind.Noun(), p.PR.Number)
		if len(b.parts) > 1 {
			s = filepath.Base(p.Repo) + "'s " + s
		}
		what = append(what, s+" conflicted with "+with)
	}
	if len(what) == 0 {
		what = []string{"its pull request conflicted with its base branch"}
	}
	return fmt.Sprintf("This round was automatic, not the user's: %s, and the builder merged the base in to resolve it. "+
		"Check the merge kept both sides' changes working and that the checks pass. "+
		"Your review updates your last one: the outcome of what the user asked still stands, now with the conflicts resolved; "+
		"don't replace it with a review of the merge alone.\n", strings.Join(what, "; "))
}
