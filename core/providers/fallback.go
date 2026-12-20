package providers

// Fallback is the "fallback" block of karya.json:
//
//	"fallback": {"enabled": true, "models": ["openrouter/x", "ollama/y"],
//	  "on": ["credit","auth","rate","network","overload","stuck"],
//	  "stuck_rounds": 6, "resume_after_rate_limit": true}
type Fallback struct {
	Enabled              *bool    `json:"enabled,omitempty"`
	Models               []string `json:"models,omitempty"`
	On                   []string `json:"on,omitempty"`
	StuckRounds          int      `json:"stuck_rounds,omitempty"`
	ResumeAfterRateLimit bool     `json:"resume_after_rate_limit,omitempty"`
}

// AllCauses are the failures a fallback can answer.
var AllCauses = []string{"credit", "auth", "rate", "network", "overload", "stuck"}

// Active is whether fallback is on: off unless the global config enables it.
func (f Fallback) Active() bool { return f.Enabled != nil && *f.Enabled }

// Has is whether cause switches the model ("on" empty = every cause).
func (f Fallback) Has(cause string) bool {
	if len(f.On) == 0 {
		for _, c := range AllCauses {
			if c == cause {
				return true
			}
		}
		return false
	}
	for _, c := range f.On {
		if c == cause {
			return true
		}
	}
	return false
}

// Rounds is how many identical rounds in a row count as stuck (default 6).
func (f Fallback) Rounds() int {
	if f.StuckRounds > 0 {
		return f.StuckRounds
	}
	return 6
}
