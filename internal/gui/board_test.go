package gui

import (
	"errors"
	"image/color"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/ui"
	"github.com/tyler-builds/jamb/ui/uitest"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
	"github.com/tyler-builds/solo/internal/store"
)

// boardDemo turns the board on over the demo threads and gives them briefs, as the summary model
// would write them.
func boardDemo(a *App, f *fakeBackend) {
	f.settings.Board = true
	at := time.Now().Add(-time.Minute)
	briefs := map[string]core.Brief{
		"a1f3c9d2-oauth": {Turn: "- Found refresh tokens expire after one retry\n- Made the refresh path retry once on 401", At: at},
		"b7e21a90-limit": {Turn: "- Added a token bucket to the upload handler", Overall: "Uploads are limited; the limit itself is still open.", At: at},
		"c3d4e5f6-forms": {Turn: "- Moved the settings page to the new form components\n- Removed the old field wrappers; web tests pass",
			Overall: "The settings page runs on the new components and is ready to merge.", Need: core.BriefNeedReview, At: at},
		"d9a8b7c6-flaky": {Turn: "- Traced the flake to the retry timer racing the test clock\n- Two billing tests still fail",
			Overall: "The cause is known; the fix needs a fake clock in the worker.", Need: core.BriefNeedBlocked, At: at},
		"a0b1c2d3-audit": {Turn: "- Uploads are logged by the request logger in the upload handler\n- No file names are written anywhere",
			Overall: "Answered: nothing to change.", Need: core.BriefNeedReview, At: at},
		"b1b2b3b4-paginate": {Turn: "- Added cursor pagination to the audit log endpoint", Overall: "PR open; checks almost done.", Need: core.BriefNeedReview, At: at},
		"c1c2c3c4-csv":      {Turn: "- Added CSV export to the reports page", Overall: "One web test fails in CI.", Need: core.BriefNeedReview, At: at},
	}
	for i := range f.threads {
		th := &f.threads[i]
		if b, ok := briefs[th.ID]; ok {
			th.Brief = &b
		}
		if th.ID == "a1f3c9d2-oauth" {
			th.Now = "Running the auth test suite"
		}
	}
	// Board cards, with a lead: one planning, one building, and reviews waiting on the user.
	cards := map[string]core.CardState{
		"a1f3c9d2-oauth":  {Lead: "lead-oauth", Phase: core.CardBuilding, Ask: "OAuth tokens aren't refreshed when they expire mid-request. Fix it.", AskAt: at.Add(-5 * time.Minute)},
		"e1e2e3e4-readme": {Lead: "lead-readme", Phase: core.CardPlanning, Ask: "Update the install steps in the README for the new installer.", AskAt: at},
		"c3d4e5f6-forms": {Lead: "lead-forms", Phase: core.CardReview, Ask: "Move the settings page to the new form components, and delete the old field wrappers once nothing uses them.",
			AskAt: at.Add(-20 * time.Minute), Need: core.BriefNeedReview, ReviewAt: at,
			Review: "Settings now runs on the new `Form` components; the old `LegacyField` wrappers are gone.\n\n" +
				"- ✓ 6 files changed; all 214 web tests pass, and I checked the page renders the same\n" +
				"- ✓ Validation messages keep their old wording\n" +
				"- ⚠ The \"Danger zone\" section still uses an inline style; harmless, but worth a follow-up"},
		"d9a8b7c6-flaky": {Lead: "lead-flaky", Phase: core.CardReview, Ask: "The billing worker test is flaky. Make it reliable.", AskAt: at.Add(-30 * time.Minute),
			Need: core.BriefNeedInput, ReviewAt: at, Rounds: 2,
			Review: "The flake is the retry timer racing the test clock.\n\n- ✓ Reproduced it: fails about 1 run in 20\n- ⚠ Two fix attempts moved the race rather than removing it\n\nNeeds you: inject a fake clock into the worker (small API change), or drop the retry test?"},
	}
	for i := range f.threads {
		th := &f.threads[i]
		if cs, ok := cards[th.ID]; ok {
			th.Card = &cs
		}
	}
	a.cfg.Set(f.Settings())
	a.setThreads(f.Threads())
}

// prCardID is the board card prCardDemo adds: three repositories, a PR open in each.
const prCardID = "e5e6e7e8-landing"

// prCardDemo is boardDemo with a card whose PRs are open in three repositories: two have passed their
// checks and can merge, and the api's checks are still running.
func prCardDemo(a *App, f *fakeBackend) {
	boardDemo(a, f)
	at := time.Now().Add(-time.Minute)
	for i := range f.threads {
		th := &f.threads[i]
		if th.ID != prCardID {
			continue
		}
		client := th.Parts[0].PR
		client.Checks, client.Failed, client.Blocked, client.Mergeable = forge.ChecksPassing, nil, "", true
		client.Counts = forge.CheckCounts{Total: 4, Passed: 4}
		th.Parts[0].CanMerge = true
		th.Card = &core.CardState{Lead: "lead-usage", Phase: core.CardReview, Need: core.BriefNeedReview,
			Ask: "Add a tenant usage report: the API endpoint, the table it reads, and a page in the client.", AskAt: at.Add(-40 * time.Minute),
			ReviewAt: at, Review: "The report is in: `GET /tenants/{id}/usage` reads the new `tenant_usage` table, and the client shows it under Billing.\n\n" +
				"- ✓ The migration is reversible and the endpoint is paged\n- ✓ The client and db checks passed\n- ⚠ The api's checks are still running"}
	}
	a.setThreads(f.Threads())
}

func worker(id, status string) core.ThreadView {
	return core.ThreadView{Thread: store.Thread{ID: id, Kind: store.KindWorker, Status: status}, IsWorker: true}
}

func TestBoardColumn(t *testing.T) {
	open := func(v core.ThreadView, checks string, canMerge, auto bool) core.ThreadView {
		pr := &forge.PR{State: forge.StateOpen, Checks: checks, AutoMerge: auto}
		v.PR, v.CanMerge = pr, canMerge
		v.Parts = []core.PartView{{Part: core.Part{PR: pr}}}
		return v
	}
	needs := func(v core.ThreadView, need string) core.ThreadView {
		v.Card = &core.CardState{Lead: "l", Phase: core.CardReview, Need: need}
		return v
	}
	briefNeeds := func(v core.ThreadView, need string) core.ThreadView {
		v.Brief = &core.Brief{Need: need}
		return v
	}
	working := open(worker("o", core.StatusIdle), forge.ChecksPassing, true, false)
	working.Card = &core.CardState{Lead: "l", Phase: core.CardBuilding}
	// A card in two repositories: a pull request open in one, changes still to land in the other.
	toLand := worker("t", core.StatusIdle)
	toLand.Parts = []core.PartView{
		{Part: core.Part{PR: &forge.PR{State: forge.StateOpen, Checks: forge.ChecksPassing, Mergeable: true}}, CanMerge: true},
		{CanOpenPR: true, CanMergeLocal: true, Changed: 2},
	}
	toLand.CanOpenPR, toLand.CanMergeLocal, toLand.CanMerge = true, true, true
	bothOpen := twoOpen(forge.ChecksPassing)
	done := worker("d", core.StatusIdle)
	done.DoneAt = time.Now()
	cases := []struct {
		name string
		v    core.ThreadView
		busy bool
		want string
	}{
		{"queued", worker("q", core.StatusQueued), false, colTodo},
		{"starting", worker("s", core.StatusStarting), false, colTodo},
		{"running", worker("r", core.StatusRunning), false, colWorking},
		{"background", worker("b", core.StatusBackground), false, colWorking},
		{"question", worker("w", core.StatusWaiting), false, colYou},
		{"idle", worker("i", core.StatusIdle), false, colYou},
		{"failed", worker("f", core.StatusFailed), false, colYou},
		{"merging", worker("m", core.StatusIdle), true, colLanding},
		{"checks running", open(worker("c", core.StatusIdle), forge.ChecksPending, false, true), false, colLanding},
		{"checks passed, waits for Merge", open(worker("p", core.StatusIdle), forge.ChecksPassing, true, false), false, colLanding},
		{"checks failed", open(worker("x", core.StatusIdle), forge.ChecksFailing, false, false), false, colYou},
		{"open PR, failed", open(worker("y", core.StatusFailed), forge.ChecksPassing, true, false), false, colYou},
		{"open PR, card needs input", needs(open(worker("n", core.StatusIdle), forge.ChecksPassing, true, false), core.BriefNeedInput), false, colYou},
		{"open PR, card blocked", needs(open(worker("k", core.StatusIdle), forge.ChecksPassing, true, false), core.BriefNeedBlocked), false, colYou},
		{"open PR, brief needs input", briefNeeds(open(worker("e", core.StatusIdle), forge.ChecksPassing, true, false), core.BriefNeedInput), false, colYou},
		{"open PR, running", open(worker("u", core.StatusRunning), forge.ChecksPassing, true, false), false, colWorking},
		{"open PR, card working", working, false, colWorking},
		{"one repo's PR open, another to land", toLand, false, colYou},
		{"PRs open in two repos, can merge", bothOpen, false, colLanding},
		{"merged", worker("g", core.StatusMerged), false, colDone},
		{"marked done", done, false, colDone},
	}
	for _, c := range cases {
		if got := boardColumn(c.v, c.busy); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// twoOpen is a card in two repositories with a pull request open in each, both able to merge once
// their checks pass.
func twoOpen(checks string) core.ThreadView {
	v := worker("2", core.StatusIdle)
	for range 2 {
		pr := &forge.PR{State: forge.StateOpen, Checks: checks, Mergeable: checks == forge.ChecksPassing}
		v.Parts = append(v.Parts, core.PartView{Part: core.Part{PR: pr}, CanMerge: pr.Mergeable})
	}
	v.CanMerge = checks == forge.ChecksPassing
	return v
}

func TestReasonForSeveralRepos(t *testing.T) {
	ready, pending := twoOpen(forge.ChecksPassing), twoOpen(forge.ChecksPassing)
	pending.Parts[1].PR.Checks = forge.ChecksPending
	// In Your turn while one repository's changes are still the user's to land.
	toLand := twoOpen(forge.ChecksPassing)
	toLand.Parts[1].PR, toLand.CanOpenPR, toLand.CanMergeLocal = nil, true, true
	var got []string
	u := uitest.New(t, func(ctx *ui.Context) ui.Element {
		got = got[:0]
		for _, v := range []core.ThreadView{ready, pending} {
			r, _ := cardReason(ctx, v, colLanding)
			got = append(got, r)
		}
		r, _ := cardReason(ctx, toLand, colYou)
		got = append(got, r)
		return ui.Div()
	})
	defer u.Close()
	u.Settle()
	if len(got) != 3 || got[0] != "Ready to merge" || got[1] != "Waiting for checks" || got[2] != "Ready to merge" {
		t.Fatalf("%q", got)
	}
}

func TestReviewLinesKeepNeedsYou(t *testing.T) {
	v := worker("a", core.StatusIdle)
	v.Card = &core.CardState{Lead: "l", Phase: core.CardReview, Review: "Outcome.\n\n- ✓ one\n- ✓ two\n- ⚠ three\n\nNeeds you: pick A or B"}
	got := reviewLines(v)
	if len(got) != 3 || got[0] != "Outcome." || got[1] != "✓ one" || got[2] != "Needs you: pick A or B" {
		t.Fatalf("%q", got)
	}
}

func TestBriefLines(t *testing.T) {
	v := worker("a", core.StatusIdle)
	v.Brief = &core.Brief{Turn: "- one\n\n* two\n• three\n- four"}
	if got := briefLines(v); len(got) != 3 || got[0] != "one" || got[1] != "two" || got[2] != "three" {
		t.Fatalf("%q", got)
	}
}

func TestBoardShowsCardsAndAddsTasks(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	for _, key := range []string{"board-col-todo", "board-col-working", "board-col-you", "board-col-landing", "board-col-done",
		"card-a1f3c9d2-oauth", "card-c3d4e5f6-forms", "card-e1e2e3e4-readme"} {
		if !u.Has(key) {
			t.Errorf("no %s", key)
		}
	}
	if u.Has("rail-filter") {
		t.Error("the rail shows beside the board")
	}

	// The new-task box is a quiet line until the user writes in it; no folder to pick.
	if u.Has("board-add") || u.Has("board-repo") {
		t.Error("the new-task box is open before it is used")
	}
	u.Get("board-draft-area").Focus()
	u.Settle()
	if !u.Has("board-add") || !u.Has("board-attach") || !u.Has("board-mention") {
		t.Error("the focused new-task box has no buttons")
	}
	u.Type("Add a dark mode toggle to Settings")
	u.Press("Enter")
	// The task is added off the UI thread (App.run).
	var created []core.WorkerSpec
	for i := 0; i < 100 && len(created) == 0; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		f.mu.Lock()
		created = f.created
		f.mu.Unlock()
	}
	u.Settle()
	if u.Has("board-add") {
		t.Error("the new-task box stays open after adding the task")
	}
	// Clicked again it opens, and the Add button closes it too.
	u.Click("board-new-task")
	u.Settle()
	if !u.Has("board-add") {
		t.Fatal("the new-task box doesn't open when clicked")
	}
	u.Type("Second task")
	u.Settle()
	u.Click("board-add")
	u.Settle()
	if u.Has("board-add") {
		t.Error("the new-task box stays open after Add")
	}
	for i := 0; i < 100 && len(created) < 2; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		f.mu.Lock()
		created = f.created
		f.mu.Unlock()
	}
	created = created[:1]
	if len(created) != 1 || created[0].Prompt != "Add a dark mode toggle to Settings" || !created[0].FromUser || created[0].Repo != "" || len(created[0].Repos) != 0 {
		t.Fatalf("created %+v", created)
	}

	// A card with a lead opens over the board, with its review; one without opens its thread beside it.
	u.Click("card-c3d4e5f6-forms")
	u.Settle()
	if a.cardOpen.Peek() != "c3d4e5f6-forms" || !u.Has("card-view") || a.openID.Peek() != "" {
		t.Fatalf("card %q, thread %q", a.cardOpen.Peek(), a.openID.Peek())
	}
	a.closeCard()
	u.Settle()

	// A card in Done keeps its reply box: a message reopens it.
	for i := range f.threads {
		if th := &f.threads[i]; th.ID == "f0f0f0f0-gobump" {
			th.Card = &core.CardState{Lead: "lead-gobump", Phase: core.CardReview, Ask: "Bump Go to 1.27", Review: "Bumped."}
		}
	}
	a.setThreads(f.Threads())
	a.openCard("f0f0f0f0-gobump")
	u.Settle()
	if !u.Has("card-draft-f0f0f0f0-gobump-area") {
		t.Fatal("a merged card has no reply box")
	}
	u.Get("card-draft-f0f0f0f0-gobump-area").Focus()
	u.Type("Also bump golangci-lint")
	u.Press("Enter")
	for i := 0; i < 100 && !slices.Contains(f.sentTexts(), "Also bump golangci-lint"); i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(f.sentTexts(), "Also bump golangci-lint") {
		t.Fatalf("sent %q", f.sentTexts())
	}
	a.closeCard()
	u.Settle()
	u.Click("card-b1b2b3b4-paginate")
	u.Settle()
	if a.openID.Peek() != "b1b2b3b4-paginate" || a.cardOpen.Peek() != "" {
		t.Fatalf("thread %q, card %q", a.openID.Peek(), a.cardOpen.Peek())
	}
}

func TestCardPromptSettings(t *testing.T) {
	f := demoBackend()
	a := New(f)
	a.settingsTab = "models"
	a.settings.Set(true)
	u := uitest.New(t, a.Root, uitest.Size(1440, 1400))
	defer u.Close()
	u.Settle()
	saved := func() core.Settings {
		// Settings save a moment (600ms of real time) after the last change.
		for i := 0; i < 20; i++ {
			u.Advance(100 * time.Millisecond)
			time.Sleep(60 * time.Millisecond)
		}
		u.Settle()
		return f.Settings()
	}
	if u.Has("card-reviewer-prompt-reset") {
		t.Fatal("Reset shows for the default prompt")
	}
	u.Get("card-reviewer-prompt").Focus()
	u.Press("Ctrl+End")
	u.Type(" Be blunt.")
	s := saved()
	if !strings.HasSuffix(s.CardReviewPrompt, "Be blunt.") || !strings.HasPrefix(s.CardReviewPrompt, "You are Solo, reviewing") || s.CardBriefPrompt != "" {
		t.Fatalf("saved %q / %q", s.CardBriefPrompt, s.CardReviewPrompt)
	}
	u.Get("card-reviewer-prompt-reset").Focus()
	u.Press("Enter")
	if s := saved(); s.CardReviewPrompt != "" {
		t.Fatalf("after reset %q", s.CardReviewPrompt)
	}
}

// Done's cards clear one at a time or all at once, and what finishes later shows there again.
func TestBoardClearDone(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	for _, id := range []string{"f0f0f0f0-gobump", "f1f1f1f1-old", "f2f2f2f2-gone"} {
		if !u.Has("card-" + id) {
			t.Fatalf("no done card %s", id)
		}
	}
	saved := func(what string, ok func(core.Settings) bool) core.Settings {
		t.Helper()
		for i := 0; i < 100; i++ {
			if s := f.Settings(); ok(s) {
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s wasn't saved: %+v", what, f.Settings().BoardClearedCards)
		return core.Settings{}
	}

	// One card at a time: with the button under the pointer, then with Delete.
	if u.Has("card-clear-f2f2f2f2-gone") {
		t.Fatal("the clear button shows without the pointer on the card")
	}
	u.Get("card-f2f2f2f2-gone").Hover()
	u.Settle()
	u.Click("card-clear-f2f2f2f2-gone")
	u.Settle()
	u.Get("card-f1f1f1f1-old").Focus()
	u.Press("Delete")
	u.Settle()
	if u.Has("card-f2f2f2f2-gone") || u.Has("card-f1f1f1f1-old") || !u.Has("card-f0f0f0f0-gobump") {
		t.Fatal("clearing one card at a time")
	}
	s := saved("clearing cards", func(s core.Settings) bool { return len(s.BoardClearedCards) == 2 })
	if _, ok := s.BoardClearedCards["f1f1f1f1-old"]; !ok {
		t.Fatalf("cleared %v", s.BoardClearedCards)
	}

	// Then the rest of the column.
	u.Click("board-done-clear")
	u.Settle()
	if u.Has("card-f0f0f0f0-gobump") || u.Has("board-done-clear") {
		t.Fatal("the Done column wasn't cleared")
	}
	at := saved("clearing Done", func(s core.Settings) bool { return !s.BoardClearedAt.IsZero() && s.BoardClearedCards == nil }).BoardClearedAt

	// A card finished after the clear shows.
	f.mu.Lock()
	for i := range f.threads {
		if f.threads[i].ID == "f0f0f0f0-gobump" {
			f.threads[i].DoneAt = at.Add(time.Minute)
		}
	}
	f.mu.Unlock()
	a.threads.Set(f.Threads())
	u.Settle()
	if !u.Has("card-f0f0f0f0-gobump") || !u.Has("board-done-clear") {
		t.Fatal("a card finished after the clear doesn't show")
	}
}

// A card cleared on its own shows again when it finishes again (restored, then done).
func TestClearedFromBoard(t *testing.T) {
	th := worker("a", core.StatusMerged)
	th.DoneAt = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	s := core.Settings{BoardClearedCards: map[string]string{"a": th.DoneAt.Format(time.RFC3339Nano)}}
	if !clearedFromBoard(s, th) {
		t.Fatal("the cleared card shows")
	}
	th.DoneAt = th.DoneAt.Add(time.Hour)
	if clearedFromBoard(s, th) {
		t.Fatal("the card finished again but stays cleared")
	}
	if s.BoardClearedAt = th.DoneAt; !clearedFromBoard(s, th) {
		t.Fatal("clearing the column leaves it")
	}
}

// While Solo picks a new task's folders, the task shows in To do; if it can't be added, its words go
// back in the box.
func TestBoardAddingCard(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	wait := make(chan struct{})
	f.createWait = wait
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()

	u.Get("board-draft-area").Focus()
	u.Type("Fix the flaky login test @api")
	u.Settle()
	if !strings.Contains(u.Get("board-new-task").Text(), "api") {
		t.Errorf("the box doesn't say where the task goes: %q", u.Get("board-new-task").Text())
	}
	u.Press("Enter")
	u.Settle()
	if !u.Has("card-adding-1") || a.boardDraft.Peek() != "" {
		t.Fatalf("adding card %v, draft %q", u.Has("card-adding-1"), a.boardDraft.Peek())
	}
	f.mu.Lock()
	f.createErr = errors.New("no folders")
	f.mu.Unlock()
	close(wait)
	for i := 0; i < 100 && u.Has("card-adding-1"); i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		u.Settle()
	}
	if u.Has("card-adding-1") || a.boardDraft.Peek() != "Fix the flaky login test @api" {
		t.Fatalf("adding card %v, draft %q", u.Has("card-adding-1"), a.boardDraft.Peek())
	}
}

// At the foot of To do are the todos, which start as cards, and the usage limits.
func TestBoardTodosAndUsage(t *testing.T) {
	f := demoBackend()
	f.rate = demoLimits()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	if !u.Has("board-todos") || !u.Has("todo-t4") || !u.Has("board-usage") || !u.Has("usage-five_hour") {
		t.Fatal("no todos or usage in To do")
	}
	if !u.Has("board-usage-pace-five_hour") || !u.Has("board-usage-pace-seven_day") {
		t.Error("no pace ticks on the board's usage bars")
	}
	if u.Has("todo-start-t4") {
		t.Error("Start shows without the pointer on the todo")
	}
	u.Get("todo-t4").Hover()
	u.Settle()
	u.Click("todo-start-t4")
	var created []core.WorkerSpec
	var threads []string
	for i := 0; i < 100 && len(threads) == 0; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
		f.mu.Lock()
		created = f.created
		for _, td := range f.todos {
			if td.ID == "t4" {
				threads = td.Threads
			}
		}
		f.mu.Unlock()
	}
	if len(created) != 1 || created[0].Prompt != "Look into the slow dashboard query" || created[0].Repo != "" || len(threads) != 1 {
		t.Fatalf("created %+v, todo threads %v", created, threads)
	}
	u.Click("board-usage")
	u.Settle()
	if !a.usageOpen.Peek() {
		t.Error("the usage doesn't open the Usage page")
	}
}

// A card's builder waits while its lead plans or reviews; the card shows as at work, not finished.
func TestCardAtWorkShowsWorking(t *testing.T) {
	for _, inPlace := range []bool{false, true} {
		v := worker("a", core.StatusIdle)
		v.InPlace, v.CanMerge = inPlace, true
		v.Card = &core.CardState{Lead: "l", Phase: core.CardPlanning}
		if got := shownStatus(v); got != core.StatusRunning {
			t.Errorf("in place %v: shown %q", inPlace, got)
		}
		if got := statusLabel(v); got != "Working" {
			t.Errorf("in place %v: label %q", inPlace, got)
		}
		v.Card.Phase = core.CardReview
		if got := shownStatus(v); got == core.StatusRunning {
			t.Errorf("in place %v: a reviewed card shows as working", inPlace)
		}
	}
}

// A card's review keeps the builder's screenshots once the user replies: while the reply is worked on,
// the card shows its last review with them, one shown in the review and one under it.
func TestCardKeepsReviewShotsOnReply(t *testing.T) {
	f := demoBackend()
	a, u := newUI(t, f)
	boardDemo(a, f)
	const id = "c3d4e5f6-forms"
	dir := t.TempDir()
	before := sampleScreenshot(dir, color.RGBA{230, 90, 90, 255})
	after := sampleScreenshot(dir, color.RGBA{47, 214, 193, 255})
	card := func(edit func(th *core.ThreadView)) {
		for i := range f.threads {
			if th := &f.threads[i]; th.ID == id {
				cs := *th.Card // a new card each time, as core sends it, so the view sees the change
				th.Card = &cs
				edit(th)
			}
		}
		a.setThreads(f.Threads())
	}
	card(func(th *core.ThreadView) {
		th.Card.Review = "The email field no longer covers Save:\n\n![Settings after](" + core.ImageDest(after) + ")"
		th.Card.Shots = []core.CardShot{{Path: before, Alt: "Settings before"}, {Path: after, Alt: "Settings after"}}
	})
	a.openCard(id)
	shown := func(when string) {
		t.Helper()
		u.WaitFor("the screenshots "+when, func() bool {
			return u.HasRole(access.RoleButton, "View Settings before") && u.HasRole(access.RoleButton, "View Settings after")
		})
	}
	shown("with the review")

	u.Get("card-draft-" + id + "-area").Focus()
	u.Type("Make Save wider too")
	u.Press("Enter")
	for i := 0; i < 100 && !slices.Contains(f.sentTexts(), "Make Save wider too"); i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	// As core.cardReply leaves the card: the reply is the ask, its lead is at work, and the last review
	// keeps its screenshots.
	card(func(th *core.ThreadView) {
		th.Card.Ask, th.Card.AskAt, th.Card.Phase = "Make Save wider too", time.Now(), core.CardReplying
	})
	u.Settle()
	if v, _ := a.thread(id); !u.Has("card-view") || !v.Card.CardWorking() || !u.HasName("Solo's last review") {
		t.Fatal("the card isn't open and at work, with its last review")
	}
	shown("after the reply")
}

// settleSlide runs the clock until the panel's slide has finished: each step waits on a real timer.
func settleSlide(a *App, u *uitest.UI) {
	for i := 0; i < 100 && a.animStop != nil; i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	u.Settle()
}

// On the board, the title bar's chat button opens Solo's chat in the thread panel's place, beside the
// board, which stays in view. A message sent there reaches Solo. The chat and a thread replace each
// other in the panel without sliding it, and the button, Escape, or leaving the board close the chat.
func TestBoardSlidesOutSoloChat(t *testing.T) {
	const thread = "a1f3c9d2-oauth"
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	if u.Has("orch-draft-area") || !u.Has("board-solo-toggle") {
		t.Fatalf("on the board: composer %v, chat button %v", u.Has("orch-draft-area"), u.Has("board-solo-toggle"))
	}
	if u.Has("board-solo-waiting") {
		t.Error("the chat button says Solo waits for an answer while it doesn't")
	}

	u.Click("board-solo-toggle")
	settleSlide(a, u)
	if !a.boardSolo.Peek() || a.panelAnim.Peek() != 1 || !u.Has("board-solo") || !u.Has("orch-draft-area") {
		t.Fatalf("the chat doesn't slide out: open %v, slide %v, composer %v", a.boardSolo.Peek(), a.panelAnim.Peek(), u.Has("orch-draft-area"))
	}
	if !u.Get("board-solo-toggle").Checked() {
		t.Error("the chat button isn't pressed while the chat is out")
	}
	for _, key := range []string{"board-col-todo", "board-col-working", "board-col-you", "board-col-landing", "board-col-done"} {
		if !u.Has(key) {
			t.Errorf("no %s beside Solo's chat", key)
		}
	}
	// The board shows the cards to land in its columns, so Solo's chat has no merge pill there.
	if u.Has("merge-pill") {
		t.Error("Solo's chat on the board shows the merge pill")
	}
	if !u.Get("orch-draft-area").Focused() {
		t.Error("the chat opens without the keyboard in its composer")
	}
	u.Type("Start on the billing flake")
	u.Press("Enter")
	for i := 0; i < 100 && !slices.Contains(f.sentTexts(), "Start on the billing flake"); i++ {
		u.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(f.sentTexts(), "Start on the billing flake") {
		t.Fatalf("sent %q", f.sentTexts())
	}

	// A thread takes the chat's place in the panel, which stays open rather than sliding out and in.
	a.openThread(thread, "conversation")
	if a.panelAnim.Peek() != 1 {
		t.Errorf("the panel slides as a thread replaces the chat: %v", a.panelAnim.Peek())
	}
	settleSlide(a, u)
	if a.boardSolo.Peek() || u.Has("orch-draft-area") || u.Has("board-solo") || !u.Has("thread-panel-"+thread) {
		t.Fatalf("a thread doesn't replace the chat: chat open %v, composer %v, thread %v",
			a.boardSolo.Peek(), u.Has("orch-draft-area"), u.Has("thread-panel-"+thread))
	}
	if u.Get("board-solo-toggle").Checked() {
		t.Error("the chat button stays pressed after a thread replaced the chat")
	}

	// And the chat takes the thread's place, closing it.
	u.Click("board-solo-toggle")
	if a.panelAnim.Peek() != 1 {
		t.Errorf("the panel slides as the chat replaces a thread: %v", a.panelAnim.Peek())
	}
	settleSlide(a, u)
	if a.openID.Peek() != "" || !a.boardSolo.Peek() || !u.Has("orch-draft-area") || u.Has("thread-panel-"+thread) {
		t.Fatalf("the chat doesn't replace the thread: thread %q, chat open %v, composer %v",
			a.openID.Peek(), a.boardSolo.Peek(), u.Has("orch-draft-area"))
	}

	u.Click("board-solo-toggle")
	settleSlide(a, u)
	if a.boardSolo.Peek() || a.panelAnim.Peek() != 0 || u.Has("orch-draft-area") || u.Has("board-solo") {
		t.Fatalf("the chat doesn't slide away: open %v, slide %v, composer %v", a.boardSolo.Peek(), a.panelAnim.Peek(), u.Has("orch-draft-area"))
	}

	// Escape in the chat slides it away too, from anything but a text field, which takes Escape to
	// let go of the keyboard (as in the thread panel). The pointer moves off the chat button first,
	// whose tooltip Escape would hide instead.
	u.Click("board-solo-toggle")
	settleSlide(a, u)
	u.Get("board-col-todo").Hover()
	u.Get("orch-draft-attach").Focus()
	u.Settle()
	u.Press("Escape")
	settleSlide(a, u)
	if a.boardSolo.Peek() || u.Has("orch-draft-area") {
		t.Fatal("Escape in the chat doesn't shut it")
	}

	// Waiting for the user, Solo marks the button while the chat is shut.
	f.mu.Lock()
	for i := range f.threads {
		if th := &f.threads[i]; th.ID == core.OrchestratorID {
			th.Status = core.StatusWaiting
		}
	}
	f.mu.Unlock()
	a.setThreads(f.Threads())
	u.Settle()
	if !u.Has("board-solo-waiting") {
		t.Error("the chat button doesn't say Solo waits for an answer")
	}

	// Leaving the board closes the chat and its panel, so the next board starts without them.
	u.Click("board-solo-toggle")
	settleSlide(a, u)
	if u.Has("board-solo-waiting") {
		t.Error("the waiting dot stays while the chat is out")
	}
	cfg := a.cfg.Peek()
	cfg.Board = false
	a.cfg.Set(cfg)
	u.Settle()
	if a.boardSolo.Peek() || a.panelAnim.Peek() != 0 || u.Has("board-solo-toggle") {
		t.Errorf("leaving the board keeps the chat: open %v, panel %v, button %v", a.boardSolo.Peek(), a.panelAnim.Peek(), u.Has("board-solo-toggle"))
	}
}

// A compact window has no room for the panel beside the board, so Solo's chat opens in a drawer from
// the right. A thread and the chat still replace each other.
func TestCompactBoardOpensSoloChatInDrawer(t *testing.T) {
	const thread = "c3d4e5f6-forms"
	f := demoBackend()
	a, u := newPhoneUIWith(t, f, func(a *App) { boardDemo(a, f) })
	if u.Has("orch-draft-area") || !u.Has("board-solo-toggle") {
		t.Fatalf("on a phone's board: composer %v, chat button %v", u.Has("orch-draft-area"), u.Has("board-solo-toggle"))
	}
	u.Click("board-solo-toggle")
	settleSlide(a, u)
	if !u.Has("board-solo-drawer") || !u.Has("orch-draft-area") || u.Has("merge-pill") {
		t.Fatalf("the chat button opens no drawer: drawer %v, composer %v, merge pill %v",
			u.Has("board-solo-drawer"), u.Has("orch-draft-area"), u.Has("merge-pill"))
	}
	u.Click("board-solo-close")
	settleSlide(a, u)
	if a.boardSolo.Peek() || u.Has("board-solo-drawer") || u.Has("orch-draft-area") {
		t.Fatal("the drawer's close button doesn't shut it")
	}

	// Opening a thread closes the drawer, and opening the chat closes the thread.
	u.Click("board-solo-toggle")
	settleSlide(a, u)
	a.openThread(thread, "conversation")
	settleSlide(a, u)
	if a.boardSolo.Peek() || u.Has("board-solo-drawer") || !u.Has("thread-panel-"+thread) {
		t.Fatalf("a thread doesn't close the drawer: chat open %v, drawer %v, thread %v",
			a.boardSolo.Peek(), u.Has("board-solo-drawer"), u.Has("thread-panel-"+thread))
	}
	a.setBoardSolo(true)
	settleSlide(a, u)
	if a.openID.Peek() != "" || !u.Has("board-solo-drawer") || u.Has("thread-panel-"+thread) {
		t.Fatalf("the chat doesn't close the thread: thread %q, drawer %v", a.openID.Peek(), u.Has("board-solo-drawer"))
	}
}

// A card collapses to one line from its chevron, without opening, stays collapsed across a restart,
// expands again, and opens with a click while collapsed.
func TestBoardCollapseCard(t *testing.T) {
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	u.Settle()
	const id = "c3d4e5f6-forms"
	saved := func(what string, ok func(core.Settings) bool) {
		t.Helper()
		for i := 0; i < 100; i++ {
			if ok(f.Settings()) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s wasn't saved: %v", what, f.Settings().BoardCollapsed)
	}
	body := "Validation messages" // in the lead's review, in the card's body
	shows := func() bool { return strings.Contains(u.Get("card-"+id).Text(), body) }
	if !shows() {
		t.Fatalf("the card shows no %q: %q", body, u.Get("card-"+id).Text())
	}
	tall := u.Get("card-" + id).Bounds().H
	// Where the title and the chevron sit in the card, which folding mustn't move.
	place := func() (title, fold float32) {
		card := u.Get("card-" + id).Bounds().Y
		return u.Get("card-title-"+id).Bounds().Y - card, u.Get("card-fold-"+id).Bounds().Y - card
	}
	title, fold := place()
	if f := u.Get("card-fold-" + id).Bounds(); math.Abs(float64(title+cardTitleLine/2-(f.Y-u.Get("card-"+id).Bounds().Y+f.H/2))) > 1 {
		t.Fatalf("the chevron isn't centered on the title's first line: title at %v, chevron at %v (%vpx)", title, fold, f.H)
	}

	u.Click("card-fold-" + id)
	u.Settle()
	if ct, cf := place(); math.Abs(float64(ct-title)) > 0.5 || math.Abs(float64(cf-fold)) > 0.5 {
		t.Fatalf("folding moved the title from %v to %v and the chevron from %v to %v", title, ct, fold, cf)
	}
	if a.cardOpen.Peek() != "" || a.openID.Peek() != "" {
		t.Fatal("the chevron opened the card")
	}
	if h := u.Get("card-" + id).Bounds().H; h > 36 || h >= tall {
		t.Fatalf("the collapsed card is %vpx tall (was %v)", h, tall)
	}
	if shows() {
		t.Fatal("the collapsed card still shows its body")
	}
	saved("collapsing", func(s core.Settings) bool { return slices.Equal(s.BoardCollapsed, []string{id}) })

	u.Click("card-fold-" + id)
	u.Settle()
	if !shows() || a.openID.Peek() != "" || a.cardOpen.Peek() != "" {
		t.Fatal("the card doesn't expand, or opened")
	}
	saved("expanding", func(s core.Settings) bool { return len(s.BoardCollapsed) == 0 })

	// Collapsed, a click still opens it.
	u.Click("card-fold-" + id)
	u.Settle()
	u.Click("card-" + id)
	u.Settle()
	if a.cardOpen.Peek() != id {
		t.Fatal("a click on the collapsed card doesn't open it")
	}
	saved("collapsing again", func(s core.Settings) bool { return slices.Equal(s.BoardCollapsed, []string{id}) })
	u.Close()

	// A restart keeps it collapsed.
	b := New(f)
	b.cfg.Set(f.Settings())
	b.setThreads(f.Threads())
	v := uitest.New(t, b.Root, uitest.Size(1440, 900))
	defer v.Close()
	if v.Settle(); v.Get("card-"+id).Bounds().H > 36 || strings.Contains(v.Get("card-"+id).Text(), body) {
		t.Fatal("the card isn't collapsed after a restart")
	}
}

// A column's scrollbar, drawn over its content, never covers the cards: they end a track's width
// inside the scroller.
func TestBoardScrollbarClearsCards(t *testing.T) {
	f := demoBackend()
	manyWorking(f)
	a := New(f)
	boardDemo(a, f)
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	sc := u.Get("board-scroll-" + colWorking).Bounds()
	n, below := 0, false
	for _, th := range f.Threads() {
		key := "card-" + th.ID
		if !th.IsWorker || boardColumn(th, false) != colWorking || !u.Has(key) {
			continue
		}
		r := u.Get(key).Bounds()
		n++
		below = below || r.Y+r.H > sc.Y+sc.H
		if gap := sc.X + sc.W - (r.X + r.W); gap < boardScrollGutter {
			t.Errorf("%s ends %vpx inside its scroller, under the scrollbar", key, gap)
		}
	}
	if n < 2 || !below {
		t.Fatalf("the Working column doesn't overflow (%d cards)", n)
	}
}

// TestCardViewPRs checks the open card's header: one status that agrees with the checks, and a link to
// its PR, or a menu of them for a card in several repositories.
func TestCardViewPRs(t *testing.T) {
	defer func(f func(*ui.Context, string) error) { openURL = f }(openURL)
	var urls []string
	openURL = func(_ *ui.Context, url string) error { urls = append(urls, url); return nil }

	const id = "c3d4e5f6-forms"
	const url = "https://github.com/acme/web/pull/600"
	f := demoBackend()
	a := New(f)
	boardDemo(a, f)
	setThread(f, id, func(th *core.ThreadView) {
		th.Forge, th.CanOpenPR, th.CanMerge, th.CanMergeLocal = forge.GitHub, false, true, false
		th.PR = &forge.PR{Kind: forge.GitHub, Number: 600, URL: url, State: forge.StateOpen,
			Checks: forge.ChecksPending, Counts: forge.CheckCounts{Total: 6, Passed: 4, Pending: 2}}
		th.Parts = []core.PartView{{Part: core.Part{Repo: th.RepoPath, Branch: th.Branch, PR: th.PR},
			Name: "web", Changed: th.Changed, Forge: forge.GitHub, CanMerge: true}}
	})
	a.setThreads(f.Threads())
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	if got := u.Get("card-" + id).Text(); !strings.Contains(got, "Waiting for checks") || strings.Contains(got, "Ready to merge") {
		t.Errorf("the board card says %q", got)
	}
	a.openCard(id)
	u.Settle()
	if !u.Has("card-view") {
		t.Fatal("the card doesn't open")
	}
	head := u.Get("card-view").Text()
	if !strings.Contains(head, "Waiting for checks") || strings.Contains(head, "Ready to merge") {
		t.Errorf("the card view says %q", head)
	}
	u.Click("card-view-pr-" + id)
	u.Settle()
	if len(urls) != 1 || urls[0] != url {
		t.Fatalf("opened %q, want %q", urls, url)
	}
	a.closeCard()
	u.Settle()

	// A card in three repositories offers each one's PR.
	urls = nil
	prCardDemo(a, f)
	a.openCard(prCardID)
	u.Settle()
	if head := u.Get("card-view").Text(); !strings.Contains(head, "Waiting for checks") || strings.Contains(head, "Ready to merge") {
		t.Errorf("the card view says %q", head)
	}
	u.Click("card-view-prs-" + prCardID)
	u.Settle()
	for _, name := range []string{"client #88", "api #142", "db #31"} {
		if !u.HasRole(access.RoleMenuItem, name) {
			t.Errorf("the PR menu has no %q", name)
		}
	}
	u.ByRole(access.RoleMenuItem, "api #142").Click()
	u.Settle()
	if len(urls) != 1 || urls[0] != "https://github.com/acme/api/pull/142" {
		t.Fatalf("opened %q", urls)
	}
}
