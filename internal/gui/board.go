package gui

// The board: the worker threads as cards in five columns, in place of the rail and Solo's conversation
// (Settings.Board). A card is a thread, and where it stands decides its column, so the agents move the
// cards, not the user:
//
//   - To do: the new-task box, and threads starting (a card added here starts at once, in the folders
//     Solo reads it to be about)
//   - Working: a turn, or its background work, is running
//   - Your turn: it waits on the user: a question, a need for input, a block, a failure, a pull
//     request with merge conflicts, or finished work only the user can land (merge it here, or open a
//     pull request)
//   - Landing: a pull request is open or a merge is under way, until it merges (checks, review,
//     auto-merge, a local merge's conflicts being resolved, or waiting for whoever presses Merge)
//   - Done: merged, discarded, or marked done, lately
//
// What a card says comes from its brief (core.Brief), which a small model writes from the thread's
// activity, never the agent's own words. Clicking a card opens the thread beside the board.

import (
	"context"
	"fmt"
	"image"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/dialog"
	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/input"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
)

// Board columns.
const (
	colTodo    = "todo"
	colWorking = "working"
	colYou     = "you"
	colLanding = "landing"
	colDone    = "done"
)

var boardColumns = []struct{ key, title, empty string }{
	{colTodo, "To do", ""},
	{colWorking, "Working", "Nothing running."},
	{colYou, "Your turn", "Nothing needs you."},
	{colLanding, "Landing", "Nothing on its way in."},
	{colDone, "Done", "Nothing finished lately."},
}

const (
	boardColMin  = 248 // a column's narrowest; narrower windows scroll the board sideways
	boardDoneMax = 30  // the Done column shows at most this many
	// boardScrollGutter keeps the cards clear of a column's scrollbar, which jamb draws over the
	// content: it is as wide as the scrollbar's track.
	boardScrollGutter = 12
)

// boardDoneFor is how long a finished thread stays in the Done column.
var boardDoneFor = 3 * 24 * time.Hour

// boardColumn is the column a worker thread's card is in. busy says a landing action is under way.
func boardColumn(th core.ThreadView, busy bool) string {
	switch {
	case core.Finished(th.Status) || !th.DoneAt.IsZero():
		return colDone
	case th.Status == core.StatusQueued || th.Status == core.StatusStarting:
		return colTodo
	case th.Card.CardWorking():
		return colWorking // its lead or builder is at it: planning, building, reviewing, answering
	case th.Status == core.StatusWaiting:
		return colYou // a question, even mid-turn
	case th.Resolving || busy:
		return colLanding
	case core.Active(th.Status):
		return colWorking
	}
	// On its way in until it merges, whoever presses Merge; unless one of its repositories still has
	// changes only the user can land (a card in several, with a pull request open in only some), or
	// its pull request conflicts with its base, which is the user's or their agent's to resolve.
	if len(cardPRs(th)) > 0 && th.Status != core.StatusFailed && !checksFailing(th) && !asksForUser(th) &&
		!th.CanOpenPR && !th.CanMergeLocal && !prConflicts(th) {
		return colLanding
	}
	return colYou
}

// asksForUser reports whether a thread's review asks the user for input, or says it is blocked: the
// lead's, for a card, or its brief's.
func asksForUser(th core.ThreadView) bool {
	need := ""
	if isCard(th) {
		need = th.Card.Need
	} else if th.Brief != nil {
		need = th.Brief.Need
	}
	return need == core.BriefNeedInput || need == core.BriefNeedBlocked
}

// cardPRs are a thread's open pull requests: its parts', or the one on the thread.
func cardPRs(th core.ThreadView) []*forge.PR {
	if open := openPRs(th); len(open) > 0 {
		return open
	}
	if th.PR != nil && th.PR.State == forge.StateOpen {
		return []*forge.PR{th.PR}
	}
	return nil
}

// checksFailing reports whether checks failed on one of a thread's open pull requests.
func checksFailing(th core.ThreadView) bool {
	return slices.ContainsFunc(cardPRs(th), func(pr *forge.PR) bool { return pr.Checks == forge.ChecksFailing })
}

// prConflicts reports whether one of a thread's open pull requests conflicts with its base branch:
// the user's, or their agent's, to resolve, not a wait on someone else.
func prConflicts(th core.ThreadView) bool {
	return slices.ContainsFunc(cardPRs(th), func(pr *forge.PR) bool { return pr.Conflicts })
}

// checksPending reports whether checks are still running, or waiting to start, on one of a thread's
// open pull requests.
func checksPending(th core.ThreadView) bool {
	return slices.ContainsFunc(cardPRs(th), func(pr *forge.PR) bool {
		return pr.Checks == forge.ChecksPending || pr.Checks == forge.ChecksWaiting
	})
}

// cardReason is why a card in Your turn or Landing is there, in a word or two, and the color it shows in.
// A board card waiting on its checks says so, rather than that it is ready.
func cardReason(ctx *ui.Context, th core.ThreadView, col string) (string, ui.Color) {
	t := ctx.Theme()
	info := ui.Hex(pal(t).info)
	if col == colLanding {
		if th.Resolving {
			return "Resolving conflicts", t.Warning
		}
		prs := cardPRs(th)
		if len(prs) == 1 {
			switch pr := prs[0]; {
			case pr.Checks == forge.ChecksPending || pr.Checks == forge.ChecksWaiting:
				return "Waiting for checks", t.Warning
			case pr.AutoMerge:
				return "Auto-merge on", info
			case th.CanMerge:
				return "Ready to merge", t.Success
			}
			return "In review", info
		}
		if mergeWaits(th) && !checksPending(th) {
			return "Ready to merge", t.Success
		}
		return statusLabel(th), statusColor(ctx, shownStatus(th))
	}
	if col != colYou {
		return "", t.TextSubtle
	}
	need := ""
	if th.Brief != nil {
		need = th.Brief.Need
	}
	if isCard(th) {
		// The lead's review says what the card needs.
		switch {
		case th.Card.Need == core.BriefNeedInput:
			return "Needs input", t.Warning
		case th.Card.Need == core.BriefNeedBlocked:
			return "Blocked", t.Danger
		case prConflicts(th):
			return "Merge conflicts", t.Danger
		case checksFailing(th):
			return "Checks failed", t.Danger
		case prsToOpen(th) != "":
			return prsToOpen(th), t.Success
		case checksPending(th):
			return "Waiting for checks", t.Warning
		case th.CanOpenPR || th.CanMerge || th.CanMergeLocal:
			return "Ready to merge", t.Success
		case th.Changed <= 0:
			return "Answered", info
		}
		return "Reviewed", t.Success
	}
	switch {
	case th.Status == core.StatusWaiting:
		return "Question", t.Warning
	case th.Status == core.StatusFailed:
		return "Failed", t.Danger
	case prConflicts(th):
		return "Merge conflicts", t.Danger
	case checksFailing(th):
		return "Checks failed", t.Danger
	case th.Status == core.StatusInterrupted:
		return "Stopped", t.TextMuted
	case need == core.BriefNeedBlocked:
		return "Blocked", t.Danger
	case need == core.BriefNeedInput:
		return "Needs input", t.Warning
	case prsToOpen(th) != "":
		return prsToOpen(th), t.Success
	case th.CanOpenPR || th.CanMerge || th.CanMergeLocal:
		return "Ready to merge", t.Success
	case th.InPlace || th.Scratch:
		return "Finished", t.Success
	case th.NoChanges || th.Changed == 0:
		return "Answered", info
	}
	return "Review", t.Success
}

// prsToOpen says how many of a thread's repositories still need a pull request while another's is
// open ("1 MR to open"), or "" when none do.
func prsToOpen(th core.ThreadView) string {
	if len(openPRs(th)) == 0 {
		return ""
	}
	n, noun := 0, ""
	for _, p := range th.Parts {
		if p.CanOpenPR {
			n, noun = n+1, p.Forge.Noun()
		}
	}
	if n == 0 {
		return ""
	}
	return plural(n, noun) + " to open"
}

// boardView is the board.
func (a *App) boardView(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	busy := a.busy.Get()
	cols := map[string][]core.ThreadView{}
	running := false
	now := a.now()
	cfg := a.cfg.Get()
	for _, th := range a.threads.Get() {
		if !th.IsWorker {
			continue
		}
		col := boardColumn(th, busy[th.ID])
		if col == colDone && (now.Sub(doneAt(th)) > boardDoneFor || clearedFromBoard(cfg, th)) {
			continue
		}
		cols[col] = append(cols[col], th)
		running = running || th.InTurn || len(th.Background) > 0
	}
	ticking(ctx, running) // elapsed times tick while anything works
	for k, list := range cols {
		switch k {
		case colDone:
			slices.SortStableFunc(list, func(x, y core.ThreadView) int { return doneAt(y).Compare(doneAt(x)) })
			if len(list) > boardDoneMax {
				list = list[:boardDoneMax]
			}
		case colTodo:
			slices.SortStableFunc(list, func(x, y core.ThreadView) int { return x.CreatedAt.Compare(y.CreatedAt) })
		default:
			slices.SortStableFunc(list, func(x, y core.ThreadView) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
		}
		cols[k] = list
	}

	compact := isCompact(ctx)
	board := ui.Div().Row().Gap(space2).Padding(space2).Height(ui.Full).MinWidth(ui.Px(0)).Align(ui.Stretch)
	if compact {
		board = ui.Div().Column().Gap(space4).Padding(space3)
	}
	for _, c := range boardColumns {
		board = board.Child(a.boardColumnView(ctx, c.key, c.title, c.empty, cols[c.key], compact))
	}
	if compact {
		return ui.Div().Column().Size(ui.Full, ui.Full).Background(t.Background).ScrollY().Child(board)
	}
	return ui.Div().Column().Size(ui.Full, ui.Full).ScrollX().Child(board)
}

// doneAt is when a finished thread finished, as near as the view knows.
func doneAt(th core.ThreadView) time.Time {
	if !th.DoneAt.IsZero() {
		return th.DoneAt
	}
	return th.UpdatedAt
}

func (a *App) boardColumnView(ctx *ui.Context, key, title, empty string, list []core.ThreadView, compact bool) ui.Element {
	t := ctx.Theme()
	headColor := t.TextMuted
	if key == colYou && len(list) > 0 {
		headColor = t.Warning
	}
	head := ui.Div().Row().Align(ui.Center).Gap(6).PaddingLeft(space2).PaddingRight(space3).Height(ui.Px(30)).Shrink(0).
		Child(ui.Text(title).FontSize(12).Semibold().TextColor(headColor).NoWrap()).
		Child(ui.If(len(list) > 0, ui.Text(fmt.Sprint(len(list))).FontSize(12).TextColor(t.TextSubtle)))
	if key == colDone && len(list) > 0 {
		head = head.Child(ui.Div().Grow(1)).
			Child(ui.Button("Clear").Small().Ghost().Key("board-done-clear").
				Tooltip("Clear the Done column. Finished tasks stay in Settings › History.").
				OnClick(a.clearDone))
	}
	cards := ui.Div().Column().Gap(space2).PaddingBottom(space2)
	if key == colTodo {
		cards = cards.Child(ui.Component(a.newTaskBox))
		for _, c := range a.adding.Get() {
			cards = cards.Child(a.addingCardView(ctx, c))
		}
	}
	for _, th := range list {
		if key == colDone {
			cards = cards.Child(a.doneCard(ctx, th))
			continue
		}
		cards = cards.Child(a.boardCard(ctx, th, key))
	}
	if len(list) == 0 && empty != "" && (key != colTodo || len(a.adding.Get()) == 0) {
		cards = cards.Child(ui.Div().PaddingX(space2).PaddingY(space3).Child(caption(ctx, empty)))
	}
	col := ui.Div().Column().Key("board-col-" + key).Label(title)
	if compact {
		col = col.Child(head).Child(cards)
		if key == colTodo {
			col = col.Child(ui.Component(a.todoTray))
		}
		return col
	}
	// The cards scroll with a gutter on the right as wide as the scrollbar, so it never covers them;
	// the column has no right padding of its own, so they sit centred when nothing scrolls.
	col = col.Grow(1).Basis(ui.Px(0)).MinWidth(ui.Px(boardColMin)).Height(ui.Full).
		Radius(radiusL).Background(t.Panel).PaddingLeft(space1).
		Child(head).
		Child(ui.Div().Column().Grow(1).MinHeight(ui.Px(0)).ScrollY().Key("board-scroll-" + key).
			PaddingLeft(space2).PaddingRight(boardScrollGutter).Child(cards))
	if key == colTodo {
		// What is secondary sits at the foot of To do: the todos Solo keeps from the user's chats, which
		// start as cards, and the usage limits.
		col = col.Child(ui.Div().Column().Shrink(0).PaddingRight(space1).
			Child(ui.Component(a.todoTray)).Child(ui.Component(a.boardUsage)))
	}
	return col
}

// clearedFromBoard reports whether a finished thread's card was cleared from the Done column, with the
// rest of the column or on its own, since it last finished.
func clearedFromBoard(s core.Settings, th core.ThreadView) bool {
	at := doneAt(th)
	if !at.After(s.BoardClearedAt) {
		return true
	}
	v, ok := s.BoardClearedCards[th.ID]
	if !ok {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	return err == nil && !at.After(t)
}

// clearDone clears the Done column: the cards there now leave the board, and later ones show as they
// finish.
func (a *App) clearDone() {
	at := a.now()
	a.cfg.Update(func(s core.Settings) core.Settings { s.BoardClearedAt, s.BoardClearedCards = at, nil; return s })
	a.run("Clearing Done", func(context.Context) error {
		return a.b.UpdateSettings(func(s *core.Settings) { s.BoardClearedAt, s.BoardClearedCards = at, nil })
	})
}

// clearCard clears one card from the Done column. Cards cleared before that have since left the column
// anyway are forgotten, so the list stays as short as the column.
func (a *App) clearCard(th core.ThreadView) {
	s, now := a.cfg.Peek(), a.now()
	cards := map[string]string{th.ID: doneAt(th).Format(time.RFC3339Nano)}
	for _, o := range a.threads.Peek() {
		if v, ok := s.BoardClearedCards[o.ID]; ok && o.ID != th.ID && now.Sub(doneAt(o)) <= boardDoneFor && doneAt(o).After(s.BoardClearedAt) {
			cards[o.ID] = v
		}
	}
	a.cfg.Update(func(s core.Settings) core.Settings { s.BoardClearedCards = cards; return s })
	a.run("Clearing "+th.Title, func(context.Context) error {
		return a.b.UpdateSettings(func(s *core.Settings) { s.BoardClearedCards = cards })
	})
}

// boardCard is a thread's card: its title, where it works, why it's in its column, and its brief.
func (a *App) boardCard(ctx *ui.Context, th core.ThreadView, col string) ui.Element {
	t := ctx.Theme()
	open := a.openID.Get() == th.ID
	when, whenColor := a.rowTime(ctx, th)
	unread := a.briefUnread(th, open)
	collapsed := slices.Contains(a.cfg.Get().BoardCollapsed, th.ID)
	reason, reasonColor := cardReason(ctx, th, col)

	card := ui.Div().Column().Gap(space1+2).Radius(radiusL).
		Border(1, t.Border).Background(t.Background).Cursor(ui.CursorPointer).
		Hover(ui.Style{BorderColor: t.BorderStrong}).
		Role(access.RoleButton).Label(th.Title).TabIndex(0).Key("card-" + th.ID).
		ContextMenu(func() []ui.MenuItem { return a.folderMenu(th) }).
		OnClick(func() { a.toggleCard(th.ID) }).
		OnKeyDown(func(e *ui.KeyEvent) {
			if e.Key == input.KeyEnter || e.Key == input.KeySpace {
				e.StopPropagation()
				a.toggleCard(th.ID)
			}
		})
	if open {
		card = card.Border(1, t.Accent)
	}

	// Collapsed or not, the top line is the chevron's height with everything centered in it, and the
	// card's top padding is the same, so the title and the chevron stay put as the card folds.
	line := a.foldSize(ctx)
	inLine := func(e ui.Element) ui.Element { return ui.Div().Height(ui.Px(line)).Center().Shrink(0).Child(e) }
	if collapsed {
		// One line: the status, the title, a dot for the reason the card is in its column, and the time.
		var why ui.Element
		if reason != "" {
			why = dot(reasonColor, 6).Tooltip(reason)
		}
		return card.PaddingX(space3).PaddingY(cardTopPad).
			Child(ui.Div().Row().Align(ui.Center).Gap(space2).Height(ui.Px(line)).MinWidth(ui.Px(0)).
				Child(statusMark(ctx, shownStatus(th)).Tooltip(statusLabel(th))).
				Child(ui.Text(th.Title).FontSize(13).Medium().Truncate().Grow(1).MinWidth(ui.Px(0)).Key("card-title-" + th.ID)).
				Child(why).
				Child(ui.If(unread, dot(t.Accent, 7).Tooltip("New since you last looked"))).
				Child(ui.Text(when).FontSize(11).TextColor(whenColor).NoWrap().Shrink(0)).
				Child(a.cardFold(ctx, th, true)))
	}

	// The title may take two lines: its first is centered in the top line, as when collapsed.
	top := ui.Div().Row().Align(ui.Start).Gap(space2).
		Child(inLine(statusMark(ctx, shownStatus(th)).Tooltip(statusLabel(th)))).
		Child(ui.Div().Grow(1).MinWidth(ui.Px(0)).PaddingTop((line - cardTitleLine) / 2).
			Child(ui.Text(th.Title).FontSize(13).Medium().MaxLines(2).MinWidth(ui.Px(0)).Key("card-title-" + th.ID))).
		Child(ui.If(unread, inLine(dot(t.Accent, 7).Tooltip("New since you last looked")))).
		Child(a.cardFold(ctx, th, false))

	meta := []string{repoLabel(th)}
	if m := builderModel(th, a.cfg.Get()); m != "" {
		meta = append(meta, m)
	}
	if th.Changed > 0 {
		meta = append(meta, plural(th.Changed, "file"))
	}
	if prs := cardPRs(th); len(prs) == 1 {
		meta = append(meta, fmt.Sprintf("%s #%d", prs[0].Kind.Noun(), prs[0].Number))
	}
	metaRow := ui.Div().Row().Align(ui.Center).Gap(6).PaddingLeft(space4 + 2).MinWidth(ui.Px(0)).
		Child(ui.Text(strings.Join(meta, " · ")).FontSize(11).TextColor(t.TextSubtle).Truncate().Grow(1).MinWidth(ui.Px(0))).
		Child(ui.Text(when).FontSize(11).TextColor(whenColor).NoWrap().Shrink(0))

	body := ui.Div().Column().Gap(space1 + 2).PaddingLeft(space4 + 2).MinWidth(ui.Px(0))
	if reason != "" {
		body = body.Child(ui.Div().Row().Child(reasonChip(reason, reasonColor)))
	}
	if col == colWorking || col == colTodo {
		body = body.Child(ui.Text(a.nowLine(th)).FontSize(12).Medium().TextColor(workingColor(t)).MaxLines(2))
	}
	if th.Status == core.StatusWaiting {
		if line := a.activityLine(th); line != "" {
			body = body.Child(ui.Text(line).FontSize(12).TextColor(t.Text).MaxLines(3))
		}
	}
	lines := briefLines(th)
	if isCard(th) && !th.Card.CardWorking() {
		lines = reviewLines(th) // what the lead found, not the summary of the builder's turn
	}
	if len(lines) > 0 {
		list := ui.Div().Column().Gap(2)
		for _, l := range lines {
			list = list.Child(ui.Div().Row().Gap(6).Align(ui.Start).
				Child(ui.Text("•").FontSize(12).TextColor(t.TextSubtle)).
				Child(ui.Text(l).FontSize(12).TextColor(t.TextMuted).MaxLines(2).Grow(1).MinWidth(ui.Px(0))))
		}
		body = body.Child(list)
		if col != colWorking && !isCard(th) && th.Brief != nil && th.Brief.Overall != "" {
			body = body.Child(ui.Text(th.Brief.Overall).FontSize(11).TextColor(t.TextSubtle).MaxLines(3))
		}
	} else if col != colWorking && th.Status != core.StatusWaiting && strings.TrimSpace(th.Prompt) != "" {
		body = body.Child(ui.Text(firstLine(th.Prompt)).FontSize(12).TextColor(t.TextSubtle).MaxLines(2))
	}
	if col == colYou || col == colLanding {
		if actions := a.cardActions(ctx, th); actions != nil {
			body = body.Child(actions)
		}
	}

	return card.PaddingX(space3).PaddingTop(cardTopPad).PaddingBottom(space3).Child(top).Child(metaRow).Child(body)
}

const (
	cardTopPad    = 6  // a board card's padding above its top line, collapsed or not
	cardTitleLine = 16 // the height of a line of a card's 13px title
)

// foldSize is the height (and width) of a card's chevron, and so of the card's top line: smaller than a
// small button with a pointer, so it doesn't make the line taller; a small button's size for fingers.
func (a *App) foldSize(ctx *ui.Context) float32 {
	if !a.Touch && !isCompact(ctx) {
		return 22
	}
	return 28
}

// cardFold is the chevron at the end of a card's top line that collapses the card to that line, or
// expands it again, foldSize square. A click on it doesn't open the card.
func (a *App) cardFold(ctx *ui.Context, th core.ThreadView, collapsed bool) ui.Element {
	icon, tip := icons.ChevronDown, "Collapse"
	if collapsed {
		icon, tip = icons.ChevronRight, "Expand"
	}
	s := ui.Px(a.foldSize(ctx))
	return ui.IconButton(icon).Ghost().Small().Label(tip + " " + th.Title).Tooltip(tip).Key("card-fold-" + th.ID).
		Width(s).Height(s).MinWidth(s).MinHeight(s).
		Style(ui.Style{Padding: ui.XY((a.foldSize(ctx)-14)/2, 0)}). // centers its 14px icon at this size
		OnClick(func() { a.foldCard(th.ID) })
}

// foldCard collapses a board card to one line, or expands it again. The collapsed cards are kept by
// thread ID across restarts, and as they move between columns; threads that have left the board are
// forgotten, so the list stays as short as the board.
func (a *App) foldCard(id string) {
	was := a.cfg.Peek().BoardCollapsed
	fold := !slices.Contains(was, id)
	var ids []string
	for _, o := range a.threads.Peek() {
		if !o.IsWorker || o.Status == core.StatusDiscarded {
			continue
		}
		if o.ID == id && fold || o.ID != id && slices.Contains(was, o.ID) {
			ids = append(ids, o.ID)
		}
	}
	a.cfg.Update(func(s core.Settings) core.Settings { s.BoardCollapsed = ids; return s })
	what := "Expanding the card"
	if fold {
		what = "Collapsing the card"
	}
	a.run(what, func(context.Context) error {
		return a.b.UpdateSettings(func(s *core.Settings) { s.BoardCollapsed = ids })
	})
}

func (a *App) toggleCard(id string) {
	if th, ok := a.thread(id); ok && isCard(th) {
		a.openCard(id)
		return
	}
	if a.openID.Peek() == id {
		a.closeThread()
		return
	}
	a.openThread(id, "conversation")
}

// cardActions are a Your turn or Landing card's buttons: its landing action, or Done when it has
// nothing to land. A click on them doesn't open the card.
func (a *App) cardActions(ctx *ui.Context, th core.ThreadView) ui.Element {
	row := ui.Div().Row().Align(ui.Center).Gap(space1).PaddingTop(2).OnClick(func() {})
	n := 0
	if land := a.landAction(ctx, th, true); land != nil {
		row = row.Child(land)
		n++
	}
	if th.CanDone && !asksToLand(th) {
		row = row.Child(ui.Button("Done").Icon(icons.Check).Small().Ghost().Key("card-done-" + th.ID).
			Tooltip("Take it off the board").OnClick(func() { a.markDone(th) }))
		n++
	}
	if n == 0 {
		return nil
	}
	return row
}

// nowLine is what a working card says it is doing: its brief's line, or until there is one, the step
// it is on.
func (a *App) nowLine(th core.ThreadView) string {
	if line := cardPhaseLine(th); line != "" {
		return line
	}
	switch {
	case th.Status == core.StatusQueued || th.Status == core.StatusStarting:
		return a.activityLine(th)
	case th.Now != "":
		return th.Now
	case th.Retry != "":
		return th.Retry
	case th.Status == core.StatusBackground:
		return a.activityLine(th)
	case th.Step != nil:
		return a.stepLabel(*th.Step)
	}
	return "Thinking"
}

// briefLines are the lines of a card's brief, without their bullets: at most three.
func briefLines(th core.ThreadView) []string {
	if th.Brief == nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(th.Brief.Turn, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-•*"))
		if l != "" {
			out = append(out, l)
		}
	}
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

// briefUnread reports whether a card's brief changed since the user last had the thread open. What was
// there when the board first showed it counts as read. UI thread only.
func (a *App) briefUnread(th core.ThreadView, open bool) bool {
	if th.Brief == nil {
		return false
	}
	if a.briefSeen == nil {
		a.briefSeen = map[string]time.Time{}
	}
	seen, ok := a.briefSeen[th.ID]
	if !ok || open {
		a.briefSeen[th.ID] = th.Brief.At
		return false
	}
	return th.Brief.At.After(seen)
}

// reasonChip is a card's reason, tinted with its color.
func reasonChip(label string, c ui.Color) ui.Element {
	return ui.Div().Row().Align(ui.Center).Gap(5).PaddingX(space2).Height(ui.Px(20)).Radius(10).Shrink(0).
		Background(c.Alpha(0.14)).
		Child(dot(c, 5)).
		Child(ui.Text(label).FontSize(11).Semibold().TextColor(c).NoWrap())
}

// doneCard is a finished thread, in one line. Under the pointer (or always, on a phone), its time
// gives way to a button that clears it from the board; so do Delete and its menu.
func (a *App) doneCard(ctx *ui.Context, th core.ThreadView) ui.Element {
	t := ctx.Theme()
	end := ui.Element(ui.Text(shortAgo(doneAt(th), a.now())).FontSize(11).TextColor(t.TextSubtle).NoWrap().Shrink(0))
	if a.doneHover.Get() == th.ID || isCompact(ctx) {
		end = ui.IconButton(icons.X).Ghost().Small().Label("Clear " + th.Title).Tooltip("Clear from the board").
			Key("card-clear-" + th.ID).OnClick(func() { a.clearCard(th) })
	}
	row := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space2).Height(ui.Px(30)).Radius(radiusM).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label(th.Title).TabIndex(0).Key("card-" + th.ID).
		Tooltip(statusLabel(th)).
		OnMouseEnter(func() { a.doneHover.Set(th.ID) }).
		OnMouseLeave(func() {
			if a.doneHover.Peek() == th.ID {
				a.doneHover.Set("")
			}
		}).
		ContextMenu(func() []ui.MenuItem {
			items := a.folderMenu(th)
			if len(items) > 0 {
				items = append(items, ui.MenuSeparator())
			}
			return append(items, ui.MenuItem{Label: "Clear from the board", Icon: icons.X, OnClick: func() { a.clearCard(th) }})
		}).
		OnClick(func() { a.toggleCard(th.ID) }).
		OnKeyDown(func(e *ui.KeyEvent) {
			switch e.Key {
			case input.KeyEnter, input.KeySpace:
				e.StopPropagation()
				a.toggleCard(th.ID)
			case input.KeyDelete, input.KeyBackspace:
				e.StopPropagation()
				a.clearCard(th)
			}
		}).
		Child(statusMark(ctx, shownStatus(th))).
		Child(ui.Text(th.Title).FontSize(12).TextColor(t.TextMuted).Truncate().Grow(1).MinWidth(ui.Px(0))).
		Child(end)
	if a.openID.Get() == th.ID {
		row = row.Background(t.SurfaceActive)
	}
	return row
}

// addingCard is a task the user added to the board that Solo is still placing: picking its folders
// takes a moment, and it shows at the top of To do meanwhile.
type addingCard struct {
	n    int
	text string
	atts []attachment
	todo string // the todo it starts, if any
}

// newTaskBox is the box at the top of To do that adds a card: what to do, as the user would tell Solo,
// and any images or files. Solo picks the folders it works in from what it says (an "@folder" names
// one), and the card starts at once. Until the user writes in it, it is a quiet line.
func (a *App) newTaskBox(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	draft, atts := a.boardDraft, a.boardAtts
	focus, within := a.composerFocus("board"), a.composerFocus("board-box")
	attach := attacher{a: a, atts: atts, focus: func() { focus.Focus() }}
	folders := append(slices.Clone(a.repos.Get()), a.plain.Get()...)
	// Once a task is added the box goes back to its line, though the focus may still be in it, until
	// the user clicks it again or writes another.
	done := ui.Local(ctx, "board-added", false)

	submit := func() {
		text, list := strings.TrimSpace(draft.Peek()), atts.Peek()
		if text == "" {
			return
		}
		if len(folders) == 0 {
			a.notify(ui.ToastInfo, "No folders yet", "Add the folders that hold your repositories in Settings, and Solo puts each task in the right one.")
			return
		}
		if attachmentsBusy(list) {
			a.notify(ui.ToastInfo, "Files are still attaching", "Add the task once they have arrived, or remove the ones that didn't attach.")
			return
		}
		a.addTask(text, list)
		draft.Set("")
		atts.Set(nil)
		done.Set(true)
		focus.Blur()
	}

	text := draft.Get()
	list := atts.Get()
	open := (within.FocusWithin() && !done.Get()) || strings.TrimSpace(text) != "" || len(list) > 0
	placeholder := "Add a task"
	if open {
		placeholder = "What should change, or what's wrong?"
	}
	area := ui.TextArea(draft).Placeholder(placeholder).Label("New task").MinRows(1).Borderless().
		MaxHeight(ui.Px(200)).Width(ui.Full).Key("board-draft-area").FocusHandle(focus).
		OnPasteImage(func(img image.Image) {
			attach.add("Pasted image", -1, true, false, func(context.Context, func(int64)) (string, bool, error) {
				p, err := a.b.SaveImage(img)
				return p, true, err
			})
		}).
		OnKeyDown(func(e *ui.KeyEvent) {
			switch {
			case e.Key == input.KeyEnter && e.Mods&input.ModShift == 0 && !a.Touch:
				e.StopPropagation()
				submit()
			case e.Key == input.KeyEscape && strings.TrimSpace(draft.Peek()) == "" && len(atts.Peek()) == 0:
				e.StopPropagation()
				focus.Blur()
			}
		})
	// The text's row keeps its place as the box opens, so the text area keeps its focus.
	row := ui.Div().Key("board-draft-row").Row().Align(ui.Start).Gap(space2).
		Child(ui.Div().PaddingTop(3).Shrink(0).Child(ui.Icon(icons.Plus).Size(14).Color(t.TextSubtle))).
		Child(ui.Div().Column().Grow(1).MinWidth(ui.Px(0)).Child(area))
	box := ui.Div().Column().Gap(space2).PaddingX(space2).PaddingY(6).Radius(radiusL).
		FocusHandle(within).Key("board-new-task").
		OnDrop(ui.Drop(func(f ui.Files, _ *ui.DropEvent) {
			for i, p := range f {
				attach.importPath(p, i == len(f)-1)
			}
		})).
		Child(row)
	if !open {
		return box.Cursor(ui.CursorText).Hover(ui.Style{Background: t.SurfaceHover}).OnClick(func() {
			done.Set(false)
			focus.Focus()
		})
	}
	box = box.Border(1, t.Border).Background(t.Background).FocusWithin(ui.Style{BorderColor: t.BorderStrong})
	if len(list) > 0 {
		box = box.Child(a.attachmentStrip(ctx, "board", attach, list))
	}
	return box.Child(ui.Div().Key("board-draft-foot").Row().Align(ui.Center).Gap(space1).
		Child(ui.Div().Grow(1).MinWidth(ui.Px(0)).Child(a.taskWhere(ctx, text, folders))).
		Child(a.mentionFolder(draft, focus, folders)).
		Child(ui.IconButton(icons.Paperclip).Ghost().Small().Key("board-attach").Label("Attach files").
			Tooltip("Attach files · you can also paste or drop images").
			OnClick(func() {
				ctx.Window().OpenFiles(dialog.FileOptions{Title: "Attach files", Multiple: true}, func(r dialog.FileResult) {
					if r.Err != nil {
						a.notify(ui.ToastError, "Couldn't open the file picker", r.Err.Error())
					} else if !r.Canceled {
						files := r.Files
						if len(files) == 0 {
							for _, p := range r.Paths {
								files = append(files, dialog.File{Name: filepath.Base(p), Path: p})
							}
						}
						attach.picked(files)
					}
				})
			})).
		Child(ui.Button("Add").Small().Primary().Disabled(strings.TrimSpace(text) == "").Key("board-add").
			Tooltip("Add the task (Enter) · Shift+Enter for a new line · it starts right away").OnClick(submit)))
}

// taskWhere says, under a task being written, which folders it @-mentions; nil when it names none.
func (a *App) taskWhere(ctx *ui.Context, text string, folders []string) ui.Element {
	t := ctx.Theme()
	named := core.MentionedFolders(text, folders)
	if len(named) == 0 {
		return nil
	}
	names := make([]string, len(named))
	for i, f := range named {
		names[i] = filepath.Base(f)
	}
	return ui.Div().Row().Align(ui.Center).Gap(4).MinWidth(ui.Px(0)).
		Child(ui.Icon(icons.FolderGit2).Size(12).Color(t.TextMuted)).
		Child(ui.Text(strings.Join(names, " · ")).FontSize(11).Medium().TextColor(t.TextMuted).Truncate().MinWidth(ui.Px(0)))
}

// mentionFolder is the button that names a folder for the task being written: it types "@name" in.
func (a *App) mentionFolder(draft *ui.Signal[string], focus *ui.FocusHandle, folders []string) ui.Element {
	if len(folders) < 2 {
		return nil
	}
	names := core.FolderNames(folders)
	btn := ui.IconButton(icons.AtSign).Ghost().Small().Key("board-mention").Label("Name a folder").
		Tooltip("Name a folder for this task · without one, Solo works out where it goes")
	return ui.DropdownMenu(btn, func() []ui.MenuItem {
		var items []ui.MenuItem
		for _, f := range folders {
			name := names[f]
			icon := icons.FolderGit2
			if slices.Contains(a.plain.Peek(), f) {
				icon = icons.Folder
			}
			items = append(items, ui.MenuItem{Label: filepath.Base(f), Icon: icon, OnClick: func() {
				s := draft.Peek()
				if s != "" && !strings.HasSuffix(s, " ") && !strings.HasSuffix(s, "\n") {
					s += " "
				}
				draft.Set(s + "@" + mentionPath(name) + " ")
				focus.Focus()
			}})
		}
		return items
	})
}

// addTask adds the user's task to the board. Picking its folders takes a moment, so it shows as an
// adding card until its card arrives; if it can't be added, its words go back in the box when the box
// is empty.
func (a *App) addTask(text string, list []attachment) { a.startTask(text, list, "") }

// startTask adds a task to the board, as addTask does; a todo's (by its ID) is linked to its card, so
// the todo is done when the card's work lands.
func (a *App) startTask(text string, list []attachment, todo string) {
	a.addingSeq++
	c := addingCard{n: a.addingSeq, text: text, atts: list, todo: todo}
	a.adding.Update(func(cs []addingCard) []addingCard { return append(slices.Clone(cs), c) })
	spec := core.WorkerSpec{Prompt: text, FromUser: true}
	for _, ref := range attachmentRefs(list) {
		if core.IsFileAttachment(ref) {
			spec.Files = append(spec.Files, ref)
		} else {
			spec.Images = append(spec.Images, ref)
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		v, err := a.b.CreateWorker(ctx, spec)
		if err == nil && todo != "" {
			a.linkTodo(todo, v.ID)
		}
		a.onUI(func() {
			a.adding.Update(func(cs []addingCard) []addingCard {
				return slices.DeleteFunc(slices.Clone(cs), func(x addingCard) bool { return x.n == c.n })
			})
			if err == nil {
				return
			}
			a.notify(ui.ToastError, "Adding the task failed", err.Error())
			if todo == "" && strings.TrimSpace(a.boardDraft.Peek()) == "" && len(a.boardAtts.Peek()) == 0 {
				a.boardDraft.Set(c.text)
				a.boardAtts.Set(c.atts)
			}
		})
	}()
}

// addingCardView is a task Solo is still placing, in To do.
func (a *App) addingCardView(ctx *ui.Context, c addingCard) ui.Element {
	t := ctx.Theme()
	return ui.Div().Column().Gap(space1+2).Padding(space3).Radius(radiusL).
		Border(1, t.Border).Background(t.Background).Key(fmt.Sprintf("card-adding-%d", c.n)).
		Label(firstLine(c.text)).
		Child(ui.Div().Row().Align(ui.Start).Gap(space2).
			Child(ui.Div().PaddingTop(3).Child(statusMark(ctx, core.StatusStarting))).
			Child(ui.Text(firstLine(c.text)).FontSize(13).Medium().MaxLines(2).Grow(1).MinWidth(ui.Px(0)))).
		Child(ui.Div().PaddingLeft(space4 + 2).
			Child(ui.Text("Working out which folders it's about").FontSize(12).Medium().TextColor(workingColor(t)).MaxLines(2)))
}

// linkTodo links a todo to the thread that does it, besides those it has. Off the UI thread.
func (a *App) linkTodo(todo, thread string) {
	var threads []string
	for _, td := range a.b.Todos(false) {
		if td.ID == todo {
			threads = td.Threads
		}
	}
	threads = append(slices.Clone(threads), thread)
	if _, err := a.b.UpdateTodo(todo, core.TodoChange{Threads: &threads}); err != nil {
		a.notify(ui.ToastError, "Couldn't link the todo to its card", err.Error())
	}
}

// todoTray is the todos at the foot of To do: the ones Solo keeps from the user's chats. Each starts
// as a card with a click; one already on the board says where its card stands. It folds to its title,
// and isn't there when there are none.
func (a *App) todoTray(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	todos := a.todos.Get()
	if len(todos) == 0 {
		return nil
	}
	folded := a.todosFolded(ctx)
	chevron := icons.ChevronDown
	if folded {
		chevron = icons.ChevronUp
	}
	head := ui.Div().Row().Align(ui.Center).Gap(6).PaddingX(space2).Height(ui.Px(30)).Radius(radiusS).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label("Todos").TabIndex(0).Key("todo-fold").
		OnClick(func() {
			fold := !folded
			a.todoFold.Set(&fold)
		}).
		Child(ui.Text("Todos").FontSize(12).Semibold().TextColor(t.TextMuted).NoWrap()).
		Child(ui.Text(fmt.Sprint(len(todos))).FontSize(12).TextColor(t.TextSubtle)).
		Child(ui.Div().Grow(1)).
		Child(ui.Icon(chevron).Size(14).Color(t.TextSubtle))
	tray := ui.Div().Column().Gap(1).PaddingX(space1).PaddingTop(space1).Shrink(0).Key("board-todos").Child(head)
	if folded {
		return tray
	}
	list := ui.Div().Column().Gap(1)
	for _, td := range todos {
		list = list.Child(ui.Component(func(ctx *ui.Context) ui.Element { return a.trayTodo(ctx, td) }).Key("todo-" + td.ID))
	}
	// The rows keep their text and buttons space2 in from their edge; the rest of the scrollbar's
	// gutter keeps those clear of it.
	return tray.PaddingBottom(space2).
		Child(ui.Div().Column().MaxHeight(ui.Px(260)).ScrollY().PaddingRight(boardScrollGutter - space2).Child(list))
}

// trayTodo is a todo in To do's tray: under the pointer (or always, with fingers), a tick that marks it
// done and Start, which adds it to the board; once it has a card, where that card stands, which a click
// opens.
func (a *App) trayTodo(ctx *ui.Context, td core.Todo) ui.Element {
	t := ctx.Theme()
	hover := ui.Local(ctx, "hover", false)
	var th *core.ThreadView
	for _, id := range td.Threads {
		if v, ok := a.thread(id); ok && v.Status != core.StatusDiscarded {
			th = &v
			if !core.Finished(v.Status) {
				break // the one still working says most
			}
		}
	}
	starting := slices.ContainsFunc(a.adding.Get(), func(c addingCard) bool { return c.todo == td.ID })
	mark := t.TextSubtle
	if th != nil || starting {
		mark = workingColor(t)
	}
	row := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space2).PaddingY(4).MinHeight(ui.Px(30)).Radius(radiusM).
		OnMouseEnter(func() { hover.Set(true) }).OnMouseLeave(func() { hover.Set(false) }).
		Child(ui.Div().Width(ui.Px(6)).Shrink(0).Child(dot(mark, 5)))
	text := ui.Text(td.Text).FontSize(13).MaxLines(2).Grow(1).MinWidth(ui.Px(0))
	switch {
	case th != nil:
		id := th.ID
		return row.Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
			Role(access.RoleButton).Label(td.Text).TabIndex(0).Tooltip(th.Title).
			OnClick(func() { a.toggleCard(id) }).
			Child(text.TextColor(t.TextMuted)).
			Child(ui.Text(statusLabel(*th)).FontSize(11).Medium().TextColor(statusColor(ctx, shownStatus(*th))).NoWrap().Shrink(0))
	case starting:
		return row.Child(text.TextColor(t.TextMuted)).
			Child(ui.Text("Starting").FontSize(11).Medium().TextColor(workingColor(t)).NoWrap().Shrink(0))
	}
	row = row.Hover(ui.Style{Background: t.SurfaceHover}).Child(text)
	if hover.Get() || a.Touch || isCompact(ctx) {
		row = row.
			Child(ui.IconButton(icons.Check).Ghost().Small().Key("todo-done-" + td.ID).Label("Mark “" + td.Text + "” done").
				Tooltip("Done").OnClick(func() { a.completeTodo(td) })).
			Child(ui.Button("Start").Small().Primary().Key("todo-start-" + td.ID).
				Tooltip("Add it to the board: Solo works out where it goes").
				OnClick(func() { a.startTask(td.Text, nil, td.ID) }))
	}
	return row
}

// boardUsage is the usage limits at the foot of To do, side by side: each one's name, the share used
// and a thin bar, colored as in the rail, which opens the Usage page. When nothing says how much is
// used, the notice that a limit is near or reached; else nothing.
func (a *App) boardUsage(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	limits, now := a.rate.Get(), a.now()
	row := ui.Div().Row().Wrap().Gap(space3).Width(ui.Full).MinWidth(ui.Px(0))
	n := 0
	for _, e := range limits {
		used, ok := core.UsedFraction(e)
		if !ok {
			continue
		}
		n++
		short, _ := limitName(e.RateLimitType)
		if short != "7d" {
			short = strings.TrimPrefix(short, "7d ") // "Opus": the weekly one, by the 7d beside it
		}
		c := usageColor(t, e, used)
		pctColor := t.TextMuted
		if c != t.Accent {
			pctColor = c
		}
		row = row.Child(ui.Div().Column().Gap(4).Grow(1).Basis(ui.Px(0)).MinWidth(ui.Px(56)).
			Key("usage-" + e.RateLimitType).Tooltip(usageTip(e, used, true, now)).
			Child(ui.Div().Row().Align(ui.Center).Gap(space1).
				Child(ui.Text(short).FontSize(11).TextColor(t.TextSubtle).NoWrap().Truncate().Grow(1).MinWidth(ui.Px(0))).
				Child(ui.Text(fmt.Sprintf("%d%%", percent(used))).FontSize(11).Medium().TextColor(pctColor).NoWrap())).
			Child(usageBar(t, e, used, now, 3, 1.5, "board-usage-pace-"+e.RateLimitType).Width(ui.Full)))
	}
	foot := ui.Div().Column().Shrink(0).PaddingX(space1).PaddingBottom(space1).Key("board-usage")
	box := ui.Div().Column().PaddingX(space2).PaddingY(space2).Radius(radiusM)
	switch {
	case n > 0:
		box = box.Child(row)
	default:
		notice := usageNotice(ctx, limits, now)
		if notice == nil {
			return nil
		}
		box = box.Child(ui.Div().Row().Child(notice))
	}
	return foot.Child(ui.Div().Column().PaddingTop(space1).BorderEdges(ui.Edges{Top: 1}, t.Border).
		Child(a.opensUsage(ctx, box)))
}

// viewToggle switches the window between Solo's conversation, beside the rail of threads, and the
// board.
func (a *App) viewToggle(ctx *ui.Context) ui.Element {
	board := ui.Local(ctx, "view-board", a.cfg.Peek().Board)
	if v := a.cfg.Get().Board; board.Peek() != v {
		board.Set(v)
	}
	return ui.ToggleGroup(board,
		ui.Option[bool]{Value: false, Label: "Solo", Icon: icons.MessagesSquare},
		ui.Option[bool]{Value: true, Label: "Board", Icon: icons.Kanban},
	).IconOnly().Small().Label("View").Key("view-toggle").OnChange(func(on bool) {
		a.run("Switching the view", func(context.Context) error {
			return a.b.UpdateSettings(func(s *core.Settings) { s.Board = on })
		})
	})
}
