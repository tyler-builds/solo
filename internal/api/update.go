package api

// Updates is how the desktop app learns of a newer Solo, and on Windows installs it (jamb's update
// package). A web page has none: it is served by the machine's Solo, so it updates with it.
type Updates interface {
	// Check looks for a newer release off the UI thread, unless it looked lately. It never waits.
	Check()
	State() UpdateState
	// Subscribe calls f, off the UI thread, whenever State changes.
	Subscribe(f func()) func()
	// Install installs the update that is ready (State.Ready) and starts the new Solo, which waits for
	// this one to quit. The caller then quits. It can take a few seconds: call it off the UI thread.
	Install() error
}

// UpdateState is what is known of a newer Solo.
type UpdateState struct {
	// Version is the newer release ("0.13.0"), "" while Solo is up to date or hasn't checked.
	Version string
	// URL is the release's page.
	URL string
	// Ready: the release is downloaded and checked, and Install puts it in place. Without it, the user
	// updates Solo themselves, as an AppImage's manager does.
	Ready bool
}
