//go:build !js

package core

// Board cards. A card the user adds is a builder (a worker, on the threads' model unless the user named
// one for the card: brief_builder's model and effort) that changes the code in the card's worktree,
// and two leads (KindLead) that never do, each a session of its own on its own model
// (Settings.CardModel):
//
//   - the briefer reads the code and turns the user's words into the builder's brief. It runs once (or
//     until the first build, if it asks the user something first), so its context, often the largest,
//     is never read again.
//   - the reviewer starts fresh at the builder's first finished turn, with the user's ask, the brief and
//     the builder's report, and reviews the diff itself: it sends the builder back to fix things (at
//     most cardMaxRounds times) or writes the user a short review. From then on the user's replies and
//     the builder's questions go to it.
//
// Separate sessions keep each one's prompt cache on one model and effort: a session that switched model
// would write its whole context again at the new model's price.
//
// Go drives the loop: each lead ends its turn with one call to its card tools (brief_builder, send_back,
// answer_builder, report; cardTools). A call is only queued (leadTool), and cardSettled acts on it once
// the lead's turn is over, so the builder never works while a lead is still running things in the same
// worktree; a report shows at once even when the turn leaves background work running, as that work may
// be waiting on the user. Two more card tools, add_repo and remove_repo, change the card's repositories
// at once and don't end the turn (cardfolders.go). The user reads only reviews, and never talks to the builder directly. Solo's own
// conversation hears nothing about cards.
//
// A card in a folder that isn't in git, or has no commits yet, works in the folder itself (Part.InPlace),
// with no branch to diff. Solo snapshots the folder before the builder starts (snapshotInPlace) and again
// at each review, in a repository of its own (git.Snapshots), and the reviewer compares the two.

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
	"github.com/tyler-builds/solo/internal/store"
)

// cardMaxRounds is how many times the lead may send the builder back before the user sees its review.
const cardMaxRounds = 2

// card is the thread's board card, or nil. Call with c.mu held.
func (t *thread) card() *CardState {
	if t.row.Card == "" {
		return nil
	}
	var cs CardState
	if json.Unmarshal([]byte(t.row.Card), &cs) != nil {
		return nil
	}
	return &cs
}

// setCardLocked saves the thread's card. Call with c.mu held.
func (c *Core) setCardLocked(t *thread, cs CardState) {
	raw, _ := json.Marshal(cs)
	t.row.Card = string(raw)
	t.row.UpdatedAt = now()
	if err := c.saveLocked(t); err != nil {
		c.log.Warn("card: save", "thread", t.row.ID, "err", err)
	}
}

// newLeadThreadLocked makes a lead of builder b's card in the role, on the role's model. Register and
// save it after. Call with c.mu held.
func (c *Core) newLeadThreadLocked(b *thread, role string) *thread {
	ts := now()
	model, effort := c.settings.CardModel(role)
	lead := &thread{row: store.Thread{
		ID:        agent.NewUUID(),
		Kind:      store.KindLead,
		SessionID: agent.NewUUID(),
		Title:     b.row.Title,
		RepoPath:  b.row.RepoPath,
		Model:     model,
		Effort:    effort,
		Status:    StatusIdle,
		CreatedAt: ts,
		UpdatedAt: ts,
	}}
	lc, _ := json.Marshal(CardState{Builder: b.row.ID, Role: role})
	lead.row.Card = string(lc)
	return lead
}

// newLeadLocked makes the briefer of a new card whose builder is b, and links the two. Call with c.mu
// held. picked says Solo picked the card's folders from the user's words (routeCard).
//
// deferred: Solo only guessed the card's repositories, so nothing is made until the briefer settles
// them (CardState.Deferred). The briefer then has a folder of its own, the card's threadDir now: kept,
// since the card's title (and with it its threadDir) may change.
func (c *Core) newLeadLocked(b *thread, ask string, files []string, picked, deferred bool) *thread {
	lead := c.newLeadThreadLocked(b, CardBriefer)
	if deferred {
		lc, _ := json.Marshal(CardState{Builder: b.row.ID, Role: CardBriefer, Dir: c.threadDir(b.row)})
		lead.row.Card = string(lc)
	}
	bc, _ := json.Marshal(CardState{Lead: lead.row.ID, Phase: CardPlanning, Ask: ask, AskFiles: files, AskAt: now(), Picked: picked, Deferred: deferred})
	b.row.Card = string(bc)
	return lead
}

// reviewerFor returns the card's reviewer, making it when the card has none yet; made says it is new.
func (c *Core) reviewerFor(builderID string) (id string, made bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.threads[builderID]
	if b == nil {
		return "", false, fmt.Errorf("no card %s", builderID)
	}
	cs := b.card()
	if cs == nil {
		return "", false, fmt.Errorf("no card %s", builderID)
	}
	if r := c.threads[cs.Reviewer]; r != nil {
		return r.row.ID, false, nil
	}
	r := c.newLeadThreadLocked(b, CardReviewer)
	if err := c.saveLocked(r); err != nil {
		return "", false, err
	}
	c.threads[r.row.ID] = r
	c.bySession[r.row.SessionID] = r
	cs.Reviewer = r.row.ID
	c.setCardLocked(b, *cs)
	return r.row.ID, true, nil
}

// leadParams are the session parameters of a card's lead: in its builder's worktree, with tools that
// only read. The briefer of a card whose repositories Solo only guessed runs in a folder of its own
// (CardState.Dir on the lead), from before any worktree is made, and reads every folder of the user's
// repositories.
func (c *Core) leadParams(row store.Thread) agent.OpenParams {
	c.mu.Lock()
	dir := ""
	var cs CardState
	_ = json.Unmarshal([]byte(row.Card), &cs)
	inPlace := false
	var extra []string
	if b := c.threads[cs.Builder]; b != nil {
		dir, inPlace, extra = c.sessionDir(b.row), b.inPlace(), c.outsideDirs(b.row)
		if cs.Dir != "" {
			dir, extra = cs.Dir, slices.Clone(c.settings.Folders)
			for _, p := range b.parts {
				if p.Worktree != "" && !within(p.Worktree, dir) {
					extra = append(extra, p.Worktree)
				}
			}
		}
	}
	s := c.settings
	c.mu.Unlock()
	if cs.Dir != "" {
		// Done removes it, empty, with the card's worktrees; the session finds it again.
		if err := os.MkdirAll(cs.Dir, 0o755); err != nil {
			c.log.Warn("card: making the briefer's folder", "dir", cs.Dir, "err", err)
		}
	}
	instructions := leadInstructions(s, cs.Role)
	if inPlace {
		instructions += inPlaceLeadNote
	}
	return agent.OpenParams{
		SessionID:    row.SessionID,
		Resume:       row.HasTranscript,
		Cwd:          dir,
		Model:        row.Model,
		Effort:       row.Effort,
		Title:        "Lead: " + row.Title,
		SystemAppend: instructions,
		// It runs tests, builds and linters with Bash, as a worker does, but has no tools that edit;
		// its prompt asks it to leave the worktree as it found it.
		PermissionMode: agent.PermissionBypass,
		ToolPolicy:     agent.ToolPolicyAllow,
		Tools:          []string{"Read", "Grep", "Glob", "Bash", "WebFetch", "WebSearch"},
		MCPServerName:  "card",
		MCPTools:       cardTools(cs.Role),
		ClaudePath:     c.claudePath(s),
		// Repositories added to a card that started with one have their worktrees elsewhere.
		AdditionalDirectories: extra,
	}
}

// leadInstructions are a card lead's instructions: its prompt (Settings.CardPrompt). What moves the card
// is in its tools' descriptions (cardTools), so a prompt the user rewrote can't break it.
func leadInstructions(s Settings, role string) string { return s.CardPrompt(role) }

// inPlaceLeadNote follows a lead's prompt on a card that works in the folder itself, which the prompts
// (the user's too) assume is a worktree on a branch.
const inPlaceLeadNote = `

This card works directly in the user's folder, not in a git worktree: there is no branch, the builder doesn't commit, and nothing is merged; its edits change the user's files at once. Where the instructions above speak of the worktree, the branch, its git history or commits, go by this instead. Solo snapshots the folder before the builder starts and again when its work comes to you, and gives you the git commands that compare the two snapshots. Don't run other git commands in the folder: it may not be in git, or have no commits.`

// snapPrefix is where a thread's snapshots are named, in its folder's snapshot repository.
func snapPrefix(threadID string) string { return "refs/solo/" + threadID + "/" }

// snapshotInPlace snapshots the folder an in-place card works in, before its builder starts, and keeps
// it as the part's Snapshot: the card's changes are since then.
func (c *Core) snapshotInPlace(id, folder string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	commit, err := c.snaps.Take(ctx, folder, snapPrefix(id)+"start")
	if err != nil {
		return err
	}
	c.mu.Lock()
	t := c.threads[id]
	if t == nil || !t.inPlace() {
		c.mu.Unlock()
		return nil
	}
	t.parts[0].Snapshot = commit
	err = c.saveLocked(t)
	v := c.viewLocked(t)
	c.mu.Unlock()
	c.notify(Change{Kind: ChangeThread, ThreadID: id, PrevStatus: v.Status, Status: v.Status})
	return err
}

// reviewSnapshot says how the reviewer sees what an in-place card changed: the commands comparing the
// snapshot from before the builder started with one taken now.
func (c *Core) reviewSnapshot(builderID, folder, start string) string {
	if start == "" {
		return fmt.Sprintf("It works directly in %s, with no branch, and there is no snapshot of the folder from before it started: review the files its report names.\n", folder)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	now, err := c.snaps.Take(ctx, folder, snapPrefix(builderID)+"review")
	if err != nil {
		return fmt.Sprintf("It works directly in %s, with no branch, and Solo couldn't snapshot the folder now (%v): review the files its report names.\n", folder, err)
	}
	gd := c.snaps.GitDir(folder)
	return fmt.Sprintf("It works directly in %s, with no branch or commits. Solo snapshotted the folder before the work started and again now, in a git repository of its own. Review the work: git --git-dir='%s' diff --stat %s %s, then git --git-dir='%s' diff %s %s, and the files themselves. The snapshots leave out what the folder's .gitignore ignores; edits the user or their tools made in the folder meanwhile show up too.\n",
		folder, gd, start, now, gd, start, now)
}

// leadReply is what a lead's turn ended with: the action of its card tool call.
type leadReply struct {
	kind, need, body string // kind: brief, fix, answer or review
	// model and effort put the builder on them before it hears body (brief_builder's, checked by
	// CheckModel); empty leaves its own.
	model, effort string
}

// leadFallback is the action of a lead turn that called no card tool: its reply, for the user.
func leadFallback(text string) leadReply {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "Solo ended its turn without a word. Reply to tell it what to do next."
	}
	return leadReply{kind: "review", need: BriefNeedInput, body: text}
}

// The card tools, as the leads see them (mcp__card__<name>).
const (
	toolBrief  = "brief_builder"
	toolFix    = "send_back"
	toolAnswer = "answer_builder"
	toolReport = "report"
)

const toolsRule = " Each turn ends with exactly one call to brief_builder, send_back, answer_builder or report; it takes effect when you end your turn, so end it right after. add_repo and remove_repo take effect at once and don't end your turn: call them first, as the task needs."

// cardTools are the tools a lead in the role gets.
func cardTools(role string) []agent.ToolSpec {
	text := func(name, desc string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"type": "object", "required": []string{name},
			"properties": map[string]any{name: map[string]any{"type": "string", "description": desc}}})
		return b
	}
	briefSchema, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"instructions"},
		"properties": map[string]any{
			"instructions": map[string]any{"type": "string", "description": "The builder's instructions, complete on their own."},
			"model": map[string]any{"type": "string", "description": "Only when the user asked for this card's work to run on a model: " +
				strings.Join(ModelAliases, ", ") + ", or a model ID. Otherwise leave it out: the builder keeps its model."},
			"effort": map[string]any{"type": "string", "enum": EffortLevels, "description": "Only when the user asked for an effort level for this card's work."},
		}})
	brief := agent.ToolSpec{Name: toolBrief,
		Description: "Give the builder its instructions: what to change and why, where (files, functions), the conventions to follow, how to verify it, and what done means. The builder sees only this, never the user's words. " +
			"When the user asks for the work itself on a model or effort (\"do this on Fable\", \"sonnet, low effort\", \"max effort on this\"), set model and/or effort: the builder runs on them. " +
			"When they ask for a subagent on one (\"use a Fable high subagent for the tests\"), don't set them; tell the builder to run that part in a subagent (its Agent tool) with that model and effort. If it's unclear which they mean, it's the builder. " +
			"Once the builder has worked, a new model rereads its whole context at that model's price: change it then only because the user just asked." + toolsRule,
		InputSchema: briefSchema}
	answer := agent.ToolSpec{Name: toolAnswer,
		Description: "Answer the question the builder is waiting on." + toolsRule,
		InputSchema: text("answer", "The answer, as the builder should read it.")}
	reportSchema, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"message", "need"},
		"properties": map[string]any{
			"message": map[string]any{"type": "string", "description": "What the user reads."},
			"need": map[string]any{"type": "string", "enum": []string{BriefNeedReview, BriefNeedInput, BriefNeedBlocked},
				"description": "review: the work is done for the user to look at. input: you need the user's answer or decision first. blocked: it can't be done (missing access, a failing step the builder couldn't fix)."},
		}})
	report := agent.ToolSpec{Name: toolReport,
		Description: "Your message to the user: the only thing they read of this card. It shows when you end your turn, even with commands still running in the background: when the user must do something first (approve a login, say), report it rather than wait for it." + toolsRule,
		InputSchema: reportSchema}
	if role == CardReviewer {
		fix := agent.ToolSpec{Name: toolFix,
			Description: fmt.Sprintf("Send the builder back to fix its work before the user sees it: what is wrong and what to do, as instructions it can act on, again naming any subagent model and effort the user asked for that part of the work. At most %d times since the user last spoke; after that, report instead.", cardMaxRounds) + toolsRule,
			InputSchema: text("what_to_fix", "What is wrong and what to do about it.")}
		return append([]agent.ToolSpec{fix, report, brief, answer}, folderTools()...)
	}
	return append([]agent.ToolSpec{brief, report, answer}, folderTools()...)
}

// leadTool takes a lead's call to a card tool: it checks it and queues its action for the end of the
// turn (cardSettled). add_repo and remove_repo act at once instead (folderTool), outside c.mu, and
// don't count as the turn's call.
func (c *Core) leadTool(t *thread, name string, args json.RawMessage) (string, bool) {
	if name == toolAddRepo || name == toolRemoveRepo {
		return c.folderTool(t, name, args)
	}
	var in struct {
		Instructions string `json:"instructions"`
		WhatToFix    string `json:"what_to_fix"`
		Answer       string `json:"answer"`
		Message      string `json:"message"`
		Need         string `json:"need"`
		Model        string `json:"model"`
		Effort       string `json:"effort"`
	}
	if json.Unmarshal(args, &in) != nil {
		return "The arguments aren't valid JSON.", true
	}
	if name == toolBrief {
		var err error
		if in.Model, in.Effort, err = CheckModel(in.Model, in.Effort); err != nil {
			return err.Error() + ". Nothing was queued: call brief_builder again.", true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lc := t.card()
	b, _, cs := c.cardOfLocked(t.row.ID)
	if lc == nil || b == nil || cs == nil {
		return "This card is gone.", true
	}
	if t.leadAction != nil {
		return "You already called a card tool this turn; it takes effect when you end your turn. End it now.", true
	}
	var r leadReply
	queued := "Queued: the builder gets this when you end your turn. End your turn now."
	if len(t.bg) > 0 {
		queued = "Queued: the builder gets this when you end your turn and the work you run in the background is done. End your turn now."
	}
	// Sending the builder back from a review is a round of fixes whichever tool does it, so brief_builder
	// can't get round cardMaxRounds.
	if name == toolBrief && cs.Phase == CardReviewing {
		name, in.WhatToFix = toolFix, in.Instructions
	}
	switch name {
	case toolBrief:
		r = leadReply{kind: "brief", body: in.Instructions, model: in.Model, effort: in.Effort}
	case toolFix:
		if lc.Role != CardReviewer {
			return "Only the reviewer sends the builder back.", true
		}
		if cs.Rounds >= cardMaxRounds {
			return fmt.Sprintf("You have sent it back %d times since the user last spoke. Call report instead, saying what is still open.", cs.Rounds), true
		}
		// From brief_builder, with the model the user asked for (send_back has none).
		r = leadReply{kind: "fix", body: in.WhatToFix, model: in.Model, effort: in.Effort}
	case toolAnswer:
		waiting := false
		for _, qs := range b.askQs {
			waiting = waiting || SecretOf(qs) == nil
		}
		if !waiting {
			return "The builder isn't waiting on a question. Use brief_builder to give it new instructions.", true
		}
		r = leadReply{kind: "answer", body: in.Answer}
	case toolReport:
		switch in.Need {
		case BriefNeedReview, BriefNeedInput, BriefNeedBlocked:
		default:
			return `need is "review", "input" or "blocked".`, true
		}
		r = leadReply{kind: "review", need: in.Need, body: in.Message}
		queued = "Queued: the user sees this when you end your turn. End your turn now."
	default:
		return "No such tool.", true
	}
	if r.body = strings.TrimSpace(r.body); r.body == "" {
		return "That's empty.", true
	}
	t.leadAction = &r
	return queued, false
}

// cardOf returns the card a thread is on, with its builder and lead. Call with c.mu held.
func (c *Core) cardOfLocked(id string) (builder, lead *thread, cs *CardState) {
	t := c.threads[id]
	if t == nil {
		return nil, nil, nil
	}
	tc := t.card()
	if tc == nil {
		return nil, nil, nil
	}
	if t.row.Kind == store.KindLead {
		b := c.threads[tc.Builder]
		if b == nil {
			return nil, nil, nil
		}
		return b, t, b.card()
	}
	return t, activeLeadLocked(c, tc), tc
}

// activeLeadLocked is the lead that takes a card's replies and questions: its reviewer once it has one,
// else its briefer. Call with c.mu held.
func activeLeadLocked(c *Core, cs *CardState) *thread {
	if r := c.threads[cs.Reviewer]; r != nil {
		return r
	}
	return c.threads[cs.Lead]
}

// updateCard changes a card (by its builder) and announces it. ready says the lead wrote a review.
func (c *Core) updateCard(builderID string, f func(*CardState)) {
	c.mu.Lock()
	b := c.threads[builderID]
	if b == nil {
		c.mu.Unlock()
		return
	}
	cs := b.card()
	if cs == nil {
		c.mu.Unlock()
		return
	}
	before, beforeAt := cs.Phase, cs.ReviewAt
	f(cs)
	c.setCardLocked(b, *cs)
	v := c.viewLocked(b)
	c.mu.Unlock()
	// A review that replaces the one the user sees (its lead reported again) is news too.
	c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status,
		CardReady: cs.Phase == CardReview && (before != CardReview || !cs.ReviewAt.Equal(beforeAt))})
}

// cardFail ends a card's work with a review that says what went wrong.
func (c *Core) cardFail(builderID, why string) {
	c.log.Warn("card", "thread", builderID, "err", why)
	c.updateCard(builderID, func(cs *CardState) {
		cs.Phase = CardReview
		cs.setReview(BriefNeedBlocked, "⚠ "+why)
	})
}

// closeBriefer ends the card's briefer's session, which nothing reaches once the card has a reviewer
// (activeLeadLocked).
func (c *Core) closeBriefer(builderID string) {
	c.mu.Lock()
	var id string
	if b := c.threads[builderID]; b != nil {
		if cs := b.card(); cs != nil {
			id = cs.Lead
		}
	}
	c.mu.Unlock()
	if id != "" {
		c.closeSession(context.Background(), id)
	}
}

// closeLeads marks a card's work over (landed, done or discarded) and ends its leads' sessions,
// stopping any turn they are in. Call it before closing the builder's session, so neither the
// builder's cut-off turn nor a lead's starts a review in a worktree about to go. A thread that isn't a
// card's builder has no leads.
func (c *Core) closeLeads(ctx context.Context, builderID string) {
	c.mu.Lock()
	var ids []string
	if b := c.threads[builderID]; b != nil && b.row.Kind != store.KindLead {
		if cs := b.card(); cs != nil {
			b.cardOver = true
			ids = []string{cs.Lead, cs.Reviewer}
		}
	}
	c.mu.Unlock()
	for _, id := range ids {
		if id != "" {
			c.closeSession(ctx, id)
		}
	}
}

// toLead sends the card's active lead (its reviewer once it has one, else its briefer) a message from
// Solo.
func (c *Core) toLead(builderID, phase, text string, files []string) {
	c.mu.Lock()
	_, lead, _ := c.cardOfLocked(builderID)
	c.mu.Unlock()
	if lead == nil {
		c.cardFail(builderID, "This card lost its lead.")
		return
	}
	c.toLeadID(builderID, lead.row.ID, phase, text, files)
}

// toLeadID sends one of the card's leads a message from Solo.
func (c *Core) toLeadID(builderID, leadID, phase, text string, files []string) {
	c.updateCard(builderID, func(cs *CardState) { cs.Phase, cs.Waiting = phase, false })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := c.send(ctx, leadID, text, files, true, FromSolo, ""); err != nil {
		c.cardFail(builderID, "Solo couldn't reach the card's lead: "+err.Error())
	}
}

// toBuilder sends the card's builder a message from its lead, after what add_repo and remove_repo
// changed since it was last told (CardState.Folders).
func (c *Core) toBuilder(builderID, text string, files []string) {
	var folders string
	c.updateCard(builderID, func(cs *CardState) {
		cs.Phase, cs.Brief = CardBuilding, text
		folders, cs.Folders = cs.Folders, ""
	})
	if folders != "" {
		text = foldersNote + folders + "\n" + text
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := c.send(ctx, builderID, text, files, false, FromSolo, ""); err != nil {
		c.cardFail(builderID, "Solo couldn't hand the work to the builder: "+err.Error())
	}
}

// foldersNote heads what changed in a card's folders, in the builder's next brief or fix (toBuilder).
const foldersNote = "The repositories you work in changed since your last instructions:\n"

// cardPlan starts a new card: its worktree is ready (or, deferred, its repositories are only Solo's
// guess), and the lead briefs the builder.
func (c *Core) cardPlan(builderID string) {
	c.mu.Lock()
	b, _, cs := c.cardOfLocked(builderID)
	if b == nil || cs == nil {
		c.mu.Unlock()
		return
	}
	ask, files := cs.Ask, cs.AskFiles
	var where string
	tail := "Read what you need, then call brief_builder, or report with need \"input\" to ask the user first. " +
		"If the task needs a repository the card doesn't have, or not one it has, add_repo and remove_repo change the card's repositories, now or later."
	switch {
	case cs.Deferred:
		where, tail = c.deferredNote(b), ""
	case cs.Picked:
		where = c.pickedNote(b)
	}
	c.mu.Unlock()
	c.toLead(builderID, CardPlanning, strings.TrimSpace("New card from the user:\n\n"+ask+"\n\n"+where+tail), files)
}

// deferredNote tells the briefer of a card whose repositories Solo only guessed (CardState.Deferred)
// that nothing is made yet, which repositories it can choose from, and how to settle them before the
// builder starts. Call with c.mu held.
func (c *Core) deferredNote(b *thread) string {
	guess := b.repos()
	var w strings.Builder
	fmt.Fprintf(&w, "The user didn't say where. Nothing is made for this card yet: Solo's guess is %s, and it is only a guess.\n\n", strings.Join(guess, " and "))
	w.WriteString("The repositories Solo knows:\n")
	for _, r := range c.repos {
		mark := ""
		if slices.Contains(guess, r) {
			mark = " (on the card now)"
		}
		fmt.Fprintf(&w, "- %s: %s%s\n", filepath.Base(r), r, mark)
	}
	if len(c.plain) > 0 {
		fmt.Fprintf(&w, "Folders outside git, which a card can't add: %s.\n", strings.Join(c.plain, ", "))
	}
	w.WriteString(`
Find where the change actually belongs before you choose. The symptom the user sees may be in one repository and the cause in another (an app, and the API or database code it calls), so follow it through the code. These are the user's own checkouts: they may be on any branch, with uncommitted work, so only read them; the builder's worktrees start from the latest commit of each one's default branch.

Then set the card to exactly the repositories that need changes, with add_repo and remove_repo, and call brief_builder saying what to do in each. Their worktrees are made when you brief the builder. If you can't tell where the change belongs, or it belongs in a folder outside git, call report with need "input" to ask the user.

`)
	return w.String()
}

// pickedNote tells the briefer of a card whose folders Solo picked from the user's words (routeCard)
// which they are, and what to do when they are wrong: fix them with add_repo and remove_repo. Call
// with c.mu held.
func (c *Core) pickedNote(b *thread) string {
	var mine, others []string
	for _, p := range b.parts {
		mine = append(mine, p.Repo)
	}
	for _, f := range append(slices.Clone(c.repos), c.plain...) {
		if !slices.Contains(mine, f) {
			others = append(others, f)
		}
	}
	note := fmt.Sprintf("The user didn't say where; Solo picked %s from their words.", strings.Join(mine, " and "))
	if len(others) > 0 {
		note += fmt.Sprintf(" The other folders Solo knows: %s. If the task is plainly about one of those instead, or needs one more, fix the card's folders yourself before you brief the builder: add_repo adds a repository, and remove_repo takes off one the task doesn't need (not the one your session runs in, which stays: tell the builder to leave it alone). A folder outside git, or without commits, can't join others: if the task is about one of those, don't brief the builder; call report with need \"input\", saying which folder the user seems to mean, so they can add the card again with @<folder> in it.", strings.Join(others, ", "))
	}
	return note + "\n\n"
}

// cardReply takes the user's reply on a card to its lead.
func (c *Core) cardReply(builderID, text string, attachments []string) error {
	c.mu.Lock()
	b, lead, cs := c.cardOfLocked(builderID)
	if b == nil || lead == nil || cs == nil {
		c.mu.Unlock()
		return fmt.Errorf("no card %s", builderID)
	}
	asking := len(b.askQs) > 0
	building := b.inTurn
	c.mu.Unlock()
	c.updateCard(builderID, func(cs *CardState) {
		cs.Ask, cs.AskFiles, cs.AskAt, cs.Rounds, cs.Reported = text, attachments, now(), 0, nil
	})
	var note string
	switch {
	case asking:
		note = "\n\nThe builder is waiting on the question it asked: answer it with answer_builder."
	case building:
		note = "\n\nThe builder is still working: brief_builder reaches it when you end your turn, and changes what it is doing."
	}
	go c.toLead(builderID, CardReplying, "The user replied:\n\n"+text+note+
		"\n\nCall brief_builder with instructions for the builder, or report if you can answer the user without changing code.", attachments)
	return nil
}

// cardSettled acts on the end of a card thread's turn: the lead's block, or the builder's finished
// work, which goes to the lead for review.
func (c *Core) cardSettled(id string) {
	// A builder's turn that merged the base in moves its base commit, before the reviewer is told
	// where the branch started (the turn's recount does the same, at the same time).
	actx, acancel := context.WithTimeout(context.Background(), 30*time.Second)
	c.advanceBase(actx, id)
	acancel()
	c.mu.Lock()
	t := c.threads[id]
	b, _, cs := c.cardOfLocked(id)
	if t == nil || b == nil || cs == nil || c.closed || b.cardOver {
		c.mu.Unlock()
		return
	}
	status := t.row.Status
	lead := t.row.Kind == store.KindLead
	if Active(status) && !(lead && status == StatusBackground) {
		c.mu.Unlock()
		return // a question, background work of the builder's, or a turn already under way: not done yet
	}
	builderID := b.row.ID
	if lead {
		text, errText, phase, rounds := t.row.Summary, t.row.Error, cs.Phase, cs.Rounds
		// The turn's call, or one an earlier turn left waiting; the newer one wins.
		action := t.leadAction
		if action == nil {
			action = t.leadHeld
		}
		t.leadAction, t.leadHeld = nil, nil
		// A turn in a review or a build isn't Solo's to act on (a restart's carrying on, say), unless it
		// carries on from one Solo acted on while the lead's background work ran.
		carry := t.leadCarry
		ours := carry || (phase != CardReview && phase != CardBuilding)
		if status == StatusBackground {
			if !ours {
				c.mu.Unlock()
				return
			}
			// The turn is over, but work it started still runs. What it tells the user shows now: the
			// work may be waiting on the user. What it hands the builder waits until the work is done
			// and the turn Claude starts to read it ends, so the builder never works while its lead
			// still runs things in the same worktree; that turn may call a tool of its own instead.
			t.leadCarry = true
			if action == nil || action.kind != "review" {
				t.leadHeld = action
				show := phase != CardReview && !cs.Waiting
				if show {
					cs.Waiting = true
					c.setCardLocked(b, *cs)
				}
				v := c.viewLocked(b)
				c.mu.Unlock()
				if show {
					c.notify(Change{Kind: ChangeThread, ThreadID: builderID, PrevStatus: v.Status, Status: v.Status})
				}
				return
			}
			c.mu.Unlock()
			c.showReview(builderID, *action)
			return
		}
		t.leadCarry = false
		if cs.Waiting {
			cs.Waiting = false
			c.setCardLocked(b, *cs)
		}
		var pending *PendingQuestion
		for key, qs := range b.askQs {
			if SecretOf(qs) == nil {
				pending = &PendingQuestion{ToolUseID: key, Questions: qs}
			}
		}
		c.mu.Unlock()
		switch status {
		case StatusFailed:
			c.cardFail(builderID, "Solo couldn't finish: "+firstLine(errText, 200))
			return
		case StatusInterrupted:
			c.updateCard(builderID, func(cs *CardState) {
				cs.Phase = CardReview
				cs.setReview(BriefNeedInput, "Stopped.")
			})
			return
		}
		if !ours {
			return
		}
		if action == nil && carry && phase == CardReview {
			return // it reported while its background work ran, and has nothing new
		}
		r := leadFallback(text)
		if action != nil {
			r = *action
		}
		c.leadDone(builderID, r, rounds, pending)
		return
	}
	// The builder.
	phase := cs.Phase
	report, errText, base := t.row.Summary, t.row.Error, t.row.BaseCommit
	rounds, ask, brief, files := cs.Rounds, cs.Ask, cs.Brief, cs.AskFiles
	var resolved string
	if cs.Conflicts == CardConflictsResolving && cs.Phase == CardBuilding {
		resolved = resolvedNote(b)
		cs.Conflicts = ""
		c.setCardLocked(b, *cs)
	}
	var folder, start string
	if b.inPlace() {
		folder, start = b.parts[0].Repo, b.parts[0].Snapshot
	}
	var ps []Part
	for _, p := range b.parts {
		if p.Worktree != "" && p.BaseCommit != "" {
			ps = append(ps, p.Part)
		}
	}
	c.mu.Unlock()
	if phase != CardBuilding {
		return
	}
	if status == StatusInterrupted {
		c.updateCard(builderID, func(cs *CardState) {
			cs.Phase = CardReview
			cs.setReview(BriefNeedInput, "You stopped the builder before it finished.")
		})
		return
	}
	state := "finished"
	if status == StatusFailed {
		state, report = "failed", errText
	}
	shots := c.reportShots(report)
	if len(shots) > 0 {
		c.updateCard(builderID, func(cs *CardState) { cs.Reported = shots })
	}
	reviewer, made, err := c.reviewerFor(builderID)
	if err != nil {
		c.cardFail(builderID, "Solo couldn't start the review: "+err.Error())
		return
	}
	if made {
		c.closeBriefer(builderID) // the reviewer takes the card's replies and questions from now on
	}
	var b2 strings.Builder
	var attach []string
	if made {
		// A new reviewer knows nothing yet: what was asked, and what the builder was told.
		fmt.Fprintf(&b2, "The user asked:\n\n%s\n\nThe builder was told:\n\n%s\n\n", ask, clipText(strings.TrimSpace(brief), 8000))
		attach = files
	} else if brief != "" {
		fmt.Fprintf(&b2, "The builder was last told:\n\n%s\n\n", clipText(strings.TrimSpace(brief), 4000))
	}
	fmt.Fprintf(&b2, "The builder %s. Its report:\n\n%s\n\n", state, clipText(strings.TrimSpace(report), 6000))
	if items, err := c.db.Items(context.Background(), builderID, 400); err == nil {
		if runs := builderRuns(items); runs != "" {
			fmt.Fprintf(&b2, "The commands the builder ran after its last edit, from its transcript, with the end of their output:\n\n%s\n\nThese ran on the code as it is: don't run them again.\n\n", runs)
		} else {
			b2.WriteString("The builder ran no commands after its last edit.\n\n")
		}
	}
	switch {
	case folder != "":
		b2.WriteString(c.reviewSnapshot(builderID, folder, start))
	case len(ps) > 1:
		b2.WriteString("It works in several repositories, a git worktree of each on its branch. Review the work in each one:\n")
		for _, p := range ps {
			fmt.Fprintf(&b2, "- %s: worktree %s, its branch started from commit %s. git -C '%s' status, git -C '%s' log %s..HEAD, git -C '%s' diff %s.\n",
				filepath.Base(p.Repo), p.Worktree, p.BaseCommit, p.Worktree, p.Worktree, p.BaseCommit, p.Worktree, p.BaseCommit)
		}
	case base != "":
		fmt.Fprintf(&b2, "Its branch started from commit %s. Review the work: git status, git log %s..HEAD, git diff %s.\n", base, base, base)
	}
	b2.WriteString(resolved)
	if len(shots) > 0 {
		fmt.Fprintf(&b2, "The user sees the %d screenshots in its report under your review, so don't repeat them in it.\n", len(shots))
	}
	if rounds < cardMaxRounds {
		b2.WriteString("If something must change before the user sees it, call send_back; otherwise report.")
	} else {
		fmt.Fprintf(&b2, "You have sent it back %d times already: call report now, saying what is still open.", rounds)
	}
	c.toLeadID(builderID, reviewer, CardReviewing, b2.String(), attach)
}

// reportShots are the screenshots a builder's report shows, as embedImages saved them.
func (c *Core) reportShots(report string) []CardShot {
	alt := map[string]string{}
	for _, im := range MarkdownImages(report) {
		p := filepath.Clean(filepath.FromSlash(im.Dest))
		if _, ok := alt[p]; !ok {
			alt[p] = im.Alt
		}
	}
	var out []CardShot
	for _, p := range c.ImagesIn(report) {
		out = append(out, CardShot{Path: p, Alt: alt[p]})
	}
	return out
}

// leadDone acts on a lead's block.
func (c *Core) leadDone(builderID string, r leadReply, rounds int, pending *PendingQuestion) {
	if r.body == "" {
		r = leadReply{kind: "review", need: BriefNeedInput, body: "Solo had nothing to say. Reply to tell it what to do next."}
	}
	switch r.kind {
	case "answer", "brief":
		if err := c.setBuilderModel(builderID, r); err != nil {
			c.cardFail(builderID, "Solo couldn't change the builder's model: "+err.Error())
			return
		}
		if pending != nil {
			answers := map[string]string{}
			for _, q := range pending.Questions {
				answers[q.Question] = r.body
			}
			c.updateCard(builderID, func(cs *CardState) { cs.Phase = CardBuilding })
			if err := c.AnswerFromOrchestrator(builderID, pending.ToolUseID, answers); err != nil {
				c.cardFail(builderID, "Solo couldn't answer the builder: "+err.Error())
			}
			return
		}
		if r.kind == "answer" { // the question is gone (the user answered it): nothing to send
			c.updateCard(builderID, func(cs *CardState) { cs.Phase = CardBuilding })
			return
		}
		c.mu.Lock()
		var files []string
		deferred := false
		if b, _, cs := c.cardOfLocked(builderID); b != nil && cs != nil {
			if cs.Phase == CardPlanning || cs.Phase == CardReplying {
				files = cs.AskFiles // the builder sees what the user attached
			}
			deferred = cs.Deferred
		}
		c.mu.Unlock()
		if deferred {
			// The briefer has settled the card's repositories: their worktrees are made now, before
			// the builder's session opens in them.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			err := c.makeWorktrees(ctx, builderID)
			cancel()
			if err != nil {
				c.cardFail(builderID, "Solo couldn't make the card's worktrees: "+err.Error())
				return
			}
			go c.countChanges(builderID)
		}
		c.toBuilder(builderID, r.body, files)
	case "fix":
		if rounds >= cardMaxRounds {
			c.updateCard(builderID, func(cs *CardState) {
				cs.Phase = CardReview
				cs.setReview(BriefNeedReview, "⚠ Still open after two rounds of fixes:\n"+r.body)
			})
			return
		}
		if err := c.setBuilderModel(builderID, r); err != nil {
			c.cardFail(builderID, "Solo couldn't change the builder's model: "+err.Error())
			return
		}
		c.updateCard(builderID, func(cs *CardState) { cs.Rounds++ })
		c.toBuilder(builderID, r.body, nil)
	default:
		if c.conflictsAfterReview(builderID, r) {
			return
		}
		c.showReview(builderID, r)
	}
}

// showReview shows the user a lead's review.
func (c *Core) showReview(builderID string, r leadReply) {
	c.updateCard(builderID, func(cs *CardState) {
		cs.Phase = CardReview
		cs.setReview(r.need, r.body)
	})
}

// setReview gives the user a new review, with the screenshots the builder reported for it.
func (cs *CardState) setReview(need, text string) {
	cs.Need, cs.Review, cs.ReviewAt, cs.Shots = need, text, now(), cs.Reported
}

// leadTurnStartLocked readies a card's lead for a new turn: a call an earlier turn queued waits as
// leadHeld, so it neither blocks this turn's call nor stands in for it, and the card no longer says
// the lead waits on its background work. Call with c.mu held; notify the changes after.
func (c *Core) leadTurnStartLocked(t *thread) []Change {
	if t.leadAction != nil {
		t.leadHeld, t.leadAction = t.leadAction, nil
	}
	b, _, cs := c.cardOfLocked(t.row.ID)
	if cs == nil || !cs.Waiting {
		return nil
	}
	cs.Waiting = false
	c.setCardLocked(b, *cs)
	v := c.viewLocked(b)
	return []Change{{Kind: ChangeThread, ThreadID: b.row.ID, PrevStatus: v.Status, Status: v.Status}}
}

// setBuilderModel puts the builder on the model and effort a lead's brief named, if any, before the brief
// reaches it. Before its first turn that only changes its row, so its session starts on them; later it
// changes them as SetThreadModel does, the session resuming with its context.
func (c *Core) setBuilderModel(builderID string, r leadReply) error {
	if r.model == "" && r.effort == "" {
		return nil
	}
	effort := r.effort
	c.mu.Lock()
	if b := c.threads[builderID]; b != nil && effort == "" {
		effort = b.row.Effort // a model alone keeps the effort
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return c.SetThreadModel(ctx, builderID, r.model, effort)
}

// cardBuilderAsked hands a question the builder asked to the lead, which answers it if it can.
func (c *Core) cardBuilderAsked(builderID string, qs []agent.Question) {
	c.mu.Lock()
	b, _, cs := c.cardOfLocked(builderID)
	ok := b != nil && cs != nil && cs.Phase == CardBuilding
	c.mu.Unlock()
	if !ok || SecretOf(qs) != nil {
		return // a secret is the user's to give
	}
	var q strings.Builder
	for _, x := range qs {
		fmt.Fprintf(&q, "- %s", x.Question)
		for _, o := range x.Options {
			fmt.Fprintf(&q, "\n  · %s: %s", o.Label, o.Description)
		}
		q.WriteString("\n")
	}
	c.toLead(builderID, CardAnswering, "The builder asks:\n\n"+q.String()+
		"\nAnswer it with answer_builder if the request and the code settle it. If only the user can decide, call report with need \"input\", asking them in plain words.", nil)
}

const (
	builderRunsMax    = 8   // the most of the builder's runs the reviewer is shown
	builderRunCmdMax  = 400 // how much of a run's command it sees
	builderRunTailMax = 600 // how much of the end of a run's output it sees
)

// builderRuns lists the shell commands the builder ran since it was last briefed and after its last
// file edit, with the end of their output, from its transcript: the reviewer reads what the builder's
// tests, builds and linters actually said, so it needn't run them again. "" when there are none.
func builderRuns(items []*store.Item) string {
	start := 0
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == ItemUser {
			start = i + 1
			break
		}
	}
	items = items[start:]
	tasks := map[string]TaskData{} // background runs, by the tool call that started them
	for _, it := range items {
		var d TaskData
		if it.Kind == ItemTask && json.Unmarshal(it.Data, &d) == nil && d.ToolUseID != "" {
			tasks[d.ToolUseID] = d
		}
	}
	var runs []string
	for _, it := range items {
		if it.Kind != ItemTool {
			continue
		}
		var d ToolData
		if json.Unmarshal(it.Data, &d) != nil {
			continue
		}
		switch d.Name {
		case "Edit", "MultiEdit", "Write", "NotebookEdit":
			runs = nil // what ran before this edit says nothing about the code now
			continue
		case "Bash", "PowerShell":
		default:
			continue
		}
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(d.Input, &in)
		cmd := strings.TrimSpace(in.Command)
		if cmd == "" {
			continue
		}
		var out string
		switch task, bg := tasks[d.ID]; {
		case bg && task.Status != "completed":
			out = "(it ran in the background, and " + cmpOr(task.Status, "running") + ")"
		case bg:
			out = "(it ran in the background and completed; its output isn't in the transcript)"
		case !d.Done:
			out = "(it didn't finish)"
		default:
			out = strings.TrimSpace(d.Result)
			if len(out) > builderRunTailMax {
				out = "…" + out[len(out)-builderRunTailMax:]
			}
			if d.IsError {
				out = "(failed) " + out
			}
		}
		runs = append(runs, fmt.Sprintf("$ %s\n%s", clipText(cmd, builderRunCmdMax), out))
	}
	if len(runs) == 0 {
		return ""
	}
	if len(runs) > builderRunsMax {
		runs = runs[len(runs)-builderRunsMax:]
	}
	return strings.Join(runs, "\n\n")
}
