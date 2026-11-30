//go:build !js

package core

// Routing a card. The user writes a card's task as they would to Solo, without picking a folder, and
// Solo picks the folders it works in: those the user @-mentions, or else the ones the small model reads
// the task to be about, from each known folder's name, README and recent cards. A card may span several
// repositories, as a thread Solo starts may. Without the small model (Settings.NoSummaries), the folders
// whose names the task says are used, or else the folder of the latest work.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/tyler-builds/solo/internal/git"
	"github.com/tyler-builds/solo/internal/store"
)

// routeTimeout bounds the small model's call; past it the card goes by the fallback.
var routeTimeout = 30 * time.Second

// errNoFolders is a card's error when Solo knows no folder to put it in.
var errNoFolders = errors.New("Solo doesn't know any folders yet: add the folders that hold your repositories in Settings")

const routeSystem = `You route tasks on a developer's kanban board to the folders (repositories) they are about. Reply with only JSON: {"folders": ["<name>"]}.

Pick the one folder the task is about: the one whose code has to change. Pick more than one only when the task needs changes in each of them (an app and the API it calls, say). A folder the task names only as where something happened or was seen ("I ran a task in X and the app showed…") isn't one to change. Use the names exactly as the list gives them. When nothing in the task points to a folder, pick the one with the most recent work.`

// routeCard picks the folders of a card the user wrote without naming any: never none, unless Solo
// knows no folder at all. attachments are the card's attachments, whose names the model reads too.
//
// guessed says the folders are Solo's guess (by the small model, the names in the task or the latest
// work), not ones the task @-mentions or the only one Solo knows.
func (c *Core) routeCard(ctx context.Context, prompt string, attachments []string) (folders []string, guessed bool, err error) {
	all := append(c.RepoPaths(), c.PlainFolders()...)
	switch len(all) {
	case 0:
		return nil, false, errNoFolders
	case 1:
		return all, false, nil
	}
	if named := MentionedFolders(prompt, all); len(named) > 0 {
		return c.workable(ctx, named), false, nil
	}
	recent := c.recentWork(all)
	c.mu.Lock()
	s := c.settings
	summarize := c.cfg.Summarize
	c.mu.Unlock()
	if summarize != nil && !s.NoSummaries {
		mctx, cancel := context.WithTimeout(ctx, routeTimeout)
		text, err := summarize(mctx, SummarizeRequest{ClaudePath: c.claudePath(s), Model: s.SummaryModel,
			System: routeSystem, Prompt: routePrompt(prompt, attachments, all, recent)})
		cancel()
		if picked := parseRoute(text, all); err == nil && len(picked) > 0 {
			return c.workable(ctx, picked), true, nil
		} else if err != nil {
			c.log.Warn("routing a card", "err", err)
		}
	}
	if named := namedFolders(prompt, all); len(named) > 0 {
		return c.workable(ctx, named), true, nil
	}
	return []string{latestFolder(all, recent)}, true, nil
}

// workable makes picked folders ones a single thread can work in: a folder outside git, or a repository
// with no commits, works alone, so with others it is left out (or, among only such folders, the first
// is kept).
func (c *Core) workable(ctx context.Context, picked []string) []string {
	if len(picked) < 2 {
		return picked
	}
	plain := c.PlainFolders()
	var out []string
	for _, p := range picked {
		if !slices.Contains(plain, p) && git.HasCommits(ctx, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return picked[:1]
	}
	return out
}

// folderWork is the recent work in a folder: the titles of its latest threads, newest first, and when
// the latest was last active.
type folderWork struct {
	titles []string
	last   time.Time
}

// recentWork is the work of the last month in each of the folders, from the worker threads.
func (c *Core) recentWork(folders []string) map[string]*folderWork {
	type row struct {
		title string
		at    time.Time
		repos []string
	}
	since := now().Add(-30 * 24 * time.Hour)
	var rows []row
	c.mu.Lock()
	for _, t := range c.threads {
		if t.row.Kind != store.KindWorker || t.row.UpdatedAt.Before(since) {
			continue
		}
		r := row{title: t.row.Title, at: t.row.UpdatedAt}
		for _, p := range t.parts {
			r.repos = append(r.repos, p.Repo)
		}
		rows = append(rows, r)
	}
	c.mu.Unlock()
	slices.SortFunc(rows, func(x, y row) int { return y.at.Compare(x.at) })
	out := map[string]*folderWork{}
	for _, r := range rows {
		for _, repo := range r.repos {
			if !slices.Contains(folders, repo) {
				continue
			}
			w := out[repo]
			if w == nil {
				w = &folderWork{last: r.at}
				out[repo] = w
			}
			if len(w.titles) < 4 {
				w.titles = append(w.titles, r.title)
			}
		}
	}
	return out
}

// latestFolder is the folder of the latest work, or the first folder when none has any.
func latestFolder(folders []string, recent map[string]*folderWork) string {
	best := folders[0]
	var at time.Time
	for _, f := range folders {
		if w := recent[f]; w != nil && w.last.After(at) {
			best, at = f, w.last
		}
	}
	return best
}

// routePrompt is what the small model reads: the folders, then the task.
func routePrompt(prompt string, attachments []string, folders []string, recent map[string]*folderWork) string {
	names := FolderNames(folders)
	var b strings.Builder
	b.WriteString("Folders:\n")
	for _, f := range folders {
		fmt.Fprintf(&b, "- %s", names[f])
		if names[f] != f {
			fmt.Fprintf(&b, " (%s)", f)
		}
		if blurb := readmeBlurb(f); blurb != "" {
			fmt.Fprintf(&b, ": %s", blurb)
		}
		if w := recent[f]; w != nil {
			fmt.Fprintf(&b, "\n  Recent work (latest %s): %s", w.last.Format("Jan 2"), strings.Join(w.titles, "; "))
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "\nTask:\n%s\n", clipText(strings.TrimSpace(prompt), 3000))
	if len(attachments) > 0 {
		var files []string
		for _, a := range attachments {
			files = append(files, attachmentName(a))
		}
		fmt.Fprintf(&b, "\nAttached: %s\n", strings.Join(files, ", "))
	}
	return b.String()
}

// attachmentName is the name an attached file was given, or "an image".
func attachmentName(ref string) string {
	if name, ok := FileName(ref); ok {
		return name
	}
	return "an image"
}

// parseRoute reads the model's answer: the folders it names, among those listed.
func parseRoute(text string, folders []string) []string {
	i, j := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if i < 0 || j < i {
		return nil
	}
	var out struct {
		Folders []string `json:"folders"`
	}
	if json.Unmarshal([]byte(text[i:j+1]), &out) != nil {
		return nil
	}
	names := FolderNames(folders)
	var picked []string
	for _, n := range out.Folders {
		n = strings.TrimSpace(n)
		for _, f := range folders {
			if (n == names[f] || n == f) && !slices.Contains(picked, f) {
				picked = append(picked, f)
			}
		}
	}
	return picked
}

// namedFolders are the folders whose names the task says as words, for when there is no model to ask.
// Names shorter than three letters are left out: they match too much.
func namedFolders(prompt string, folders []string) []string {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(prompt), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.'
	}) {
		words[strings.Trim(w, ".")] = true
	}
	var out []string
	for _, f := range folders {
		if n := strings.ToLower(filepath.Base(f)); len(n) >= 3 && words[n] {
			out = append(out, f)
		}
	}
	return out
}

// readmeBlurb is the first paragraph of a folder's README, in a line: what the folder is, for the model.
func readmeBlurb(dir string) string {
	for _, name := range []string{"README.md", "README", "README.txt", "readme.md", "Readme.md", "README.rst"} {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		buf := make([]byte, 4096)
		n, _ := f.Read(buf)
		f.Close()
		return firstParagraph(string(buf[:n]))
	}
	return ""
}

// firstParagraph is a README's first paragraph of prose: past its headings, badges, images, HTML and
// code, clipped to a line.
func firstParagraph(text string) string {
	var para []string
	fence := false
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "```") || strings.HasPrefix(l, "~~~") {
			fence = !fence
			continue
		}
		switch {
		case fence:
		case strings.HasPrefix(l, "==="), strings.HasPrefix(l, "---"):
			para = nil // the line above was a heading
		case l == "", strings.HasPrefix(l, "#"), strings.HasPrefix(l, "!["), strings.HasPrefix(l, "[!["),
			strings.HasPrefix(l, "<"):
			if len(para) > 0 {
				return clipText(strings.Join(para, " "), 200)
			}
		default:
			para = append(para, l)
		}
	}
	return clipText(strings.Join(para, " "), 200)
}
