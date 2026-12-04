package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultLedgerPath is the spend ledger shared by every paid phase-0 run.
func DefaultLedgerPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".config", "hindsight-go-port", "spend.json")
	}
	return filepath.Join(home, ".config", "hindsight-go-port", "spend.json")
}

// IsLoopbackURL reports an upstream on this machine (devstub), which costs nothing.
func IsLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// LedgerData is the content of the spend ledger file.
type LedgerData struct {
	TotalUSD float64               `json:"total_usd"`
	Calls    int                   `json:"calls"`
	Runs     map[string]*LedgerRun `json:"runs"`
}

// LedgerRun is the spend of one run label.
type LedgerRun struct {
	USD            float64   `json:"usd"`
	Calls          int       `json:"calls"`
	EstimatedUSD   float64   `json:"estimated_usd,omitempty"` // part of USD that is an estimate, not OpenRouter's usage.cost
	EstimatedCalls int       `json:"estimated_calls,omitempty"`
	Refused        int       `json:"refused,omitempty"` // calls refused at the cap
	First          time.Time `json:"first"`
	Last           time.Time `json:"last"`
}

// Ledger is a JSON spend file, updated under an flock on <path>.lock and replaced atomically.
type Ledger struct {
	Path  string
	Clock Clock // timestamps; real time if nil
}

// Read returns the ledger; a missing file is an empty ledger.
func (l *Ledger) Read() (*LedgerData, error) {
	d := &LedgerData{Runs: map[string]*LedgerRun{}}
	data, err := os.ReadFile(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, d); err != nil {
		return nil, fmt.Errorf("spend ledger %s: %w", l.Path, err)
	}
	if d.Runs == nil {
		d.Runs = map[string]*LedgerRun{}
	}
	return d, nil
}

// Charge adds one upstream call of run to the ledger.
func (l *Ledger) Charge(run string, usd float64, estimated bool) error {
	return l.update(run, func(r *LedgerRun, d *LedgerData) {
		r.USD += usd
		r.Calls++
		if estimated {
			r.EstimatedUSD += usd
			r.EstimatedCalls++
		}
		d.TotalUSD += usd
		d.Calls++
	})
}

func (l *Ledger) refused(run string) error {
	return l.update(run, func(r *LedgerRun, _ *LedgerData) { r.Refused++ })
}

func (l *Ledger) update(run string, fn func(*LedgerRun, *LedgerData)) error {
	dir := filepath.Dir(l.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(l.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", lock.Name(), err)
	}
	d, err := l.Read()
	if err != nil {
		return err
	}
	now := realClock{}.Now()
	if l.Clock != nil {
		now = l.Clock.Now()
	}
	now = now.UTC()
	r := d.Runs[run]
	if r == nil {
		r = &LedgerRun{First: now}
		d.Runs[run] = r
	}
	r.Last = now
	fn(r, d)
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".spend-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(data, '\n'))
	err = errors.Join(err, tmp.Chmod(0o600), tmp.Sync(), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), l.Path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// price is USD per token.
type price struct{ prompt, completion float64 }

// Public OpenRouter prices; an unknown model is priced high so an estimate never undercounts.
var (
	modelPrices = map[string]price{
		"gpt-6-luna":             {0.10e-6, 0.50e-6},
		"text-embedding-3-small": {0.02e-6, 0},
	}
	unknownPrice = price{10e-6, 40e-6}
)

func priceOf(model string) price {
	model = model[strings.LastIndex(model, "/")+1:]
	if p, ok := modelPrices[model]; ok {
		return p
	}
	return unknownPrice
}

// CallCost is what one upstream answer costs: OpenRouter's usage.cost, else an estimate from
// usage tokens, else from body sizes (2 bytes per token). An error answer without usage is free.
func CallCost(reqBody []byte, resp *UpstreamResponse) (usd float64, estimated, charged bool) {
	var r struct {
		Usage *struct {
			PromptTokens     *int64   `json:"prompt_tokens"`
			CompletionTokens *int64   `json:"completion_tokens"`
			Cost             *float64 `json:"cost"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(resp.Body, &r)
	if r.Usage != nil && r.Usage.Cost != nil {
		return *r.Usage.Cost, false, true
	}
	if resp.Status != http.StatusOK && r.Usage == nil {
		return 0, false, false
	}
	var req struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(reqBody, &req)
	p := priceOf(req.Model)
	in, out := math.Ceil(float64(len(reqBody))/2), math.Ceil(float64(len(resp.Body))/2)
	if r.Usage != nil && r.Usage.PromptTokens != nil {
		in, out = float64(*r.Usage.PromptTokens), 0
		if r.Usage.CompletionTokens != nil {
			out = float64(*r.Usage.CompletionTokens)
		}
	}
	return in*p.prompt + out*p.completion, true, true
}

// BudgetUpstream charges every answer of Inner to a ledger and refuses calls once the ledger
// total reaches CapUSD. Concurrent calls already in flight at the cap still complete.
type BudgetUpstream struct {
	Inner  Upstream
	CapUSD float64
	Ledger *Ledger
	Run    string                        // ledger run label
	Logf   func(format string, a ...any) // log.Printf if nil

	mu     sync.Mutex
	broken error // a failed ledger write stops all further calls
}

// StatusBudgetExceeded answers a call refused at the spend cap.
const StatusBudgetExceeded = http.StatusPaymentRequired

func (b *BudgetUpstream) logf(format string, a ...any) {
	if b.Logf != nil {
		b.Logf(format, a...)
		return
	}
	log.Printf(format, a...)
}

func (b *BudgetUpstream) Do(ctx context.Context, path string, body []byte) (*UpstreamResponse, error) {
	if b.CapUSD <= 0 {
		return nil, errors.New("budget: no spend cap set")
	}
	b.mu.Lock()
	broken := b.broken
	b.mu.Unlock()
	if broken != nil {
		return nil, broken
	}
	d, err := b.Ledger.Read()
	if err != nil {
		return nil, fmt.Errorf("budget: %w", err)
	}
	if d.TotalUSD >= b.CapUSD {
		msg := fmt.Sprintf("hsreplay: BUDGET EXCEEDED: refusing %s: ledger total $%.6f >= cap $%.2f (%s, run %s)",
			path, d.TotalUSD, b.CapUSD, b.Ledger.Path, b.Run)
		b.logf("%s", msg)
		if err := b.Ledger.refused(b.Run); err != nil {
			b.logf("hsreplay: budget ledger: %v", err)
		}
		e, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "budget_exceeded", "message": msg,
			"total_usd": d.TotalUSD, "cap_usd": b.CapUSD}})
		return nil, &upstreamStatusError{&UpstreamResponse{Status: StatusBudgetExceeded,
			Headers: map[string]string{"content-type": "application/json"}, Body: append(e, '\n')}}
	}
	up, err := b.Inner.Do(ctx, path, body)
	if up == nil {
		return up, err
	}
	usd, estimated, charged := CallCost(body, up)
	if !charged {
		return up, err
	}
	if estimated {
		b.logf("hsreplay: budget: %s answer has no usage.cost, charged estimate $%.6f", path, usd)
	}
	if cerr := b.Ledger.Charge(b.Run, usd, estimated); cerr != nil {
		cerr = fmt.Errorf("budget: paid answer not charged, stopping: %w", cerr)
		b.mu.Lock()
		b.broken = cerr
		b.mu.Unlock()
		b.logf("hsreplay: %v", cerr)
		return nil, errors.Join(err, cerr)
	}
	return up, err
}
