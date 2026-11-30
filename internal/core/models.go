// The models and effort levels a thread can run on, as Settings offers them and Claude Code takes them.
// Like view.go, this builds on every platform, a web page included.

package core

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// modelID is in every Claude model ID, a provider's too: claude- and the model's family.
var modelID = regexp.MustCompile(`claude-[a-z]`)

// ModelAliases are the model names Claude Code takes in place of a model ID, offered until Claude Code
// lists its own.
var ModelAliases = []string{"opus", "sonnet", "haiku", "fable"}

// EffortLevels are the effort levels Claude Code takes, lowest first. A model Claude Code lists may take
// fewer (agent.ModelInfo.EffortLevels).
var EffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// CheckModel checks a thread's model and effort, as a lead or a client names them, and returns them as
// Solo stores them: an alias (ModelAliases) or a model ID such as claude-opus-5-5 (a provider's, such
// as us.anthropic.claude-…, too, or either with a [1m] suffix), and one of EffortLevels. Either may be
// empty, for no change.
func CheckModel(model, effort string) (string, string, error) {
	model, effort = strings.TrimSpace(model), strings.ToLower(strings.TrimSpace(effort))
	if l := strings.ToLower(model); slices.Contains(ModelAliases, strings.TrimSuffix(l, "[1m]")) {
		model = l
	} else if model != "" && (!modelID.MatchString(l) || strings.ContainsAny(model, " \t\n")) {
		return "", "", fmt.Errorf("%q isn't a model: use %s, or a model ID such as claude-opus-5-5", model, strings.Join(ModelAliases, ", "))
	}
	if effort != "" && !slices.Contains(EffortLevels, effort) {
		return "", "", fmt.Errorf("%q isn't an effort level: use %s", effort, strings.Join(EffortLevels, ", "))
	}
	return model, effort, nil
}
