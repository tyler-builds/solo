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
		{"claude-", "", "claude-"},
		{"claude--5", "", "claude--5"},
		{"claude-opus-", "", "claude-opus-"},
		{"claude-opus--5", "", "claude-opus--5"},
		{"claude-Opus-5", "", "claude-Opus-5"},
		{"claude-fable", "", "Fable"},
	} {
		th := core.ThreadView{Thread: store.Thread{Model: c.model, Effort: c.effort}}
		if got := builderModel(th, s); got != c.want {
			t.Errorf("builderModel(%q, %q) = %q, want %q", c.model, c.effort, got, c.want)
		}
	}
}

// modelName shows any string, however odd, without panicking: an ID it can't read, as it is.
func TestModelName(t *testing.T) {
	for m, want := range map[string]string{
		"": "", "-": "-", "x": "X", "claude": "Claude", "claude-": "claude-", "claude--": "claude--",
		"claude--5": "claude--5", "claude-opus-": "claude-opus-", "claude-5-5": "claude-5-5", "claude-opus-5": "Opus 5",
	} {
		if got := modelName(m); got != want {
			t.Errorf("modelName(%q) = %q, want %q", m, got, want)
		}
	}
}
