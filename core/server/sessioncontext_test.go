package server

import (
	"fmt"
	"strings"
	"testing"
)

func TestSessionContextModes(t *testing.T) {
	msgs := []any{map[string]any{"role": "system", "content": "you are"}}
	for i := 1; i <= 15; i++ {
		msgs = append(msgs,
			map[string]any{"role": "user", "content": fmt.Sprintf("request %d about widget-%d", i, i)},
			map[string]any{"role": "assistant", "content": fmt.Sprintf("answer %d", i)})
	}
	msgs = append(msgs, map[string]any{"role": "tool", "content": strings.Repeat("x", 20000)})

	over := sessionContext(msgs, "", 0, 0)
	for _, want := range []string{"31 messages", "#1 [user] request 1 about widget-1", "#21 [user] request 11", "#30 [assistant] answer 15", "from=<number>"} {
		if !strings.Contains(over, want) {
			t.Errorf("overview lacks %q:\n%s", want, over)
		}
	}
	if strings.Contains(over, "#2 [assistant]") { // old answers are not in the overview
		t.Errorf("overview carries an old answer:\n%s", over)
	}
	if len(over) > ctxMaxOutput+200 {
		t.Errorf("overview is %d bytes", len(over))
	}

	hit := sessionContext(msgs, "WIDGET-7", 0, 0)
	if !strings.Contains(hit, "#13 [user] request 7 about widget-7") || strings.Contains(hit, "widget-8") {
		t.Errorf("query:\n%s", hit)
	}
	if miss := sessionContext(msgs, "nothing-like-this", 0, 0); !strings.Contains(miss, "No message of 31") {
		t.Errorf("miss = %q", miss)
	}

	rng := sessionContext(msgs, "", 3, 2)
	if !strings.Contains(rng, "#3 [user] request 2") || !strings.Contains(rng, "#4 [assistant] answer 2") || strings.Contains(rng, "#5 ") {
		t.Errorf("range:\n%s", rng)
	}
	// One huge tool result is cut, never returned whole.
	if big := sessionContext(msgs, "", 31, 1); len(big) > ctxClipFull+200 || !strings.Contains(big, "#31 [tool result]") {
		t.Errorf("big message: %d bytes", len(big))
	}
	if past := sessionContext(msgs, "", 99, 1); !strings.Contains(past, "only 31 messages") {
		t.Errorf("past the end = %q", past)
	}
}

// todowrite's own schema marks an item done with completed:true; the todo
// frame a client draws must say so.
func TestTodosFromReadsTheToolsOwnSchema(t *testing.T) {
	got := todosFrom(map[string]any{"todos": []any{
		map[string]any{"id": "1", "text": "write the test", "completed": true},
		map[string]any{"id": "2", "text": "ship it", "completed": false},
		map[string]any{"content": "older shape", "status": "in_progress"},
		map[string]any{"content": "older done", "status": "completed"},
	}})
	want := []string{"write the test=done", "ship it=pending", "older shape=in_progress", "older done=done"}
	for i, w := range want {
		if i >= len(got) || got[i].Text+"="+got[i].Status != w {
			t.Fatalf("todo %d = %+v, want %s", i, got, w)
		}
	}
}
