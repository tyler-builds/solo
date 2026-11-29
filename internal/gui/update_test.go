package gui

import (
	"errors"
	"sync"
	"testing"

	"github.com/tyler-builds/jamb/ui"
	"github.com/tyler-builds/jamb/ui/uitest"

	"github.com/tyler-builds/solo/internal/api"
)

// fakeUpdates is an api.Updates whose state the test sets.
type fakeUpdates struct {
	mu       sync.Mutex
	state    api.UpdateState
	sub      func()
	checks   int
	installs int
	err      error
}

func (f *fakeUpdates) Check()                 { f.mu.Lock(); f.checks++; f.mu.Unlock() }
func (f *fakeUpdates) State() api.UpdateState { f.mu.Lock(); defer f.mu.Unlock(); return f.state }
func (f *fakeUpdates) Subscribe(fn func()) func() {
	f.mu.Lock()
	f.sub = fn
	f.mu.Unlock()
	return func() {}
}
func (f *fakeUpdates) Install() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installs++
	return f.err
}
func (f *fakeUpdates) set(s api.UpdateState) {
	f.mu.Lock()
	f.state = s
	sub := f.sub
	f.mu.Unlock()
	sub()
}
func (f *fakeUpdates) counts() (checks, installs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks, f.installs
}

// The title bar says when a newer Solo is out. One that can't install itself opens the release page;
// one that is downloaded restarts to install it, asking first while threads are working.
func TestUpdateButton(t *testing.T) {
	defer func(f func(*ui.Context, string) error) { openURL = f }(openURL)
	var opened string
	openURL = func(_ *ui.Context, url string) error { opened = url; return nil }

	f := demoBackend() // it has a thread working
	a := New(f)
	up := &fakeUpdates{}
	quits := 0
	a.Updates, a.QuitApp = up, func() { quits++ }
	_, dark := Themes()
	u := uitest.New(t, a.Root, uitest.Size(1440, 900), uitest.Theme(dark))
	t.Cleanup(u.Close)
	started(a, u)
	if checks, _ := up.counts(); checks != 1 {
		t.Fatalf("%d checks when the window opened, want 1", checks)
	}
	if u.Has("update") {
		t.Fatal("an update button with no update")
	}
	a.windowFocus(false)
	a.windowFocus(true)
	if checks, _ := up.counts(); checks != 2 {
		t.Fatalf("%d checks after the window came to the front, want 2", checks)
	}

	const page = "https://github.com/tyler-builds/solo/releases/tag/v0.13.0"
	up.set(api.UpdateState{Version: "0.13.0", URL: page})
	u.WaitFor("the update button", func() bool { return u.Has("update") })
	u.Click("update")
	if opened != page {
		t.Fatalf("opened %q", opened)
	}

	up.set(api.UpdateState{Version: "0.13.0", URL: page, Ready: true})
	u.WaitFor("restart to update", func() bool { return u.Get("update").Text() == "Restart to update" })
	u.Click("update")
	u.Settle()
	c := a.confirm.Peek()
	if c == nil || c.action != "Restart" {
		t.Fatalf("no question before a restart stops working threads: %+v", c)
	}
	if _, installs := up.counts(); installs != 0 {
		t.Fatal("installed before the user said to")
	}
	up.err = errors.New("access denied")
	c.run()
	u.WaitFor("the failed install", func() bool { _, n := up.counts(); return n == 1 && !a.updating.Peek() })
	if quits != 0 {
		t.Fatal("quit after a failed install")
	}
	up.err = nil
	a.installUpdate()
	u.WaitFor("the quit", func() bool { return quits == 1 })
}
