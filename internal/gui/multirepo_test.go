package gui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/jamb/ui"
	"github.com/tyler-builds/jamb/ui/uitest"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/forge"
)

// multiRepoCard makes prCardDemo's card one in three GitLab repositories with an MR open in each, in
// review, then as state says: "merged", the client's MR merged (its branch still differs from where it
// started, but core offers nothing more to land there); "mixed", the db's changes with no MR yet.
func multiRepoCard(a *App, f *fakeBackend, state string) {
	prCardDemo(a, f)
	setThread(f, prCardID, func(th *core.ThreadView) {
		th.UpdatedAt = time.Now() // the newest: first in its column
		th.CanOpenPR, th.CanMerge, th.CanMergeLocal = false, false, false
		for i := range th.Parts {
			p := &th.Parts[i]
			p.Forge, p.CanOpenPR, p.CanMerge, p.CanMergeLocal = forge.GitLab, false, false, false
			p.PR = &forge.PR{Kind: forge.GitLab, Number: 40 + i, URL: fmt.Sprintf("https://gitlab.com/acme/%s/-/merge_requests/%d", p.Name, 40+i),
				State: forge.StateOpen, Checks: forge.ChecksPassing, Counts: forge.CheckCounts{Total: 3, Passed: 3}, Blocked: "waiting for review"}
		}
		switch state {
		case "merged":
			th.Parts[0].PR.State, th.Parts[0].PR.Blocked = forge.StateMerged, ""
		case "mixed":
			db := &th.Parts[2]
			db.PR, db.CanOpenPR, db.CanMergeLocal = nil, true, true
			th.CanOpenPR, th.CanMergeLocal = true, true
		}
		th.Card.Review = "The usage report is in: the endpoint in api, the `tenant_usage` table in db, and a page in the client.\n\n" +
			"- ✓ The migration is reversible\n- ✓ The client's MR merged; api's and db's are in review"
	})
	a.setThreads(f.Threads())
}

func cardThread(f *fakeBackend) core.ThreadView {
	for _, th := range f.Threads() {
		if th.ID == prCardID {
			return th
		}
	}
	return core.ThreadView{}
}

// boardCardText is the board card's text, with the board open.
func boardCardText(t *testing.T, a *App) string {
	t.Helper()
	u := uitest.New(t, a.Root, uitest.Size(1440, 900))
	defer u.Close()
	u.Settle()
	return u.Get("card-" + prCardID).Text()
}

// One of three repositories' MRs merged and the other two are in review: the card is on its way in,
// in review, with nothing to open.
func TestMultiRepoCardOneMerged(t *testing.T) {
	f := demoBackend()
	a := New(f)
	multiRepoCard(a, f, "merged")
	th := cardThread(f)
	if got := boardColumn(th, false); got != colLanding {
		t.Errorf("column %s", got)
	}
	if needsUser(th) {
		t.Error("needs the user")
	}
	if got := shownStatus(th); got != statusInReview {
		t.Errorf("status %s", got)
	}
	got := boardCardText(t, a)
	if !strings.Contains(got, "In review") || strings.Contains(got, "Open") || strings.Contains(got, "Ready to merge") {
		t.Errorf("the card says %q", got)
	}
}

// Two repositories' MRs in review and the third's changes with none yet: the card waits on the user to
// open it, and every sign says so, not "In review" beside "Ready to merge".
func TestMultiRepoCardOneToOpen(t *testing.T) {
	f := demoBackend()
	a := New(f)
	multiRepoCard(a, f, "mixed")
	th := cardThread(f)
	if got := boardColumn(th, false); got != colYou {
		t.Errorf("column %s", got)
	}
	if !needsUser(th) {
		t.Error("doesn't need the user")
	}
	if got := shownStatus(th); got != core.StatusIdle {
		t.Errorf("status %s (%s)", got, statusMeaning(got))
	}
	var reason string
	u := uitest.New(t, func(ctx *ui.Context) ui.Element { reason, _ = cardReason(ctx, th, colYou); return ui.Div() })
	u.Settle()
	u.Close()
	if reason != "1 MR to open" {
		t.Errorf("reason %q", reason)
	}
	got := boardCardText(t, a)
	if !strings.Contains(got, "1 MR to open") || !strings.Contains(got, "Open 1 MR") || strings.Contains(got, "Ready to merge") || strings.Contains(got, "In review") {
		t.Errorf("the card says %q", got)
	}
	// Checks still running on the open ones don't hide what the user has to do.
	th.Parts[1].PR.Checks = forge.ChecksPending
	if got := shownStatus(th); got != core.StatusIdle {
		t.Errorf("checks running: status %s", got)
	}
}

// Every repository's changes in an open pull request: on its way in. Off the board, a thread waits on
// the user only for a Merge it can take now and won't take itself: auto-merge counts per repository,
// as it does for a thread in one.
func TestMultiRepoAutoMergePerPart(t *testing.T) {
	th := twoOpen(forge.ChecksPassing)
	if !needsUser(th) {
		t.Error("mergeable, auto-merge off: doesn't need the user")
	}
	for i := range th.Parts {
		th.Parts[i].PR.AutoMerge = true
	}
	if needsUser(th) {
		t.Error("auto-merge on in both: needs the user")
	}
	if got := boardColumn(th, false); got != colLanding {
		t.Errorf("auto-merge on in both: column %s", got)
	}
	var reason string
	u := uitest.New(t, func(ctx *ui.Context) ui.Element { reason, _ = cardReason(ctx, th, colLanding); return ui.Div() })
	u.Settle()
	u.Close()
	if reason == "Ready to merge" {
		t.Errorf("auto-merge on in both: reason %q", reason)
	}
	th.Parts[1].PR.AutoMerge = false
	if !needsUser(th) {
		t.Error("auto-merge off in one: doesn't need the user")
	}
	// Not able to merge yet (in review): on its way in, nothing the user can do.
	th = twoOpen(forge.ChecksPassing)
	for i := range th.Parts {
		th.Parts[i].PR.Mergeable, th.Parts[i].CanMerge = false, false
	}
	th.CanMerge = false
	if needsUser(th) || boardColumn(th, false) != colLanding {
		t.Errorf("in review: needs the user %t, column %s", needsUser(th), boardColumn(th, false))
	}
}
