package server

import "testing"

func TestCompactAtUsesSmallListedWindow(t *testing.T) {
	cases := []struct {
		name string
		p    Provider
		want int
	}{
		{"listed 32k", Provider{ListedWindow: 32_000}, 32_000 - CompactReserve},
		{"listed 1M keeps default", Provider{ListedWindow: 1_000_000}, compactAt(Provider{})},
		{"configured wins over listed", Provider{ContextWindow: 50_000, ListedWindow: 32_000}, 50_000 - CompactReserve},
	}
	for _, c := range cases {
		got := compactAt(c.p)
		want := c.want
		if lo := int(float64(c.p.planWindow()) * DefaultCompactFraction); want < lo {
			want = lo
		}
		if got != want {
			t.Errorf("%s: compactAt = %d, want %d", c.name, got, want)
		}
	}
	if got := compactAt(Provider{ListedWindow: 1_000_000}); got != DefaultContextWindow-CompactReserve {
		t.Errorf("listed 1M: compactAt = %d, want default %d", got, DefaultContextWindow-CompactReserve)
	}
	if got := (Provider{ContextWindow: 50_000, ListedWindow: 32_000}).planWindow(); got != 50_000 {
		t.Errorf("configured 50k: planWindow = %d", got)
	}
}
