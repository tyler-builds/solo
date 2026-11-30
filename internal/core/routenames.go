package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// FolderNames are the names the model and the user know the folders by: each one's base name, or its
// path where two share one.
func FolderNames(folders []string) map[string]string {
	count := map[string]int{}
	for _, f := range folders {
		count[filepath.Base(f)]++
	}
	out := map[string]string{}
	for _, f := range folders {
		if count[filepath.Base(f)] == 1 {
			out[f] = filepath.Base(f)
		} else {
			out[f] = f
		}
	}
	return out
}

// MentionedFolders are the folders a card's task @-mentions, by name or path ("@web", "@~/code/api",
// `@"~/code/my app"`), in the order it mentions them.
func MentionedFolders(prompt string, folders []string) []string {
	names := FolderNames(folders)
	var out []string
	for _, w := range mentions(prompt) {
		w = strings.TrimSuffix(w, "/")
		clean := filepath.Clean(expandTilde(w))
		for _, f := range folders {
			if (w == names[f] || clean == f) && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// mentions are the words of text that start with "@", without it: up to the next space, or within
// quotes after `@"`, and without the punctuation that ends a sentence.
func mentions(text string) []string {
	var out []string
	for i := 0; i < len(text); i++ {
		if text[i] != '@' || (i > 0 && !unicode.IsSpace(rune(text[i-1])) && text[i-1] != '(') {
			continue
		}
		rest := text[i+1:]
		if strings.HasPrefix(rest, `"`) {
			if j := strings.IndexByte(rest[1:], '"'); j >= 0 {
				out = append(out, rest[1:1+j])
				i += j + 2
			}
			continue
		}
		end := strings.IndexFunc(rest, unicode.IsSpace)
		if end < 0 {
			end = len(rest)
		}
		if w := strings.TrimRight(rest[:end], ".,;:!?)"); w != "" {
			out = append(out, w)
		}
		i += end
	}
	return out
}

// expandTilde replaces a leading ~ with the home folder, where there is one.
func expandTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, p[1:])
	}
	return p
}
