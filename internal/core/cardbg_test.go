package core

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyler-builds/solo/internal/agent"
)

// leadTurn feeds a card lead a turn, as its session would: it starts the background work bg names,
// calls the card tool (none for name ""), and ends. It returns what the call was told.
func leadTurn(t *testing.T, e *env, lead *thread, name, args string, bg ...string) string {
	t.Helper()
	feed(e.c, lead.row.SessionID, agent.Event{Kind: agent.EventTurnStart})
	if len(bg) > 0 {
		feed(e.c, lead.row.SessionID, bgEvent(bg...))
	}
	var text string
	if name != "" {
		var isErr bool
		text, isErr = e.c.leadTool(lead, name, json.RawMessage(args))
		if isErr {
			t.Fatalf("%s refused: %s", name, text)
		}
	}
	feed(e.c, lead.row.SessionID, agent.Event{Kind: agent.EventTurnEnd, Status: agent.TurnCompleted, Result: "(noted)"})
	return text
}

// bgDone feeds the end of a lead's background work, which Claude starts a turn to read.
func bgDone(e *env, lead *thread, desc string) {
	feed(e.c, lead.row.SessionID, agent.Event{Kind: agent.EventTask, Phase: "ended", TaskID: "t-" + desc, Status: "completed"}, bgEvent())
}

func leadStatus(e *env, lead *thread) string {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	return lead.row.Status
}

// A lead that reports while work it started in the background still runs (a login waiting on the
// user, say) shows the user its report at once, whatever it is doing on the card. The turn Claude
// starts when that work ends can report again, and the new report replaces the first, as news.
func TestLeadReportShowsWhileBackgroundRuns(t *testing.T) {
	for _, tc := range []struct{ name, prompt, phase string }{
		{"briefer planning", "unclear change", CardPlanning},
		{"reviewer replying", "write hello.txt hi there", CardReplying},
		{"reviewer reviewing", "write hello.txt hi there", CardReviewing},
		{"reviewer answering", "write hello.txt hi there", CardAnswering},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := cardEnv(t)
			v, err := e.c.CreateWorker(context.Background(), WorkerSpec{Repo: "proj", Prompt: tc.prompt, FromUser: true})
			if err != nil {
				t.Fatal(err)
			}
			v = waitCard(t, e.c, v.ID, reviewed)
			e.c.mu.Lock()
			_, lead, _ := e.c.cardOfLocked(v.ID)
			e.c.mu.Unlock()
			var ready atomic.Int32
			id := v.ID
			unsub := e.c.Subscribe(func(ch Change) {
				if ch.ThreadID == id && ch.CardReady {
					ready.Add(1)
				}
			})
			defer unsub()
			e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = tc.phase })

			leadTurn(t, e, lead, toolReport, `{"message":"Needs you: approve code ABCD-1234","need":"input"}`, "login")
			v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return v.Card.Phase == CardReview })
			if v.Card.Review != "Needs you: approve code ABCD-1234" || v.Card.Need != BriefNeedInput || v.Card.Waiting {
				t.Fatalf("card while the login runs: %+v", v.Card)
			}
			if s := leadStatus(e, lead); s != StatusBackground {
				t.Fatalf("lead %s, want it waiting on its background work", s)
			}

			// The login times out: the lead's next turn says so, and the card shows that instead.
			bgDone(e, lead, "login")
			leadTurn(t, e, lead, toolReport, `{"message":"The code expired. Reply when you're at your browser.","need":"input"}`)
			v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return strings.HasPrefix(v.Card.Review, "The code expired") })
			if v.Card.Phase != CardReview {
				t.Fatalf("card after the second report: %+v", v.Card)
			}
			deadline := time.Now().Add(5 * time.Second)
			for ready.Load() < 2 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if n := ready.Load(); n != 2 {
				t.Fatalf("%d reviews announced, want both reports", n)
			}
		})
	}
}

// A brief the lead queues while its background work runs waits for that work, and the turn Claude
// starts to read it: the builder never works while its lead still runs things in the same worktree.
// Meanwhile the card says what the lead is doing.
func TestLeadBriefWaitsForBackgroundWork(t *testing.T) {
	e := cardEnv(t)
	v, lead := reviewedCard(t, e)
	e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = CardReplying })

	queued := leadTurn(t, e, lead, toolBrief, `{"instructions":"write later.txt soon"}`, "tests")
	if !strings.Contains(queued, "background") {
		t.Errorf("the lead was told %q", queued)
	}
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool { return v.Card.Waiting })
	time.Sleep(200 * time.Millisecond)
	v, _ = e.c.Thread(v.ID)
	if v.Card.Phase != CardReplying || lastUserText(t, e, v.ID) == "write later.txt soon" {
		t.Fatalf("the builder started under the lead's background work: %+v", v.Card)
	}

	// The work ends; the turn that reads it has nothing to add, so the brief goes to the builder.
	bgDone(e, lead, "tests")
	feed(e.c, lead.row.SessionID, agent.Event{Kind: agent.EventTurnStart})
	if v, _ := e.c.Thread(v.ID); v.Card.Waiting {
		t.Error("the card still says the lead waits once its next turn started")
	}
	feed(e.c, lead.row.SessionID, agent.Event{Kind: agent.EventTurnEnd, Status: agent.TurnCompleted, Result: "(noted)"})
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool {
		return reviewed(v) && strings.Contains(v.Card.Review, "later.txt")
	})
	if v.Card.Brief != "write later.txt soon" || lastUserText(t, e, v.ID) != "write later.txt soon" {
		t.Fatalf("builder told %q, card %+v", lastUserText(t, e, v.ID), v.Card)
	}
}

// The turn that reads a lead's background work can replace a brief that waited on it with one of its
// own, and only the newer brief reaches the builder.
func TestLeadLaterBriefReplacesHeldOne(t *testing.T) {
	e := cardEnv(t)
	v, lead := reviewedCard(t, e)
	e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = CardReplying })
	leadTurn(t, e, lead, toolBrief, `{"instructions":"write stale.txt old"}`, "tests")
	waitCard(t, e.c, v.ID, func(v ThreadView) bool { return v.Card.Waiting })
	bgDone(e, lead, "tests")
	leadTurn(t, e, lead, toolBrief, `{"instructions":"write fresh.txt new"}`)
	v = waitCard(t, e.c, v.ID, func(v ThreadView) bool {
		return reviewed(v) && strings.Contains(v.Card.Review, "fresh.txt")
	})
	if got := lastUserText(t, e, v.ID); got != "write fresh.txt new" {
		t.Fatalf("builder told %q", got)
	}
}

// One call per turn means per turn: a call an earlier turn queued, which nothing has acted on yet,
// neither blocks the next turn's call nor stands in for it.
func TestLeadCallIsPerTurn(t *testing.T) {
	e := cardEnv(t)
	v, lead := reviewedCard(t, e)
	e.c.updateCard(v.ID, func(cs *CardState) { cs.Phase = CardReplying })
	sid := lead.row.SessionID
	feed(e.c, sid, agent.Event{Kind: agent.EventTurnStart})
	if text, isErr := e.c.leadTool(lead, toolReport, json.RawMessage(`{"message":"first","need":"review"}`)); isErr {
		t.Fatal(text)
	}
	// Another message was queued, so the next turn follows before the card acts on this one.
	feed(e.c, sid, agent.Event{Kind: agent.EventTurnEnd, Status: agent.TurnCompleted, Result: "x", QueuedTurns: 1})
	leadTurn(t, e, lead, toolReport, `{"message":"second","need":"review"}`)
	v = waitCard(t, e.c, v.ID, reviewed)
	if v.Card.Review != "second" {
		t.Fatalf("card %+v", v.Card)
	}
}
