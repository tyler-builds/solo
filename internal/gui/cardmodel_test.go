package gui

import (
	"testing"

	"github.com/tyler-builds/solo/internal/core"
	"github.com/tyler-builds/solo/internal/store"
)

func TestBuilderModel(t *testing.T) {
	s := core.Settings{WorkerModel: "sonnet", WorkerEffort: "medium"}
	for _, c := range []struct{ model, effort, want string }{
		{"", "", ""},
		{"sonnet", "", ""},
		{"sonnet", "medium", ""},
		{"fable", "", "Fable"},
		{"fable", "high", "Fable, high effort"},
		{"sonnet", "max", "Max effort"},
		{"claude-opus-5-5", "", "Opus 5.5"},
		{"claude-sonnet-4-5-20250929", "", "claude-sonnet-4-5-20250929"},
		{"us.anthropic.claude-opus-5-5-v1:0", "", "us.anthropic.claude-opus-5-5-v1:0"},
	} {
		th := core.ThreadView{Thread: store.Thread{Model: c.model, Effort: c.effort}}
		if got := builderModel(th, s); got != c.want {
			t.Errorf("builderModel(%q, %q) = %q, want %q", c.model, c.effort, got, c.want)
		}
	}
}
