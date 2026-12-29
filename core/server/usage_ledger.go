package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/pricing"
)

// UsageLedgerEntry is one persisted JSONL record in ~/.karya/usage/YYYY-MM.jsonl.
// It stores only token counts and metadata — never prompts, responses, or keys.
type UsageLedgerEntry struct {
	At         time.Time `json:"at"`
	Session    string    `json:"session"`
	Folder     string    `json:"folder"`
	Role       string    `json:"role"`
	Model      string    `json:"model"`
	Provider   string    `json:"provider"`
	Input      int64     `json:"input"`
	Output     int64     `json:"output"`
	CacheRead  int64     `json:"cache_read"`
	CacheWrite int64     `json:"cache_write"`
	OK         bool      `json:"ok"` // false: the call failed; its tokens are what was reported
	// Unknown: the tokens were not reported (an ACP agent's turn); the zeros
	// are not a measurement.
	Unknown bool `json:"unknown,omitempty"`
}

// UsageModelRow is one model's aggregated usage in a UsageReport.
type UsageModelRow struct {
	Model      string  `json:"model"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Calls      int     `json:"calls"`
	Failed     int     `json:"failed"`
	Unknown    int     `json:"unknown"`
	CostUSD    float64 `json:"cost_usd"`
	CostStatus string  `json:"cost_status"`
}

// UsageRoleRow is one role's aggregated usage in a UsageReport.
type UsageRoleRow struct {
	Role       string  `json:"role"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Calls      int     `json:"calls"`
	Failed     int     `json:"failed"`
	Unknown    int     `json:"unknown"`
	CostUSD    float64 `json:"cost_usd"`
	CostStatus string  `json:"cost_status"`
}

// UsageReport is the JSON payload returned by the "usage" server query.
type UsageReport struct {
	Period        string          `json:"period"`
	Scope         string          `json:"scope"`
	Since         string          `json:"since"`
	PricesUpdated string          `json:"prices_updated"`
	PricesFile    string          `json:"prices_file"`
	Input         int64           `json:"input"`
	Output        int64           `json:"output"`
	CacheRead     int64           `json:"cache_read"`
	CacheWrite    int64           `json:"cache_write"`
	Calls         int             `json:"calls"`   // calls that completed
	Failed        int             `json:"failed"`  // calls that did not
	Unknown       int             `json:"unknown"` // rows, of either kind, with unreported tokens
	CostUSD       float64         `json:"cost_usd"`
	CostStatus    string          `json:"cost_status"`
	ByModel       []UsageModelRow `json:"by_model"`
	ByRole        []UsageRoleRow  `json:"by_role"`
}

var (
	ledgerMu    sync.Mutex
	pricesMu    sync.RWMutex
	pricesPath  string
	pricesTable *pricing.Table
)

func currentPrices() (*pricing.Table, string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return pricing.Default(), "~/.karya/prices.json"
	}
	p := pricing.DefaultPath(home)
	pricesMu.RLock()
	if pricesTable != nil && pricesPath == p {
		t := pricesTable
		pricesMu.RUnlock()
		return t, "~/.karya/prices.json"
	}
	pricesMu.RUnlock()
	return reloadPrices(), "~/.karya/prices.json"
}

func reloadPrices() *pricing.Table {
	home, err := os.UserHomeDir()
	if err != nil {
		t := pricing.Default()
		pricesMu.Lock()
		pricesPath, pricesTable = "", t
		pricesMu.Unlock()
		return t
	}
	p := pricing.DefaultPath(home)
	t := pricing.Load(p)
	pricesMu.Lock()
	pricesPath, pricesTable = p, t
	pricesMu.Unlock()
	return t
}

func usageLedgerDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".karya", "usage"), nil
}

// appendUsageLedger appends one entry to ~/.karya/usage/YYYY-MM.jsonl (0600).
func appendUsageLedger(entry UsageLedgerEntry) error {
	dir, err := usageLedgerDir()
	if err != nil {
		return err
	}
	if entry.At.IsZero() {
		entry.At = time.Now().UTC()
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	path := filepath.Join(dir, entry.At.Format("2006-01")+".jsonl")

	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var f *os.File
	err = osfile.Retry(func() (err error) { // karya usage --clean may be moving it
		f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		return err
	})
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}

func splitProviderModel(ref string) (provider, model string) {
	ref = strings.TrimSpace(ref)
	if p, m, ok := strings.Cut(ref, "/"); ok {
		return p, m
	}
	return "", ref
}

// called is the provider and model of a call on p whose request named the model
// wire ("" = p's own): a fallback model may have taken over.
func (p Provider) called(wire string) (provider, model string) {
	switch {
	case wire == "":
		return splitProviderModel(p.label())
	case p.Ref == "": // no provider config: the model's own name may carry one
		return splitProviderModel(wire)
	}
	provider, _ = splitProviderModel(p.Ref)
	return provider, wire
}

// recordCallUsage appends one model call on p to the usage ledger. wire is
// the model the request named ("" = p's).
func (e *Toolnexus) recordCallUsage(session, role string, p Provider, wire string, rec *CacheRecord, ok bool) {
	uncachedIn := rec.Prompt - rec.CacheRead - rec.CacheWrite
	if uncachedIn < 0 {
		uncachedIn = 0
	}
	prov, mod := p.called(wire)
	_ = appendUsageLedger(UsageLedgerEntry{
		At:         time.Now().UTC(),
		Session:    session,
		Folder:     e.root,
		Role:       role,
		Model:      mod,
		Provider:   prov,
		Input:      uncachedIn,
		Output:     rec.Output,
		CacheRead:  rec.CacheRead,
		CacheWrite: rec.CacheWrite,
		OK:         ok,
	})
}

func parseUsageArgs(arg string) (period, scope string, err error) {
	period, scope = "today", "folder"
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(arg)))
	if len(fields) == 0 {
		return period, scope, nil
	}
	if len(fields) > 2 {
		return "", "", fmt.Errorf("usage: expected [today|week|month|all] [folder|all], got %q", arg)
	}
	isPeriod := func(s string) bool {
		return s == "today" || s == "week" || s == "month" || s == "all"
	}
	isScope := func(s string) bool {
		return s == "folder" || s == "all"
	}
	if len(fields) == 1 {
		switch {
		case isPeriod(fields[0]):
			return fields[0], scope, nil
		case fields[0] == "folder":
			return period, "folder", nil
		default:
			return "", "", fmt.Errorf("usage: unknown argument %q (want today|week|month|all and/or folder|all)", fields[0])
		}
	}
	// Two tokens: standard order is "<period> <scope>", also tolerate "<scope> <period>" when unambiguous.
	if isPeriod(fields[0]) && isScope(fields[1]) {
		return fields[0], fields[1], nil
	}
	if fields[0] == "folder" && isPeriod(fields[1]) {
		return fields[1], "folder", nil
	}
	return "", "", fmt.Errorf("usage: invalid arguments %q (want [today|week|month|all] [folder|all])", arg)
}

func periodSince(period string, now time.Time) time.Time {
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch period {
	case "today":
		return startOfDay
	case "week":
		return startOfDay.AddDate(0, 0, -6)
	case "month":
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	default:
		return time.Time{}
	}
}

type costAgg struct {
	input, output, cacheRead, cacheWrite int64
	calls, failed, unknown               int
	costUSD                              float64
	hasEstimated                         bool
	hasUnknown                           bool
	hasNA                                bool
}

func (a *costAgg) add(e UsageLedgerEntry, usd float64, status string) {
	a.input += e.Input
	a.output += e.Output
	a.cacheRead += e.CacheRead
	a.cacheWrite += e.CacheWrite
	a.costUSD += usd
	if e.OK {
		a.calls++
	} else {
		a.failed++
	}
	if e.Unknown {
		a.unknown++
		a.hasNA = a.hasNA || status == pricing.StatusNA
		return
	}
	if !e.OK && e.Input+e.Output+e.CacheRead+e.CacheWrite == 0 {
		return // nothing was spent: it says nothing about the cost
	}
	switch status {
	case pricing.StatusUnknown:
		a.hasUnknown = true
	case pricing.StatusNA:
		a.hasNA = true
	default:
		a.hasEstimated = true
	}
}

func (a *costAgg) status() string {
	if a.hasUnknown {
		return pricing.StatusUnknown
	}
	if a.hasEstimated {
		return pricing.StatusEstimated
	}
	if a.hasNA {
		return pricing.StatusNA
	}
	if a.unknown > 0 { // nothing but unreported tokens
		return pricing.StatusUnknown
	}
	return pricing.StatusEstimated
}

func readUsageLedger(since time.Time, folder string) ([]UsageLedgerEntry, error) {
	dir, err := usageLedgerDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	minMonth := ""
	if !since.IsZero() {
		// Compare in UTC and local: subtract 1 day from since to avoid TZ boundary misses.
		minMonth = since.AddDate(0, 0, -1).Format("2006-01")
	}
	var files []string
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		ym := strings.TrimSuffix(de.Name(), ".jsonl")
		if minMonth != "" && ym < minMonth {
			continue
		}
		files = append(files, filepath.Join(dir, de.Name()))
	}
	sort.Strings(files)

	var out []UsageLedgerEntry
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var ent UsageLedgerEntry
			if json.Unmarshal([]byte(line), &ent) != nil {
				continue
			}
			if !since.IsZero() && ent.At.Before(since) {
				continue
			}
			if folder != "" && ent.Folder != folder {
				continue
			}
			out = append(out, ent)
		}
		f.Close()
	}
	return out, nil
}

// queryUsage summarizes persistent ledger usage and estimated USD cost.
// arg: optional "[today|week|month|all] [folder|all]" (default "today folder").
func queryUsage(s *Server, ctx context.Context, _, arg string) (string, error) {
	period, scope, err := parseUsageArgs(arg)
	if err != nil {
		return "", err
	}
	folder := ""
	if scope == "folder" {
		if e, ok := s.engineWait(ctx).(*Toolnexus); ok && e != nil {
			folder = e.root
		}
	}
	since := periodSince(period, time.Now())
	sinceStr := ""
	if !since.IsZero() {
		sinceStr = since.Format(time.RFC3339)
	}

	entries, err := readUsageLedger(since, folder)
	if err != nil {
		return "", err
	}
	tbl, pricesFile := currentPrices()

	var total costAgg
	byModel := map[string]*costAgg{}
	byRole := map[string]*costAgg{}

	for _, ent := range entries {
		usd, st := tbl.Cost(ent.Provider, ent.Model, int(ent.Input), int(ent.Output), int(ent.CacheRead), int(ent.CacheWrite))
		total.add(ent, usd, st)

		mkey := ent.Model
		if ent.Provider != "" && ent.Model != "" {
			mkey = ent.Provider + "/" + ent.Model
		} else if mkey == "" {
			mkey = ent.Provider
		}
		ma := byModel[mkey]
		if ma == nil {
			ma = &costAgg{}
			byModel[mkey] = ma
		}
		ma.add(ent, usd, st)

		rkey := ent.Role
		if rkey == "" {
			rkey = roleMain
		}
		ra := byRole[rkey]
		if ra == nil {
			ra = &costAgg{}
			byRole[rkey] = ra
		}
		ra.add(ent, usd, st)
	}

	modelRows := make([]UsageModelRow, 0, len(byModel))
	for k, a := range byModel {
		modelRows = append(modelRows, UsageModelRow{
			Model:      k,
			Input:      a.input,
			Output:     a.output,
			CacheRead:  a.cacheRead,
			CacheWrite: a.cacheWrite,
			Calls:      a.calls,
			Failed:     a.failed,
			Unknown:    a.unknown,
			CostUSD:    a.costUSD,
			CostStatus: a.status(),
		})
	}
	sort.Slice(modelRows, func(i, j int) bool {
		if modelRows[i].CostUSD != modelRows[j].CostUSD {
			return modelRows[i].CostUSD > modelRows[j].CostUSD
		}
		if modelRows[i].Calls != modelRows[j].Calls {
			return modelRows[i].Calls > modelRows[j].Calls
		}
		return modelRows[i].Model < modelRows[j].Model
	})

	roleRows := make([]UsageRoleRow, 0, len(byRole))
	for k, a := range byRole {
		roleRows = append(roleRows, UsageRoleRow{
			Role:       k,
			Input:      a.input,
			Output:     a.output,
			CacheRead:  a.cacheRead,
			CacheWrite: a.cacheWrite,
			Calls:      a.calls,
			Failed:     a.failed,
			Unknown:    a.unknown,
			CostUSD:    a.costUSD,
			CostStatus: a.status(),
		})
	}
	sort.Slice(roleRows, func(i, j int) bool {
		if roleRows[i].CostUSD != roleRows[j].CostUSD {
			return roleRows[i].CostUSD > roleRows[j].CostUSD
		}
		if roleRows[i].Calls != roleRows[j].Calls {
			return roleRows[i].Calls > roleRows[j].Calls
		}
		return roleRows[i].Role < roleRows[j].Role
	})

	rep := UsageReport{
		Period:        period,
		Scope:         scope,
		Since:         sinceStr,
		PricesUpdated: tbl.Updated,
		PricesFile:    pricesFile,
		Input:         total.input,
		Output:        total.output,
		CacheRead:     total.cacheRead,
		CacheWrite:    total.cacheWrite,
		Calls:         total.calls,
		Failed:        total.failed,
		Unknown:       total.unknown,
		CostUSD:       total.costUSD,
		CostStatus:    total.status(),
		ByModel:       modelRows,
		ByRole:        roleRows,
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
