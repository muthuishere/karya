package server

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestExplainProviderErr(t *testing.T) {
	const fakeKey = "fake-token-123"
	t.Setenv("MYBOX_TOKEN", fakeKey)
	p := Provider{Ref: "mybox/big", KeyRef: "env:MYBOX_TOKEN", KeyValue: fakeKey}
	long := strings.Repeat("x", 500)
	cases := []struct {
		name    string
		err     error
		want    []string
		notWant []string
	}{
		{"401", &tn.ProviderError{Status: 401}, []string{"mybox rejected the key (401)", "env:MYBOX_TOKEN", "/reload"}, nil},
		{"403 wrapped", fmt.Errorf("turn: %w", &tn.ProviderError{Status: 403}), []string{"(403)", "env:MYBOX_TOKEN"}, nil},
		{"402", &tn.ProviderError{Status: 402, Body: "top up " + fakeKey + long}, []string{"mybox: out of credit (402).", "top up"}, []string{fakeKey}},
		{"429", &tn.ProviderError{Status: 429, RetryAfter: "30"}, []string{"mybox: rate limited (429)", "30"}, nil},
		{"429 bare", &tn.ProviderError{Status: 429}, []string{"rate limited (429)"}, []string{"retry after"}},
		{"other", &tn.ProviderError{Status: 500, Body: "boom"}, []string{"500", "boom"}, nil},
		{"plain", errors.New("dial tcp: refused"), []string{"dial tcp: refused"}, nil},
	}
	for _, c := range cases {
		got := explainProviderErr(c.err, p)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, w := range append(c.notWant, fakeKey) {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q holds %q", c.name, got, w)
			}
		}
		if len(got) > 300 && c.name == "402" {
			t.Errorf("402 body not capped: %d bytes", len(got))
		}
	}
}
