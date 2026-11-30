package gui

import (
	"github.com/tyler-builds/jamb/access"
	"github.com/tyler-builds/jamb/icons"
	"github.com/tyler-builds/jamb/input"
	"github.com/tyler-builds/jamb/ui"

	"github.com/tyler-builds/solo/internal/core"
)

// boardSoloToggle is the title bar's button, on the board, that slides Solo's chat out beside the
// board and back. While the chat is shut and Solo waits for the user's answer, a dot on it says so.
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

// setBoardSolo slides Solo's chat out beside the board (on) or back (off). Opened, it takes the
// keyboard to Solo's composer, except on a touch screen, where that would raise the keyboard unasked.
func (a *App) setBoardSolo(on bool) {
	a.boardSolo.Set(on)
	if on {
		a.ease(a.soloAnim, &a.soloStop, 1, nil)
		if !a.Touch {
			a.orchFocus.Focus()
		}
		return
	}
	if a.compact {
		// The drawer goes at once; it has its own way out.
		a.resetBoardSolo()
		return
	}
	a.ease(a.soloAnim, &a.soloStop, 0, nil)
}

// resetBoardSolo shuts Solo's chat beside the board at once, with no animation.
func (a *App) resetBoardSolo() {
	if a.soloStop != nil {
		a.soloStop()
		a.soloStop = nil
	}
	a.soloAnim.Set(0)
	a.boardSolo.Set(false)
}

// boardSoloWidth is the width of Solo's panel beside the board, its padding included: a fixed width
// that leaves the board most of the window.
func boardSoloWidth(ctx *ui.Context) float32 {
	w, _ := ctx.WindowSize()
	return min(440, max(340, w*0.32))
}

// boardSoloDrawerWidth is the width of the drawer that holds Solo's chat over a compact window's
// board, for a window w wide: a strip of the board stays in view beside it.
func boardSoloDrawerWidth(w float32) float32 { return min(420, w-44) }

// boardSoloPanel is Solo's chat at the right of the board in a wide window, or nil while it is shut.
// It slides in from the window's right edge: its box grows while the chat inside keeps its final
// width, clipped, so the text doesn't reflow, and fades in as it arrives.
func (a *App) boardSoloPanel(ctx *ui.Context) ui.Element {
	anim := a.soloAnim.Get()
	if anim <= 0 {
		return nil
	}
	w := boardSoloWidth(ctx)
	panel := ui.Div().Column().Width(ui.Px(w)).Height(ui.Full).Shrink(0).Opacity(anim).
		PaddingBottom(space2).PaddingRight(space2).
		OnKeyDown(func(e *ui.KeyEvent) {
			if e.Key == input.KeyEscape {
				e.StopPropagation()
				a.setBoardSolo(false)
			}
		}).
		Child(inset(ctx, ui.Component(a.orchestratorView)))
	return ui.Div().Width(ui.Px(w * anim)).Height(ui.Full).Shrink(0).ClipContent().
		Role(access.RoleGroup).Label("Solo").Key("board-solo").
		Child(panel)
}

// boardSoloDrawer is Solo's chat over the board in a compact window: a drawer from the right, which
// has no room beside the board for it. It is nil unless the board is on and the chat open. With the
// board switched off, it also shuts the chat, so the next board starts without it: after the render,
// as a render sets no signals.
func (a *App) boardSoloDrawer(ctx *ui.Context) ui.Element {
	if !a.cfg.Get().Board {
		if a.boardSolo.Peek() || a.soloAnim.Peek() > 0 {
			ctx.Post(a.resetBoardSolo)
		}
		return nil
	}
	if !a.boardSolo.Get() || !isCompact(ctx) {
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
