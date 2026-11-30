package gui

import (
	"fmt"
	"github.com/tyler-builds/jamb/input"
	"github.com/tyler-builds/solo/internal/forge"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/chartspec"
	"github.com/tyler-builds/solo/internal/core"
)

// railGroups orders the rail: what needs the user first, then work in progress, then results.
var railGroups = []struct {
	title    string
	statuses []string
}{
	{"Needs answer", []string{core.StatusWaiting}},
	{"Failed", []string{core.StatusFailed, statusChecksFailed, statusConflicts}},
	{"Ready", []string{core.StatusIdle}},
	{"Waiting for checks", []string{statusChecksRunning}},
	{"In review", []string{statusInReview}},
	{"Finished", []string{statusFinished}},
	{"No changes", []string{statusNoChanges}},
	{"Merged", []string{core.StatusMerged}},
	{"Stopped", []string{core.StatusInterrupted}},
	// Pinned to the foot of the rail, one line each: work in progress needs nothing from the user, but
	// stays in sight.
	{"Working", []string{core.StatusRunning, core.StatusStarting, core.StatusQueued, core.StatusBackground}},
}

func emptyRailText(query string) string {
	if strings.TrimSpace(query) != "" {
		return "No threads match “" + strings.TrimSpace(query) + "”. Ctrl+K searches their messages too."
	}
	return "No open threads. Ask Solo for something and its threads show up here."
}

// matchesQuery reports whether a thread's title or one of its repositories contains every word of the
// rail's filter, ignoring case.
func matchesQuery(th core.ThreadView, query string) bool {
	hay := strings.ToLower(th.Title + " " + repoLabel(th))
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// railFilterInput narrows the rail by thread title and repository.
func (a *App) railFilterInput(ctx *ui.Context) ui.Element {
	return ui.Div().PaddingX(space3).PaddingBottom(space1 + 2).Shrink(0).
		Child(ui.TextInput(a.railQuery).Placeholder("Filter threads").Label("Filter threads").Small().Width(ui.Full).
			Icon(icons.Search).Clearable().
			Key("rail-filter").
			OnKeyDown(func(e *ui.KeyEvent) {
				if e.Key == input.KeyEscape && a.railQuery.Peek() != "" {
					e.StopPropagation()
					a.railQuery.Set("")
				}
			}))
}

// inRail reports whether a thread shows in the rail: a worker the user hasn't marked done.
func inRail(th core.ThreadView) bool { return th.IsWorker && th.DoneAt.IsZero() }

// rail lists the worker threads, grouped by state and filtered by the sidebar's repository.
func (a *App) rail(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	filter := a.repoFilter()
	var open []core.ThreadView
	running := false
	query := a.railQuery.Get()
	for _, th := range a.threads.Get() {
		if !inRail(th) || !inRepo(th, filter) || !matchesQuery(th, query) {
			continue
		}
		open = append(open, th)
		running = running || th.InTurn || len(th.Background) > 0
	}
	// Elapsed times tick while anything works.
	ticking(ctx, running)

	head := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space4).Height(ui.Px(38)).Shrink(0).
		Child(ui.Text("Threads").FontSize(14).Semibold().NoWrap()).
		Child(ui.Div().Column().Justify(ui.Center).Shrink(1).MinWidth(ui.Px(0)).Child(a.repoMenu(ctx))).
		Child(ui.Div().Grow(1))

	list := ui.Div().Column().Gap(2).PaddingX(space2).PaddingBottom(space2)
	if len(open) == 0 {
		list = list.Child(ui.Div().Column().Align(ui.Center).Gap(space2).PaddingY(space8).PaddingX(space4).
			Child(ui.Icon(icons.Layers).Size(22).Color(t.TextSubtle)).
			Child(caption(ctx, emptyRailText(query)).Align(ui.Center)))
	}
	var working ui.Element
	for gi, g := range railGroups {
		var group []core.ThreadView
		for _, th := range open {
			if slices.Contains(g.statuses, shownStatus(th)) {
				group = append(group, th)
			}
		}
		if len(group) == 0 {
			continue
		}
		slices.SortStableFunc(group, func(x, y core.ThreadView) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
		// A compact window's drawer is short of height, so the threads at work scroll with the rest
		// there, rather than keeping a part of it to themselves.
		if gi == len(railGroups)-1 && !isCompact(ctx) {
			working = a.workingGroup(ctx, g.title, g.statuses[0], group)
			continue
		}
		list = list.Child(groupHeader(ctx, g.title, len(group), g.statuses[0]))
		for _, th := range group {
			if gi == len(railGroups)-1 {
				list = list.Child(a.workingRow(ctx, th)) // one line each, as when they are pinned
				continue
			}
			list = list.Child(a.threadRow(ctx, th))
		}
	}
	// No background of its own: it shows its panel's in a window, and the drawer's in a compact one.
	return ui.Div().Column().Size(ui.Full, ui.Full).
		Child(ui.Component(a.todoList)).
		Child(head).
		Child(a.railFilterInput(ctx)).
		Child(ui.Div().Column().Grow(1).MinHeight(ui.Px(0)).ScrollY().Child(list)).
		Child(ui.If(working != nil, working)).
		Child(a.usagePanel(ctx))
}

// workingGroup is the threads at work, pinned below the scrolling list so they stay in sight. Many at
// once scroll within it, so the list above keeps its room.
func (a *App) workingGroup(ctx *ui.Context, title, status string, group []core.ThreadView) ui.Element {
	col := ui.Div().Column().Gap(2).PaddingX(space2).PaddingBottom(space1).
		Child(groupHeader(ctx, title, len(group), status))
	for _, th := range group {
		col = col.Child(a.workingRow(ctx, th))
	}
	return ui.Div().Column().Shrink(0).MaxHeight(ui.Percent(35)).ScrollY().Key("rail-working").Child(col)
}

// repoMenu narrows the rail to one repository. It shows only when the threads span several, or a
// filter is on.
func (a *App) repoMenu(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	filter := a.repoFilter()
	counts := map[string]int{}
	var repos []string
	for _, th := range a.threads.Get() {
		if th.IsWorker && !core.Finished(th.Status) {
			for _, r := range threadRepos(th) {
				if counts[r] == 0 {
					repos = append(repos, r)
				}
				counts[r]++
			}
		}
	}
	if len(repos) < 2 && filter == "" {
		return ui.Div()
	}
	slices.SortFunc(repos, func(x, y string) int { return strings.Compare(filepath.Base(x), filepath.Base(y)) })
	label := "All repos"
	if railW(ctx) < railWidth {
		label = "All"
	}
	if filter != "" {
		label = filepath.Base(filter)
	}
	trigger := ui.Div().Row().Align(ui.Center).Gap(space1).PaddingX(space2).Height(ui.Px(24)).Radius(radiusS).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).Shrink(1).MinWidth(ui.Px(0)).
		Role(access.RoleButton).Label("Filter by repository: " + label).TabIndex(0).
		Child(ui.Text(label).FontSize(12).Medium().TextColor(t.TextMuted).Truncate().MinWidth(ui.Px(0))).
		Child(ui.Icon(icons.ChevronDown).Size(12).Color(t.TextSubtle))
	return ui.DropdownMenu(trigger, func() []ui.MenuItem {
		items := []ui.MenuItem{{Label: "All repos", Icon: icons.Layers, OnClick: func() { a.navSel.Set("orchestrator") }}}
		for _, r := range repos {
			path := r
			items = append(items, ui.MenuItem{Label: fmt.Sprintf("%s  ·  %d", filepath.Base(r), counts[r]),
				Icon: icons.FolderGit2, OnClick: func() { a.navSel.Set("repo:" + path) }})
		}
		return items
	})
}

// needsUser reports whether a thread waits on the user: a question, a failure, merge conflicts on its
// pull request, or work to review. A scratch thread (store.Thread.Scratch) has no work to review: only
// a question or a failure.
func needsUser(th core.ThreadView) bool {
	if th.Card.CardWorking() {
		return false // its lead answers the builder first
	}
	if th.Scratch {
		return th.Status == core.StatusWaiting || th.Status == core.StatusFailed
	}
	if shownStatus(th) == statusConflicts {
		return true // its pull request can't merge until the conflicts are resolved
	}
	if len(cardPRs(th)) > 0 && !th.CanMergeLocal { // every repository's changes are in an open pull request
		return mergeWaits(th)
	}
	return th.Status == core.StatusWaiting || th.Status == core.StatusFailed ||
		(th.Status == core.StatusIdle && (th.CanMerge || th.CanOpenPR))
}

// mergeWaits reports whether one of a thread's open pull requests waits for the user's Merge: its
// checks passed, and auto-merge is off.
func mergeWaits(th core.ThreadView) bool {
	if len(th.Parts) > 1 {
		return slices.ContainsFunc(th.Parts, func(p core.PartView) bool {
			return p.CanMerge && p.PR != nil && p.PR.State == forge.StateOpen && !p.PR.AutoMerge
		})
	}
	return th.CanMerge && th.PR != nil && th.PR.State == forge.StateOpen && !th.PR.AutoMerge
}

// asksToLand reports whether marking a thread done asks first because its changes haven't landed:
// not for a scratch thread, which the user never meant to land (its branch is kept all the same).
func asksToLand(th core.ThreadView) bool { return th.Unlanded && !th.Scratch }

func groupHeader(ctx *ui.Context, title string, n int, status string) ui.Element {
	t := ctx.Theme()
	c := t.TextSubtle
	switch status {
	case core.StatusWaiting:
		c = t.Warning
	case core.StatusFailed:
		c = t.Danger
	}
	return ui.Div().Row().Align(ui.Center).Gap(6).PaddingX(space2).PaddingTop(space2).PaddingBottom(2).
		Child(ui.Text(title).FontSize(11).Medium().TextColor(c)).
		Child(ui.Text(fmt.Sprint(n)).FontSize(11).TextColor(t.TextSubtle))
}

// threadRow is one thread in the rail: its mark, title and time, and one line of what it is doing.
func (a *App) threadRow(ctx *ui.Context, th core.ThreadView) ui.Element {
	t := ctx.Theme()
	selected := a.openID.Get() == th.ID
	when, whenColor := a.rowTime(ctx, th)
	// The mark and the group carry the state; the line stays neutral.
	line, lineColor := a.activityLine(th), t.TextMuted
	repo := repoLabel(th)
	row := ui.Div().Column().Gap(2).PaddingX(space2 + 2).PaddingY(space1 + 2).Radius(radiusM).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label(th.Title).TabIndex(0).Key("card-" + th.ID).
		ContextMenu(func() []ui.MenuItem { return a.folderMenu(th) }).
		OnClick(func() {
			if a.openID.Peek() == th.ID {
				a.closeThread()
			} else {
				a.openThread(th.ID, "conversation")
			}
		}).
		Child(ui.Div().Row().Align(ui.Center).Gap(space2).
			Child(statusMark(ctx, shownStatus(th))).
			Child(ui.Text(th.Title).FontSize(13).Medium().Truncate().Grow(1).MinWidth(ui.Px(0))).
			Child(a.rowEnd(ctx, th, when, whenColor))).
		Child(a.rowDetail(ctx, repo, line, lineColor))
	if selected {
		row = row.Background(t.SurfaceActive)
	}
	return row
}

// workingRow is a thread at work, in one line: its pulse, title and time running. It leaves out the
// repositories, whose names would crowd out the title. Work in progress needs nothing from the user,
// so it takes little room.
func (a *App) workingRow(ctx *ui.Context, th core.ThreadView) ui.Element {
	t := ctx.Theme()
	when, whenColor := a.rowTime(ctx, th)
	row := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingX(space2 + 2).Height(ui.Px(28)).Radius(radiusM).
		Cursor(ui.CursorPointer).Hover(ui.Style{Background: t.SurfaceHover}).
		Role(access.RoleButton).Label(th.Title).TabIndex(0).Key("card-" + th.ID).
		Tooltip(a.activityLine(th)).
		ContextMenu(func() []ui.MenuItem { return a.folderMenu(th) }).
		OnClick(func() {
			if a.openID.Peek() == th.ID {
				a.closeThread()
			} else {
				a.openThread(th.ID, "conversation")
			}
		}).
		Child(statusMark(ctx, shownStatus(th))).
		Child(ui.Text(th.Title).FontSize(13).Truncate().Grow(1).MinWidth(ui.Px(0)).Key("working-title-" + th.ID)).
		Child(ui.Text(when).FontSize(11).TextColor(whenColor).NoWrap().Shrink(0).Width(ui.Px(44)).Align(ui.End))
	if a.openID.Get() == th.ID {
		row = row.Background(t.SurfaceActive)
	}
	return row
}

// rowTime is a rail row's time: how long its turn has run, how long its background work has run while
// it waits on it, or else how long ago it changed.
func (a *App) rowTime(ctx *ui.Context, th core.ThreadView) (string, ui.Color) {
	t := ctx.Theme()
	now := a.now()
	switch {
	case th.InTurn && !th.TurnStarted.IsZero():
		return elapsed(th.TurnStarted, now), t.TextMuted
	case th.Status == core.StatusBackground && !bgSince(th).IsZero():
		return elapsed(bgSince(th), now), t.TextMuted
	}
	return shortAgo(th.UpdatedAt, now), t.TextSubtle
}

// rowEnd is the end of a rail row's first line: its time, or a Done button for a thread with nothing
// left to land. One with unlanded changes is marked done from its panel's menu, which asks first.
func (a *App) rowEnd(ctx *ui.Context, th core.ThreadView, when string, c ui.Color) ui.Element {
	if th.CanDone && !asksToLand(th) {
		return ui.Div().Height(ui.Px(16)).Row().Align(ui.Center).
			Child(ui.IconButton(icons.Check).Ghost().Small().Label("Mark “" + th.Title + "” done").
				Tooltip("Done: take it out of your list").OnClick(func() { a.markDone(th) }))
	}
	return ui.Text(when).FontSize(11).TextColor(c).NoWrap()
}

// rowDetail is a rail row's second line: the repository (unless the list shows only one) and the
// activity.
func (a *App) rowDetail(ctx *ui.Context, repo, line string, c ui.Color) ui.Element {
	t := ctx.Theme()
	l := ui.Div().Row().Align(ui.Start).Gap(6).PaddingLeft(space5 + 2).MinWidth(ui.Px(0))
	if strings.HasPrefix(line, "Asks: ") {
		// The question is what the user needs to see: two lines, wrapping under the title.
		if a.repoFilter() == "" {
			line = repo + " · " + line
		}
		return l.Child(ui.Text(line).FontSize(12).TextColor(c).MaxLines(2).Grow(1).MinWidth(ui.Px(0)))
	}
	if a.repoFilter() == "" {
		l = l.Child(ui.Text(repo).FontSize(12).TextColor(t.TextSubtle).NoWrap())
		if line != "" {
			l = l.Child(ui.Text("·").FontSize(12).TextColor(t.TextSubtle))
		}
	}
	return l.Child(ui.Text(line).FontSize(12).TextColor(c).Truncate().Grow(1).MinWidth(ui.Px(0)))
}

func branchLabel(th core.ThreadView) string {
	if th.Branch == "" {
		return ""
	}
	return strings.TrimPrefix(th.Branch, "solo/")
}

// activityLine says what a thread is doing or did, in a line.
func (a *App) activityLine(th core.ThreadView) string {
	if s := shownStatus(th); s == statusChecksRunning || s == statusInReview || s == statusChecksFailed || s == statusConflicts {
		if open := openPRs(th); len(open) > 1 {
			return prsLine(open)
		} else if len(open) == 1 {
			return prLine(open[0])
		}
	}
	switch th.Status {
	case core.StatusQueued:
		return "Starting"
	case core.StatusStarting:
		return "Creating its worktree"
	case core.StatusWaiting:
		if qs := a.pending.Get()[th.ID]; len(qs) > 0 && len(qs[0].Questions) > 0 {
			if s := qs[0].Secret(); s != nil {
				return "Asks for a secret: " + s.Name
			}
			return "Asks: " + qs[0].Questions[0].Question
		}
		return "Needs your answer"
	case core.StatusFailed:
		return firstLine(th.Error)
	case core.StatusRunning:
		if th.Retry != "" {
			return th.Retry
		}
		if th.Step != nil {
			return a.stepLabel(*th.Step)
		}
		for i := len(th.Live) - 1; i >= 0; i-- {
			if !th.Live[i].Thinking {
				if l := lastLine(th.Live[i].Text); l != "" {
					return l
				}
			}
		}
		return "Thinking"
	case core.StatusBackground:
		if len(th.Background) == 0 {
			return "Reading its background work's results"
		}
		return "Waiting on " + bgLine(th)
	case core.StatusInterrupted:
		return "Stopped"
	case core.StatusMerged:
		if pr := th.PR; pr != nil && pr.State == forge.StateMerged && pr.Head == th.BaseBranch {
			// Its base branch was that pull request's: its work went in with it, not into that branch alone.
			return fmt.Sprintf("Merged with %s #%d", pr.Kind.Noun(), pr.Number)
		}
		if th.BaseBranch != "" {
			return "Merged into " + th.BaseBranch
		}
		return "Merged"
	}
	if th.Summary != "" {
		return firstLine(stripMarkdown(th.Summary))
	}
	return firstLine(th.Prompt)
}

// prLine says where a pull request stands: "PR #7 · waiting for checks".
func prLine(pr *forge.PR) string {
	parts := []string{fmt.Sprintf("%s #%d", pr.Kind.Noun(), pr.Number)}
	switch {
	case pr.Draft:
		parts = append(parts, "draft")
	case pr.Conflicts:
		parts = append(parts, "merge conflicts")
	case pr.Checks == forge.ChecksFailing:
		parts = append(parts, "checks failed")
	case pr.Mergeable:
		parts = append(parts, "ready to merge")
	case pr.Blocked != "":
		parts = append(parts, pr.Blocked)
	}
	if pr.AutoMerge {
		parts = append(parts, "auto-merge on")
	}
	return strings.Join(parts, " · ")
}

// prsLine sums up several pull requests: "3 PRs · 1 failing", "3 PRs · 1 conflicting".
func prsLine(prs []*forge.PR) string {
	conflicting, failing, ready, drafts := 0, 0, 0, 0
	for _, pr := range prs {
		switch {
		case pr.Draft:
			drafts++
		case pr.Conflicts:
			conflicting++
		case pr.Checks == forge.ChecksFailing:
			failing++
		case pr.Mergeable:
			ready++
		}
	}
	parts := []string{fmt.Sprintf("%d %ss", len(prs), prs[0].Kind.Noun())}
	switch {
	case conflicting > 0:
		parts = append(parts, fmt.Sprintf("%d conflicting", conflicting))
	case failing > 0:
		parts = append(parts, fmt.Sprintf("%d failing", failing))
	case ready == len(prs):
		parts = append(parts, "ready to merge")
	case ready > 0:
		parts = append(parts, fmt.Sprintf("%d ready", ready))
	case drafts == len(prs):
		parts = append(parts, "drafts")
	default:
		parts = append(parts, "waiting for checks")
	}
	return strings.Join(parts, " · ")
}

// stepLabel says what a tool call in progress is doing: "Running pnpm test".
func (a *App) stepLabel(d core.ToolData) string {
	_, verb, detail := a.describeTool(d)
	if d.Name == "Bash" && verb != "Ran" {
		return verb // what the command is for says more than the command
	}
	if p, ok := presentTense[verb]; ok {
		verb = p
	}
	if detail == "" {
		return verb
	}
	return verb + " " + detail
}

var presentTense = map[string]string{
	"Read": "Reading", "Edited": "Editing", "Wrote": "Writing", "Ran": "Running", "Searched": "Searching",
	"Found files": "Finding files", "Fetched": "Fetching", "Searched the web": "Searching the web",
	"Updated the plan": "Planning", "Started thread": "Starting thread", "Messaged": "Messaging",
	"Checked": "Checking", "Read transcript": "Reading", "Reviewed changes": "Reviewing changes of",
	"Listed threads": "Listing threads", "Listed repositories": "Listing repositories",
	"Stopped": "Stopping", "Asked you": "Asking you", "Answered": "Answering", "Proposed merge": "Proposing a merge of",
	"Loaded tools": "Loading tools", "Subagent": "Running subagent",
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(core.DropImages(lines[i])); l != "" {
			return stripMarkdown(l)
		}
	}
	return ""
}

// stripMarkdown removes the emphasis and code marks of a one-line summary, and its images and charts.
func stripMarkdown(s string) string {
	r := strings.NewReplacer("**", "", "`", "", "__", "", "# ", "")
	return strings.TrimLeft(r.Replace(core.DropImages(chartspec.Without(s))), "-* ")
}

// shortAgo is a compact time from t until now (App.now): "now", "4m", "3h", "2d".
func shortAgo(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
