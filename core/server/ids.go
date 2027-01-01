package server

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/transcript"
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func validID(id string) bool { return id != "." && id != ".." && idRe.MatchString(id) }

// newID is sortable by creation time: 20261024-110102-<8 hex>.
func newID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// TranscriptSessions lists a core/transcript store, newest first.
func TranscriptSessions(st *transcript.Store) Sessions {
	return transcriptSessions{st: st, SessionsFunc: func() ([]string, error) {
		infos, err := st.List()
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(infos))
		for _, in := range infos {
			if strings.Contains(in.ID, "::thread::") {
				continue
			}
			ids = append(ids, in.ID)
		}
		return ids, nil
	}}
}

type transcriptSessions struct {
	SessionsFunc
	st *transcript.Store
}

func (t transcriptSessions) History(id string) ([]any, error) { return t.st.Get(id) }

// MemorySessions lists a Toolnexus in-memory store, newest first.
func MemorySessions(st *tn.InMemoryConversationStore) Sessions {
	return SessionsFunc(func() ([]string, error) {
		infos, err := st.List()
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(infos))
		for _, in := range infos {
			if strings.Contains(in.ID, "::thread::") {
				continue
			}
			ids = append(ids, in.ID)
		}
		return ids, nil
	})
}
