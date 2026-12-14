package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
)

// The handover8 scenarios of refresh_mental_model and webhook_delivery. A Go role whose type the Go
// claim lacks is played by Python on the mixed fleet too, so each scenario ends in the same states
// before and after the switch.

const (
	tRefresh = "refresh_mental_model"
	tHook    = "webhook_delivery"

	hookSecret = "handover8-secret"

	// secondBooking is close enough to h8Facts[0] for a search with that text to find it.
	secondBooking = "Anna Keller booked the garden shed repair in Munich again for the tenth of May."
)

var allEvents = []string{"retain.completed", "consolidation.completed", "mental_model.refreshed"}

// hook8 is the fleet's webhook receiver: it answers the queued statuses in turn, then 200, and can
// hold a request between its arrival and its answer.
type hook8 struct {
	srv *http.Server
	url string

	mu      sync.Mutex
	replies []int
	gate    chan struct{}
	match   string
	held    string // delivery id of the held request
	got     []hookRequest
}

type hookRequest struct {
	path, event, delivery, body string
	signed                      bool
	reply                       int // 0: the sender went away before the answer
}

func startHook8() (*hook8, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h := &hook8{url: "http://" + ln.Addr().String()}
	h.srv = &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = h.srv.Serve(ln) }()
	return h, nil
}

func (h *hook8) close() { _ = h.srv.Close() }

func (h *hook8) reply(statuses ...int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies = statuses
}

// hold makes the next request whose body contains match wait for release.
func (h *hook8) hold(match string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gate, h.match, h.held = make(chan struct{}), match, ""
}

func (h *hook8) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gate != nil {
		close(h.gate)
		h.gate = nil
	}
}

func (h *hook8) waitHeld(ctx context.Context, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		h.mu.Lock()
		id := h.held
		h.mu.Unlock()
		if id != "" {
			return id, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", fmt.Errorf("no webhook request held within %s", timeout)
}

func (h *hook8) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q := hookRequest{path: r.URL.Path, event: r.Header.Get("X-Hindsight-Event"), delivery: r.Header.Get("X-Hindsight-Delivery-Id"),
		body: string(body), signed: r.Header.Get("X-Hindsight-Signature") == webhooks.Sign(hookSecret, body)}
	h.mu.Lock()
	var gate chan struct{}
	if h.gate != nil && h.held == "" && strings.Contains(q.body, h.match) {
		gate, h.held = h.gate, q.delivery
	}
	h.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	}
	h.mu.Lock()
	if r.Context().Err() == nil {
		q.reply = http.StatusOK
		if len(h.replies) > 0 {
			q.reply, h.replies = h.replies[0], h.replies[1:]
		}
	}
	h.got = append(h.got, q)
	h.mu.Unlock()
	if q.reply != 0 {
		w.WriteHeader(q.reply)
		_, _ = fmt.Fprintf(w, "reply %d", q.reply)
	}
}

func (h *hook8) take() []hookRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.got
	h.got = nil
	return out
}

var hookMask = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[0-9a-f]{32}\b|\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)

// canonHooks counts the requests by event, signature, reply and body (ids and times masked), and
// the deliveries that arrived more than once by event.
func canonHooks(reqs []hookRequest) (requests, twice map[string]int) {
	requests, twice = map[string]int{}, map[string]int{}
	n := map[string]int{}
	for _, q := range reqs {
		sig := "unsigned"
		if q.signed {
			sig = "signed"
		}
		requests[fmt.Sprintf("%s %s %s %d %s", q.path, q.event, sig, q.reply, hookMask.ReplaceAllString(q.body, "#"))]++
		if n[q.delivery]++; n[q.delivery] == 2 {
			twice[q.event]++
		}
	}
	return requests, twice
}

const modelsSQL = `SELECT m.id || '|' || m.content || '|' || coalesce(m.reflect_response->>'outcome', '-') || '|' ||
	coalesce((SELECT string_agg(k.key || '=' || coalesce((SELECT string_agg(e->>'text', '/' ORDER BY e->>'text') FROM jsonb_array_elements(k.value) e), ''), ';' ORDER BY k.key)
		FROM jsonb_each(m.reflect_response->'based_on') k), '-') || '|failed=' || (m.last_refresh_failed_at IS NOT NULL) || '|seen=' || (m.last_memory_seen_at IS NOT NULL)
	|| '|history=' || (SELECT coalesce(string_agg(coalesce(h.content->>'kind', 'content') || ':' || coalesce(h.content->>'outcome', '-'), ',' ORDER BY h.id), '')
		FROM public.mental_model_history h WHERE h.bank_id = m.bank_id AND h.mental_model_id = m.id)
	FROM public.mental_models m WHERE m.bank_id = $1`

const resultsSQL = `SELECT operation_type || ' ' || (result_metadata - 'last_attempt_at')::text || ' ' || coalesce(error_message, '-')
	FROM public.async_operations WHERE bank_id = $1 AND operation_type IN ('refresh_mental_model', 'webhook_delivery')`

// collectTasks8 reads the models, the results of refreshes and deliveries and what the receiver got.
func (f *fleet8) collectTasks8(ctx context.Context, b string, st *h8State) error {
	for q, m := range map[string]*map[string]int{modelsSQL: &st.Models, resultsSQL: &st.Results} {
		rows, err := f.db.Query(ctx, q, b)
		if err != nil {
			return err
		}
		ks, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		*m = map[string]int{}
		for _, k := range ks {
			(*m)[k]++
		}
	}
	st.Hooks, st.Twice = canonHooks(f.hook.take())
	return nil
}

func syncRetain(bank, doc, text string) h8Req {
	body := singleRetain(doc, text)
	body["async"] = false
	return h8Req{"POST", retainPath(bank), body}
}

// model is a full-mode model whose question is the text of fact i, so the searches find that fact
// under hsfakellm's embeddings.
func model(bank, id string, i int, trigger map[string]any) h8Req {
	tr := map[string]any{"mode": "full", "exclude_mental_models": true}
	for k, v := range trigger {
		tr[k] = v
	}
	return h8Req{"POST", "/v1/default/banks/" + bank + "/mental-models",
		map[string]any{"id": id, "name": "Model " + id, "source_query": h8Facts[i], "trigger": tr}}
}

func webhook(bank string, f *fleet8, events ...string) h8Req {
	return h8Req{"POST", "/v1/default/banks/" + bank + "/webhooks",
		map[string]any{"url": f.hook.url + "/" + bank, "secret": hookSecret, "event_types": events}}
}

// player is the side that plays side for tasks of typ: Python when the Go claim lacks typ.
func (f *fleet8) player(side, typ string) string {
	if f.mixed && side == sGo && !slices.Contains(f.goClaim, typ) {
		f.notes["go_role"] = "python, " + typ + " is not in the Go claim"
		return sPy
	}
	return side
}

func (f *fleet8) drain() step8 {
	return func(ctx context.Context) error { return f.seq(ctx, f.runW(sPy, idPy), f.runW(sGo, idGo)) }
}

func (f *fleet8) exec(sql string, args ...any) step8 {
	return func(ctx context.Context) error {
		_, err := f.db.Exec(ctx, sql, args...)
		return err
	}
}

// refreshHandover: two refreshes are queued through writer's API with no worker, then the other side
// runs them and delivers their events.
func (f *fleet8) refreshHandover(ctx context.Context, b, writer, other, otherID string) error {
	return f.seq(ctx, f.write(writer, retains(b, "m1-a", "m1-b")...), f.drain(),
		f.write(writer, webhook(b, f, "mental_model.refreshed"), model(b, "m1-x", 0, nil), model(b, "m1-y", 1, nil)),
		f.runW(other, otherID), f.drain())
}

// refreshRetry: the first side's refresh fails on an embeddings 500 and is parked for a retry that
// the other side runs.
func (f *fleet8) refreshRetry(ctx context.Context, b, first, firstID, other, otherID string) error {
	first = f.player(first, tRefresh)
	const later = `UPDATE public.async_operations SET next_retry_at = now() + interval '1 hour' WHERE bank_id = $1 AND status = 'pending'`
	if err := f.seq(ctx, f.write(sPy, retains(b, "m2-a")...), f.drain(), f.write(sPy, model(b, "m2", 0, nil)), f.exec(later, b),
		f.start(first, firstID)); err != nil {
		return err
	}
	f.up.setFaults(true)
	err := f.seq(ctx, f.retryNow(b), f.parked(b, tRefresh))
	f.up.setFaults(false)
	if err := errors.Join(err, f.stop(first, firstID)(ctx)); err != nil {
		return err
	}
	return f.seq(ctx, f.retryNow(b), f.runW(other, otherID), f.drain())
}

// parked waits until a task of typ is pending with a later next_retry_at and moves that an hour
// ahead, so the worker that parked it cannot take it again before it stops.
func (f *fleet8) parked(b, typ string) step8 {
	return func(ctx context.Context) error {
		deadline := time.Now().Add(f.o.quiesce)
		for time.Now().Before(deadline) {
			var note string
			err := f.db.QueryRow(ctx, `UPDATE public.async_operations SET next_retry_at = now() + interval '1 hour'
				WHERE bank_id = $1 AND operation_type = $2 AND status = 'pending' AND next_retry_at > now()
				RETURNING operation_type || ' retry_count=' || retry_count`, b, typ).Scan(&note)
			if err == nil {
				f.notes["parked"] = note
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			time.Sleep(50 * time.Millisecond)
		}
		return fmt.Errorf("no %s was parked", typ)
	}
}

func (f *fleet8) retryNow(b string) step8 {
	return f.exec(`UPDATE public.async_operations SET next_retry_at = now() WHERE bank_id = $1 AND status = 'pending' AND next_retry_at > now()`, b)
}

// refreshDefer: an automatic refresh within the model's minimum interval is deferred by the first
// side without a retry; past the interval the other side runs it.
func (f *fleet8) refreshDefer(ctx context.Context, b, first, firstID, other, otherID string) error {
	first = f.player(first, tRefresh)
	return f.seq(ctx, f.write(sPy, retains(b, "m3-a")...), f.drain(),
		f.write(sPy, model(b, "m3", 0, map[string]any{"refresh_after_consolidation": true, "min_refresh_interval_seconds": 3600})), f.drain(),
		f.write(sPy, h8Req{"POST", retainPath(b), singleRetain("m3-b", secondBooking)}),
		f.start(first, firstID), f.parked(b, tRefresh), f.stop(first, firstID),
		f.exec(`UPDATE public.mental_models SET last_refreshed_at = last_refreshed_at - interval '2 hours' WHERE bank_id = $1`, b),
		f.retryNow(b), f.runW(other, otherID), f.drain())
}

// refreshAfterConsolidation: Go's consolidation queues the refresh of a stale model.
func (f *fleet8) refreshAfterConsolidation(ctx context.Context, b string) error {
	return f.seq(ctx, f.write(sPy, retains(b, "m4-a")...), f.drain(),
		f.write(sPy, webhook(b, f, allEvents...), model(b, "m4", 0, map[string]any{"refresh_after_consolidation": true})), f.drain(),
		f.write(sPy, h8Req{"POST", retainPath(b), singleRetain("m4-b", secondBooking)}), f.runW(sGo, idGo), f.drain())
}

// refreshCrash: kill -9 of the first side in a held LLM call of a refresh; the other side starts with
// its id, recovers the refresh and finishes it.
func (f *fleet8) refreshCrash(ctx context.Context, b, first, firstID, next string) error {
	first = f.player(first, tRefresh)
	if err := f.seq(ctx, f.write(sPy, retains(b, "m5-a")...), f.drain(),
		f.write(sPy, webhook(b, f, "mental_model.refreshed"), model(b, "m5", 0, nil))); err != nil {
		return err
	}
	f.up.setHold("Call `recall` now")
	defer f.up.setHold("")
	if err := f.start(first, firstID)(ctx); err != nil {
		return err
	}
	if err := f.up.waitHeld(ctx, f.o.quiesce); err != nil {
		return err
	}
	if _, err := f.killHolder(ctx, b, tRefresh); err != nil {
		return err
	}
	f.up.setHold("")
	return f.seq(ctx, f.runW(next, firstID), f.drain())
}

// killHolder sends SIGKILL to the worker that runs the bank's task of typ and returns its id.
func (f *fleet8) killHolder(ctx context.Context, b, typ string) (string, error) {
	var id string
	if err := f.db.QueryRow(ctx, `SELECT worker_id FROM public.async_operations WHERE bank_id = $1 AND operation_type = $2 AND status = 'processing'
		ORDER BY claimed_at LIMIT 1`, b, typ).Scan(&id); err != nil {
		return "", fmt.Errorf("the running %s: %w", typ, err)
	}
	for key, m := range f.workers {
		if strings.HasSuffix(key, "/"+id) && m.running() {
			f.notes["killed_in_"+typ] = key
			_, err := m.kill()
			return id, err
		}
	}
	return "", fmt.Errorf("no running worker %q", id)
}

// hookSetup leaves one retain.completed delivery pending, queued by writer's API, with no worker running.
func (f *fleet8) hookSetup(b, writer string) step8 {
	return func(ctx context.Context) error {
		return f.seq(ctx, f.write(writer, webhook(b, f, "retain.completed"), syncRetain(b, "w-a", h8Facts[0])))
	}
}

// hookRetry: the first side's delivery gets a 503 and is parked; the other side delivers it.
func (f *fleet8) hookRetry(ctx context.Context, b, first, firstID, other, otherID string) error {
	first = f.player(first, tHook)
	f.hook.reply(503)
	defer f.hook.reply()
	return f.seq(ctx, f.hookSetup(b, sPy), f.start(first, firstID), f.parked(b, tHook), f.stop(first, firstID),
		f.retryNow(b), f.runW(other, otherID), f.drain())
}

// hookCrash: kill -9 of the first side in a delivery, then the other side with its id. The kill comes
// before the receiver answers, or with answered after its 200 and before the delivery is recorded.
func (f *fleet8) hookCrash(ctx context.Context, b, first, firstID, next string, answered bool) error {
	first = f.player(first, tHook)
	if err := f.hookSetup(b, sPy)(ctx); err != nil {
		return err
	}
	f.hook.hold("")
	defer f.hook.release()
	if err := f.start(first, firstID)(ctx); err != nil {
		return err
	}
	op, err := f.hook.waitHeld(ctx, f.o.quiesce)
	if err != nil {
		return err
	}
	kill := func() error { _, err := f.killHolder(ctx, b, tHook); return err }
	if answered {
		err = f.killAfterAnswer(ctx, op, kill)
	} else {
		err = kill()
	}
	if err != nil {
		return err
	}
	f.hook.release()
	return f.seq(ctx, f.runW(next, firstID), f.drain())
}

// killAfterAnswer locks the delivery's row, lets the receiver answer, waits until the worker's write
// of the outcome waits for the lock, and kills the worker there.
func (f *fleet8) killAfterAnswer(ctx context.Context, op string, kill func() error) error {
	c, err := pgx.Connect(ctx, f.pg.url)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.Background()) }()
	if _, err := c.Exec(ctx, "BEGIN"); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, "SELECT 1 FROM public.async_operations WHERE operation_id = $1::uuid FOR UPDATE", op); err != nil {
		return err
	}
	f.hook.release()
	const blocked = `FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`
	pid := int32(c.PgConn().PID())
	if err := f.waitSQL(ctx, "the delivery's outcome write", `SELECT count(*) > 0 `+blocked, pid); err != nil {
		return err
	}
	if err := kill(); err != nil {
		return err
	}
	if _, err := f.db.Exec(ctx, `SELECT pg_terminate_backend(pid) `+blocked, pid); err != nil {
		return err
	}
	_, err = c.Exec(ctx, "ROLLBACK")
	return err
}

// fleetRace: both workers run at once over eight refreshes, then over the deliveries of six retains
// and their consolidation; in each half the worker holding a task is killed, the other one finishes
// everything else, and the killed one comes back under its own id.
func (f *fleet8) fleetRace(ctx context.Context, b string) error {
	if err := f.seq(ctx, f.write(sPy, retains(b, "r-0", "r-1", "r-2", "r-3", "r-4", "r-5")...), f.drain(),
		f.write(sPy, webhook(b, f, allEvents...))); err != nil {
		return err
	}
	for i := range 8 {
		if err := f.write([]string{sPy, sGo}[i%2], model(b, fmt.Sprintf("r-m%d", i), i%len(h8Facts), nil))(ctx); err != nil {
			return err
		}
	}
	f.up.setHold("Call `recall` now")
	defer f.up.setHold("")
	if err := f.crashInRace(ctx, b, tRefresh, func() error { return f.up.waitHeld(ctx, f.o.quiesce) }, f.up.holdNoMore, func() { f.up.setHold("") }); err != nil {
		return err
	}
	for i := range 6 {
		if err := f.write([]string{sPy, sGo}[i%2], syncRetain(b, fmt.Sprintf("r-w%d", i), "Again: "+h8Facts[i]))(ctx); err != nil {
			return err
		}
	}
	// One named delivery: the two workers' first requests arrive in either order.
	f.hook.hold(`"document_id":"r-w0"`)
	defer f.hook.release()
	return f.crashInRace(ctx, b, tHook, func() error { _, err := f.hook.waitHeld(ctx, f.o.quiesce); return err }, func() {}, f.hook.release)
}

// crashInRace starts both workers, kills the one whose task of typ is held, lets the other finish the
// rest, then restarts the killed one. onlyOne stops further holds once one request is held.
func (f *fleet8) crashInRace(ctx context.Context, b, typ string, waitHeld func() error, onlyOne, release func()) error {
	if err := f.seq(ctx, f.start(sGo, idGo), f.start(sPy, idPy)); err != nil {
		return err
	}
	if err := waitHeld(); err != nil {
		return err
	}
	onlyOne()
	id, err := f.killHolder(ctx, b, typ)
	if err != nil {
		return err
	}
	release()
	other, otherID, victim := sPy, idPy, sGo
	if id == idPy {
		other, otherID, victim = sGo, idGo, sPy
	}
	claim := f.claimOf(other)
	f.ignore = id
	err = f.settle(ctx, claim)
	f.ignore = ""
	return errors.Join(err, f.stop(other, otherID)(ctx), f.seq(ctx, f.runW(victim, id), f.drain()))
}

// claimOf is what settle waits for when side's worker runs alone (nil: every type).
func (f *fleet8) claimOf(side string) []string {
	if f.mixed && side == sGo {
		return f.goClaim
	}
	return nil
}

// ran checks who finished the bank's tasks of typ: side once Go claims typ, Python before that.
func ran(st *h8State, typ, side string) []string {
	if !st.goClaims(typ) {
		side = sPy
	}
	other := map[string]string{sGo: sPy, sPy: sGo}[side]
	var p []string
	if st.Exec[side+":"+typ] == 0 {
		p = append(p, side+" finished no "+typ)
	}
	if n := st.Exec[other+":"+typ]; n > 0 {
		p = append(p, fmt.Sprintf("%s finished %d %s", other, n, typ))
	}
	return p
}

func ranBoth(st *h8State, typ string) []string {
	if !st.goClaims(typ) {
		return ran(st, typ, sPy)
	}
	var p []string
	for _, side := range []string{sGo, sPy} {
		if st.Exec[side+":"+typ] == 0 {
			p = append(p, side+" finished no "+typ)
		}
	}
	return p
}

// delivered checks how many deliveries the receiver got more than once.
func delivered(st *h8State, twice int) []string {
	var p []string
	if n := total(st.Twice); n != twice {
		p = append(p, fmt.Sprintf("%d deliveries arrived more than once, want %d", n, twice))
	}
	if total(st.Hooks) == 0 {
		p = append(p, "the receiver got nothing")
	}
	for k := range st.Hooks {
		if strings.Contains(k, " unsigned ") {
			p = append(p, "unsigned request "+trunc(k, 120))
		}
	}
	return p
}

// refreshed checks that the bank's models hold what their searches found.
func refreshed(st *h8State, n int) []string {
	if total(st.Models) != n {
		return []string{fmt.Sprintf("%d models, want %d", total(st.Models), n)}
	}
	for k := range st.Models {
		if !strings.Contains(k, "## Known facts") || !strings.Contains(k, "|content_written|") {
			return []string{"a model was not written: " + trunc(k, 200)}
		}
	}
	return nil
}

var h8TaskDefs = []h8Def{
	{name: "M1-py-go", what: "two mental-model refreshes queued through Python, run and reported by Go",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.refreshHandover(ctx, b, sPy, sGo, idGo) },
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ran(st, tRefresh, sGo), ran(st, tHook, sGo), refreshed(st, 2), delivered(st, 0))
		}},
	{name: "M1-go-py", what: "two mental-model refreshes queued through Go, run and reported by Python",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.refreshHandover(ctx, b, sGo, sPy, idPy) },
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ran(st, tRefresh, sPy), ran(st, tHook, sPy), refreshed(st, 2), delivered(st, 0))
		}},
	{name: "M2-py-go", what: "Python parks a refresh on an embeddings 500, clock past it, Go retries",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.refreshRetry(ctx, b, sPy, idPy, sGo, idGo)
		},
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ran(st, tRefresh, sGo), refreshed(st, 1))
		}},
	{name: "M2-go-py", what: "Go parks a refresh on an embeddings 500, clock past it, Python retries",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.refreshRetry(ctx, b, sGo, idGo, sPy, idPy)
		},
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ran(st, tRefresh, sPy), refreshed(st, 1))
		}},
	{name: "M3-py-go", what: "Python defers an automatic refresh within the minimum interval, Go runs it when due",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.refreshDefer(ctx, b, sPy, idPy, sGo, idGo)
		},
		expect: func(st *h8State, _ bool) []string { return refreshed(st, 1) }},
	{name: "M3-go-py", what: "Go defers an automatic refresh within the minimum interval, Python runs it when due",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.refreshDefer(ctx, b, sGo, idGo, sPy, idPy)
		},
		expect: func(st *h8State, _ bool) []string { return refreshed(st, 1) }},
	{name: "M4", what: "Go's consolidation queues the refresh of a stale model; all three events are delivered",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.refreshAfterConsolidation(ctx, b) },
		expect: func(st *h8State, _ bool) []string {
			p := slices.Concat(refreshed(st, 1), delivered(st, 0))
			if st.goClaims(tRefresh) && st.Exec["go:"+tRefresh] == 0 {
				p = append(p, "Go did not run the refresh its consolidation queued")
			}
			return p
		}},
	{name: "M5-py-go", what: "kill -9 of Python in a held refresh; Go starts with the same id, recovers and finishes it",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.refreshCrash(ctx, b, sPy, idPy, sGo) },
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ran(st, tRefresh, sGo), refreshed(st, 1), delivered(st, 0))
		}},
	{name: "M5-go-py", what: "kill -9 of Go in a held refresh; Python starts with the same id, recovers and finishes it",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.refreshCrash(ctx, b, sGo, idGo, sPy) },
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ran(st, tRefresh, sPy), refreshed(st, 1), delivered(st, 0))
		}},
	{name: "W1-py-go", what: "a delivery queued by Python's retain, sent by Go",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.seq(ctx, f.hookSetup(b, sPy), f.runW(sGo, idGo), f.drain())
		},
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sGo), delivered(st, 0)) }},
	{name: "W1-go-py", what: "a delivery queued by Go's retain, sent by Python",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.seq(ctx, f.hookSetup(b, sGo), f.runW(sPy, idPy), f.drain())
		},
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sPy), delivered(st, 0)) }},
	{name: "W2-py-go", what: "Python parks a delivery on a 503, clock past it, Go delivers it",
		run:    func(ctx context.Context, f *fleet8, b string) error { return f.hookRetry(ctx, b, sPy, idPy, sGo, idGo) },
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sGo), delivered(st, 1)) }},
	{name: "W2-go-py", what: "Go parks a delivery on a 503, clock past it, Python delivers it",
		run:    func(ctx context.Context, f *fleet8, b string) error { return f.hookRetry(ctx, b, sGo, idGo, sPy, idPy) },
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sPy), delivered(st, 1)) }},
	{name: "W3-py-go", what: "kill -9 of Python while the receiver holds a delivery; Go recovers it and sends it again",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.hookCrash(ctx, b, sPy, idPy, sGo, false)
		},
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sGo), delivered(st, 1)) }},
	{name: "W3-go-py", what: "kill -9 of Go while the receiver holds a delivery; Python recovers it and sends it again",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.hookCrash(ctx, b, sGo, idGo, sPy, false)
		},
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sPy), delivered(st, 1)) }},
	{name: "W4-py-go", what: "kill -9 of Python after the receiver's 200 and before the outcome is written; Go sends it again",
		run:    func(ctx context.Context, f *fleet8, b string) error { return f.hookCrash(ctx, b, sPy, idPy, sGo, true) },
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sGo), delivered(st, 1)) }},
	{name: "W4-go-py", what: "kill -9 of Go after the receiver's 200 and before the outcome is written; Python sends it again",
		run:    func(ctx context.Context, f *fleet8, b string) error { return f.hookCrash(ctx, b, sGo, idGo, sPy, true) },
		expect: func(st *h8State, _ bool) []string { return slices.Concat(ran(st, tHook, sPy), delivered(st, 1)) }},
	{name: "X1", what: "both workers at once over eight refreshes and the deliveries of six retains; kill -9 of the one holding a refresh, then of the one holding a delivery",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.fleetRace(ctx, b) },
		expect: func(st *h8State, _ bool) []string {
			return slices.Concat(ranBoth(st, tRefresh), ranBoth(st, tHook), refreshed(st, 8), delivered(st, 1))
		}},
	{name: "N1", what: "the requests that make Python queue a task Go does not run, sent through hsfront with Python serving MCP: none is queued",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.unportedRequests(ctx, b) },
		expect: func(st *h8State, _ bool) []string {
			if q := st.Notes["queued_for_python_only"]; q != "" {
				return []string{"the hybrid queued " + q}
			}
			return nil
		}},
}
