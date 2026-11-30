//go:build live

package core

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/git"
)

// A board card through real Claude: the lead (Sonnet, to keep it cheap) briefs the builder (Haiku),
// reviews its work and writes a review.
//
//	SOLO_AGENT=… go test -tags live -run LiveCard ./internal/core/ -v
func TestLiveCard(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "calc")
	os.MkdirAll(repo, 0o755)
	ctx := context.Background()
	os.WriteFile(filepath.Join(repo, "calc.py"), []byte("def add(a, b):\n    return a - b\n"), 0o644)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "init"}} {
		if _, err := git.Run(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	c, err := New(Config{DataDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.UpdateSettings(func(s *Settings) {
		s.Folders = []string{root}
		s.OrchestratorModel, s.WorkerModel = "sonnet", "haiku"
		s.CardBriefModel, s.CardBriefEffort = "sonnet", "medium"
		s.CardReviewModel, s.CardReviewEffort = "opus", "low"
	})
	v, err := c.CreateWorker(ctx, WorkerSpec{Repo: "calc", Title: "Fix add", Prompt: "add() is broken.", FromUser: true})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Minute)
	for {
		v, _ = c.Thread(v.ID)
		if v.Card != nil && v.Card.Phase == CardReview && !v.InTurn {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %+v, builder %s", v.Card, v.Status)
		}
		time.Sleep(time.Second)
	}
	b, _ := os.ReadFile(filepath.Join(v.WorktreePath, "calc.py"))
	t.Logf("calc.py:\n%s\nneed: %s · rounds: %d\nreview:\n%s", b, v.Card.Need, v.Card.Rounds, v.Card.Review)
	items, _ := c.Items(ctx, v.ID, 0)
	for _, it := range items {
		var d UserData
		if it.Kind == ItemUser && it.Decode(&d) == nil {
			t.Logf("to the builder (%s):\n%s", d.From, d.Text)
		}
	}
	if r, ok := c.Thread(v.Card.Reviewer); !ok || r.ActualModel == "" || !strings.Contains(r.ActualModel, "opus") {
		t.Errorf("reviewer ran on %q", r.ActualModel)
	} else {
		t.Logf("briefer and reviewer: %s, %s", func() string { l, _ := c.Thread(v.Card.Lead); return l.ActualModel }(), r.ActualModel)
	}
	for who, id := range map[string]string{"briefer": v.Card.Lead, "reviewer": v.Card.Reviewer} {
		items, _ := c.Items(ctx, id, 0)
		for _, it := range items {
			var d ToolData
			if it.Kind == ItemTool && it.Decode(&d) == nil {
				t.Logf("%s tool %s %s error=%v → %s", who, d.Name, firstLine(string(d.Input), 120), d.IsError, firstLine(d.Result, 120))
			}
		}
	}
	if !strings.Contains(string(b), "a + b") {
		t.Errorf("add() isn't fixed")
	}
	if v.Card.Review == "" || strings.Contains(v.Card.Review, "<review") {
		t.Errorf("review %q", v.Card.Review)
	}
}

// The briefer (Sonnet, low effort, to keep it cheap) tells a model for the card's work from one for a
// subagent: the first puts the builder on it, the second goes into the brief. It stops once each builder
// has its brief.
//
//	go test -tags live -run LiveCardModel ./internal/core/ -v
func TestLiveCardModel(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "calc")
	os.MkdirAll(repo, 0o755)
	ctx := context.Background()
	os.WriteFile(filepath.Join(repo, "calc.py"), []byte("def add(a, b):\n    return a - b\n"), 0o644)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "init"}} {
		if _, err := git.Run(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	c, err := New(Config{DataDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.UpdateSettings(func(s *Settings) {
		s.Folders = []string{root}
		s.OrchestratorModel, s.WorkerModel = "sonnet", "haiku"
		s.CardBriefModel, s.CardBriefEffort = "sonnet", "low"
	})
	own, err := c.CreateWorker(ctx, WorkerSpec{Repo: "calc", Title: "Fix add", FromUser: true,
		Prompt: "add() in calc.py is broken, fix it. Do this one on sonnet with low effort."})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := c.CreateWorker(ctx, WorkerSpec{Repo: "calc", Title: "Test add", FromUser: true,
		Prompt: "add() in calc.py is broken, fix it, and use a Haiku Low subagent to write a unit test for it."})
	if err != nil {
		t.Fatal(err)
	}
	briefed := func(id string) ThreadView {
		deadline := time.Now().Add(4 * time.Minute)
		for {
			v, _ := c.Thread(id)
			if v.Card != nil && v.Card.Brief != "" {
				return v
			}
			if v.Card != nil && v.Card.Phase == CardReview {
				t.Fatalf("no brief: %+v", v.Card)
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %+v", v.Card)
			}
			time.Sleep(time.Second)
		}
	}
	o, s := briefed(own.ID), briefed(sub.ID)
	t.Logf("own: builder on %s/%s, brief:\n%s", o.Model, o.Effort, o.Card.Brief)
	t.Logf("subagent: builder on %s/%s, brief:\n%s", s.Model, s.Effort, s.Card.Brief)
	if o.Model != "sonnet" || o.Effort != "low" {
		t.Errorf("the card's own model: builder on %s/%s", o.Model, o.Effort)
	}
	if b := strings.ToLower(s.Card.Brief); s.Model != "haiku" || s.Effort != "" || !strings.Contains(b, "subagent") || !strings.Contains(b, "haiku") {
		t.Errorf("a subagent's model: builder on %s/%s", s.Model, s.Effort)
	}
}
