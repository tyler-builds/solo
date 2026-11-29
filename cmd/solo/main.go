// Command solo is the Solo desktop app: talk to an orchestrator that runs Claude worker threads across
// your repositories.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/tyler-builds/jamb/app"
	"github.com/tyler-builds/jamb/update"

	"github.com/tyler-builds/solo/internal/api"
	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/gui"
	"github.com/tyler-builds/solo/internal/orchestrator"
	"github.com/tyler-builds/solo/internal/remote/host"
	"github.com/tyler-builds/solo/internal/secrets"
	"github.com/tyler-builds/solo/internal/version"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "solo:", err)
		os.Exit(1)
	}
}

func run() error {
	// Started by an update: the Solo that installed it quits first, since one runs at a time.
	update.WaitForPrevious()
	dataDir := core.DefaultDataDir()
	// The folder and the log are the user's alone: they hold conversations, attachments and, with
	// remote access, the keys of paired devices. Folders made by earlier versions are tightened.
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(dataDir, "solo.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		os.Chmod(dataDir, 0o700)
		os.Chmod(logPath, 0o600)
	}
	defer logFile.Close()
	level := slog.LevelInfo
	if os.Getenv("SOLO_DEBUG") != "" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: level}))

	cfg := core.Config{DataDir: dataDir, Log: log, Secrets: secrets.NewKeyring(), Summarize: core.SummarizeWithClaude}
	if os.Getenv("SOLO_DEBUG") != "" {
		cfg.AgentLogDir = filepath.Join(dataDir, "logs") // every session's raw messages
	}
	// Agents' secrets go to the OS keyring only (internal/secrets).
	c, err := core.New(cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	o, err := orchestrator.New(c, dataDir, log)
	if err != nil {
		return err
	}
	c.ResumeInterrupted() // threads that were working when Solo last closed carry on
	live := gui.Live{Core: c, O: o}
	g := gui.New(live)
	defer g.Close()
	// Updates: looked for in the background when the window comes to the front. Windows installs them
	// on a restart; an AppImage's manager installs its own. A build between releases has none.
	ucfg := update.Config{Source: &update.GitHub{Repo: "tyler-builds/solo"}, Name: "Solo", Current: version.Version, Dir: filepath.Join(dataDir, "update"),
		OnError: func(err error) { log.Info("update: check failed", "err", err) }}
	if exe, err := os.Executable(); err == nil {
		if ucfg.Method = update.Detect(exe); ucfg.Method != update.Notify {
			ucfg.Exe = exe
		}
	}
	if u := update.New(ucfg); u != nil {
		g.Updates = updates{u}
	}
	g.QuitApp = app.Quit
	// Remote access: off until the user sets it up in Settings. A failure here leaves the app usable.
	remote, err := host.New(host.Config{Dir: dataDir, Backend: live, Log: log, Notify: func(title, body string) {
		if err := app.Notify(app.Notification{Title: title, Body: body, Tag: "solo-remote"}); err != nil {
			log.Debug("notification", "err", err)
		}
	}})
	if err != nil {
		log.Error("remote access is unavailable", "err", err)
	} else {
		defer remote.Close()
		g.Remote = remote
	}

	light, dark := gui.Themes()
	a := app.New().AppID(appID()).
		// One Solo at a time: they would share the database. A second launch brings the first to the front.
		SingleInstance(nil).
		OnNotification(func(n app.NotificationActivation) { g.OpenFromNotification(n.Args) })
	g.Notify = func(n gui.Notification) {
		if err := app.Notify(app.Notification{Title: n.Title, Body: n.Body, Tag: "solo-" + shortTag(n.Thread), Args: n.Thread}); err != nil {
			log.Debug("notification", "err", err)
		}
	}
	g.ClearNotifications = func() {
		if err := app.ClearNotifications(); err != nil {
			log.Debug("clearing notifications", "err", err)
		}
	}
	for _, f := range gui.Fonts() {
		a = a.Font("", f.Weight, f.Data)
	}
	a.Run(app.Window{
		Title:      "Solo",
		Width:      1440,
		Height:     900,
		MinWidth:   360, // narrower than gui's compactWindow, it shows one pane at a time, as on a phone
		MinHeight:  480,
		LightTheme: light,
		DarkTheme:  dark,
		Root:       g.Root,
		Bindings:   gui.Bindings(),
		Chrome:     app.ChromeCustom, // Solo draws its own title bar
		Corners:    app.CornersRound,
	})
	return nil
}

// appID names Solo to the desktop. Windows ties it to the installer's Start menu shortcut, whose ID is
// jamb.json's identityName, which can't hold "_"; Linux uses it as the Wayland app ID and the desktop
// file's name.
func appID() string {
	if runtime.GOOS == "windows" {
		return "Solo.TylerBuilds"
	}
	return "io.github.tyler_builds.solo"
}

// shortTag keeps a notification tag within Windows's 64 characters: one per thread, so a newer
// notification replaces the thread's last.
func shortTag(threadID string) string {
	if threadID == "" {
		return "solo"
	}
	if len(threadID) > 36 {
		return threadID[:36]
	}
	return threadID
}

// updates is jamb's updater as the UI's api.Updates.
type updates struct{ *update.Updater }

func (u updates) State() api.UpdateState {
	s := u.Updater.State()
	return api.UpdateState{Version: s.Version, URL: s.URL, Ready: s.Ready}
}
