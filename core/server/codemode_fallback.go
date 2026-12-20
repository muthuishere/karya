package server

import tn "github.com/muthuishere/toolnexus/golang"

// cmFallbackTools is the wire tools array for the rest of a turn in which
// the session fell back from Code Mode (the client fixes its tools array
// when a run starts; a BeforeLLM override replaces it). nil = no change.
func (e *Toolnexus) cmFallbackTools(sc *sessClient) []any {
	e.cm.mu.Lock()
	cs := e.cm.sess[sc.session]
	e.cm.mu.Unlock()
	if cs == nil {
		return nil
	}
	cs.mu.Lock()
	fell, tk := cs.fellBack, cs.tk
	cs.mu.Unlock()
	if !fell || tk == nil {
		return nil
	}
	if sc.p.Style == tn.StyleAnthropic {
		return tn.ToAnthropic(tk.Tools())
	}
	return tn.ToOpenAI(tk.Tools())
}
