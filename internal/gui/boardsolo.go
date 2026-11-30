package gui

import (
	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
)

// boardSoloToggle is the title bar's button, on the board, that opens Solo's chat in the thread
// panel's place and closes it. While the chat is shut and Solo waits for the user's answer, a dot on it
// says so.
func (a *App) boardSoloToggle(ctx *ui.Context) ui.Element {
	t := ctx.Theme()
	open := a.boardSolo.Get()
	label := "Chat with Solo"
	if open {
		label = "Hide Solo's chat"
	}
	v, _ := a.thread(core.OrchestratorID)
	waiting := !open && v.Status == core.StatusWaiting
	name := label
	if waiting {
		name = label + ": Solo is waiting for your answer"
	}
	btn := ui.IconButton(icons.MessageSquare).Ghost().Label(name).Tooltip(label).AccessChecked(open).
		Key("board-solo-toggle").OnClick(func() { a.setBoardSolo(!a.boardSolo.Peek()) })
	if !isCompact(ctx) {
		btn = btn.Small() // as the wide title bar's other buttons are
	}
	if open {
		// Pressed while the chat is out, as a toggle group's chosen option is.
		btn = btn.Styles(ui.ButtonStyle{
			Root:      ui.Style{Background: t.SurfaceActive},
			RootHover: ui.Style{Background: t.SurfaceActive},
		})
	}
	wrap := ui.Div().Shrink(0).Child(btn)
	if waiting {
		wrap = wrap.Child(ui.Div().Absolute().Top(3).Right(3).Width(ui.Px(7)).Height(ui.Px(7)).Radius(3.5).
			Background(t.Warning).AccessHidden().Key("board-solo-waiting"))
	}
	return wrap
}

// setBoardSolo opens Solo's chat on the board (on) or closes it (off). In a wide window it takes the
// thread panel's place: it replaces an open thread there without a slide, or slides in as a thread
// does, and slides back out when closed. In a compact window it is a drawer, and an open thread closes.
// Opened, it takes the keyboard to Solo's composer, except on a touch screen, where that would raise
// the keyboard unasked.
func (a *App) setBoardSolo(on bool) {
	if on {
		a.openID.Set("") // one or the other: the chat replaces the thread
		a.boardSolo.Set(true)
		focus := func() {
			if !a.Touch {
				a.orchFocus.Focus()
			}
		}
		if a.compact {
			a.snapPanel(1) // the drawer has its own slide; the panel is ready if the window widens
			focus()
		} else {
			// The panel is built anew when its slide ends, so the composer is focused then.
			a.animatePanel(1, focus)
		}
		return
	}
	if a.compact || a.openID.Peek() != "" {
		a.boardSolo.Set(false)
		if a.openID.Peek() == "" {
			a.snapPanel(0)
		}
		return
	}
	a.animatePanel(0, func() { a.boardSolo.Set(false) })
}

// resetBoardSolo closes Solo's chat on the board at once, with no slide, and the panel with it unless
// a thread is in it.
func (a *App) resetBoardSolo() {
	a.boardSolo.Set(false)
	if a.openID.Peek() == "" {
		a.snapPanel(0)
	}
}

// boardWatch follows the board's switch (reading it re-runs this when it changes) and draws nothing.
// Switched off, it closes Solo's chat, so the next board starts without it; switched on, it closes the
// merge pill's list, which the board doesn't show. Both after the render, as a render sets no signals.
func (a *App) boardWatch(ctx *ui.Context) ui.Element {
	if a.cfg.Get().Board {
		if a.pillOpen.Peek() {
			ctx.Post(func() { a.pillOpen.Set(false) })
		}
	} else if a.boardSolo.Peek() {
		ctx.Post(a.resetBoardSolo)
	}
	return ui.Div()
}

// boardSoloDrawerWidth is the width of the drawer that holds Solo's chat over a compact window's
// board, for a window w wide: a strip of the board stays in view beside it.
func boardSoloDrawerWidth(w float32) float32 { return min(420, w-44) }

// boardSoloDrawer is Solo's chat over the board in a compact window: a drawer from the right, as
// such a window has no room for the thread panel beside the board. It is nil unless the board is on
// and the chat open.
func (a *App) boardSoloDrawer(ctx *ui.Context) ui.Element {
	if !a.cfg.Get().Board || !a.boardSolo.Get() || !isCompact(ctx) {
		return nil
	}
	t := ctx.Theme()
	shut := func() { a.setBoardSolo(false) }
	head := ui.Div().Row().Align(ui.Center).Gap(space2).PaddingLeft(space3).PaddingRight(space1).Height(ui.Px(48)).Shrink(0).
		BorderEdges(ui.Edges{Bottom: 1}, t.Border).
		Child(brandMark(20)).
		Child(ui.Text("Solo").FontSize(14).Semibold().NoWrap().Grow(1)).
		Child(ui.IconButton(icons.X).Ghost().Label("Hide Solo's chat").Key("board-solo-close").OnClick(shut))
	body := ui.Div().Column().Size(ui.Full, ui.Full).Background(t.Background).
		Child(head).
		Child(ui.Div().Column().Grow(1).MinHeight(ui.Px(0)).Child(ui.Component(a.orchestratorView)))
	winW, _ := ctx.WindowSize()
	none := ui.All(0.01) // a style's zero is "unset", as in threadsDrawer
	d := ui.Drawer("Solo", body).Side(ui.DrawerRight).Width(ui.Px(boardSoloDrawerWidth(winW))).OnClose(shut).
		Styles(ui.DrawerStyle{
			Panel: ui.Style{Padding: none, Gap: 0.01, Background: t.Background},
			Title: ui.Style{Height: ui.Px(0), OverflowX: ui.OverflowHidden, OverflowY: ui.OverflowHidden}, // the head names it
			Body:  ui.Style{Grow: 1},
		}).Key("board-solo-drawer")
	if !a.Touch {
		d = d.InitialFocus(a.orchFocus)
	}
	return d
}
