package gui

// Updates: Solo looks for a newer release whenever its window comes to the front (internal/update
// does it in the background, at most every few minutes). On Windows, the newer release downloads
// itself, and a "Restart to update" button in the title bar installs it; elsewhere the button says a
// newer Solo is out and opens its release page, since an AppImage is updated by its manager.

import (
	"fmt"

	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
)

// watchUpdates follows Updates' state, and makes the first check. Call it once, on the UI thread.
func (a *App) watchUpdates(post func(func())) {
	u := a.Updates
	if u == nil {
		return
	}
	a.update.Set(u.State())
	a.unsubUpdates = u.Subscribe(func() {
		s := u.State()
		post(func() { a.update.Set(s) })
	})
	u.Check()
}

// updateButton is the title bar's word of a newer Solo, nil while there is none.
func (a *App) updateButton(ctx *ui.Context) ui.Element {
	s := a.update.Get()
	if s.Version == "" {
		return nil
	}
	compact := isCompact(ctx)
	if !s.Ready {
		tip := fmt.Sprintf("Solo %s is out. Open its release page to get it, or update Solo with your AppImage manager, such as Gear Lever.", s.Version)
		open := func() { _ = openURL(ctx, s.URL) }
		if compact {
			return ui.IconButton(icons.CircleArrowUp).Ghost().Label("Update available").Tooltip(tip).Key("update").OnClick(open)
		}
		return ui.Button("Update available").Icon(icons.CircleArrowUp).Ghost().Small().Tooltip(tip).Key("update").OnClick(open)
	}
	busy := a.updating.Get()
	tip := fmt.Sprintf("Solo %s is downloaded. Restarting installs it.", s.Version)
	if compact {
		return ui.IconButton(icons.CircleArrowUp).Ghost().Label("Restart to update").Tooltip(tip).Disabled(busy).Key("update").
			OnClick(a.restartToUpdate)
	}
	label := "Restart to update"
	if busy {
		label = "Updating…"
	}
	return ui.Button(label).Icon(icons.CircleArrowUp).Secondary().Small().Tooltip(tip).Disabled(busy).Key("update").
		OnClick(a.restartToUpdate)
}

// restartToUpdate installs the downloaded update and restarts Solo, first asking when threads are
// working, which the restart stops.
func (a *App) restartToUpdate() {
	working := false
	for _, th := range a.threads.Peek() {
		if th.InTurn || th.Status == core.StatusRunning {
			working = true
			break
		}
	}
	if !working {
		a.installUpdate()
		return
	}
	body := "Threads that are working stop, and carry on where they were when Solo opens again."
	if a.cfg.Peek().NoResumeAfterRestart {
		body = "Threads that are working stop. Solo won't carry them on when it opens again: Settings › General turns that on."
	}
	a.confirm.Set(&confirmation{title: fmt.Sprintf("Restart to update to Solo %s?", a.update.Peek().Version), body: body,
		action: "Restart", safe: true, run: a.installUpdate})
}

// installUpdate installs the update off the UI thread, then quits so the new Solo can open.
func (a *App) installUpdate() {
	if a.Updates == nil || a.updating.Peek() {
		return
	}
	a.updating.Set(true)
	go func() {
		err := a.Updates.Install()
		a.post(func() {
			if err != nil {
				a.updating.Set(false)
				a.toast(ui.ToastError, "Couldn't update Solo", err.Error())
				return
			}
			if a.QuitApp != nil {
				a.QuitApp()
			}
		})
	}()
}
