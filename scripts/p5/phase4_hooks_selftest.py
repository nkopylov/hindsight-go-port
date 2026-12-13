"""Self-test of scripts/p5/phase4-hooks.tsv: each hook regex hits its declaration shapes and none of the mentions."""

import re
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import preflight as pf

rows = {ln.split("\t")[0]: ln.split("\t")[3] for ln in (HERE / "phase4-hooks.tsv").read_text(encoding="utf-8").splitlines()
        if ln.strip() and not ln.startswith("#")}
NEG = '''// refresh_mental_model RefreshMentalModel( OnTaskWallTimeout( type StaleChecker interface
/* case "refresh_mental_model":
type MentalModelHook interface */
var tasksBoundToBank = []string{"batch_retain", "refresh_mental_model"}
type Config struct {
	RetainWallTimeout int
	MentalModelRefreshLLMModel *string
	ConsolidationWallTimeout int
}
func f() { stale := true; log("stale mental model"); x.RefreshMentalModel(ctx); _ = "case \\"refresh_mental_model\\":" }
func g() { if t.Type == "refresh_mental_model" && t.HasOperation { return } }
func (e *Executor) wallTimeout() {}
func i() { log("mentalmodels.New(e).ComputeIsStale("); stale, _ = l.mentalModelIsStale(ctx, b, id) }
type MentalModelRefreshError struct{ Msg string }
type WallTimeoutError struct{ Message string }
type StaleError struct{}
func h(t *Task) {
	switch payloadString(t, "type") {
	case "refresh_mental_model":
	}
}
var ceilings = map[string]ceiling{
	"refresh_mental_model": {envVar: "HINDSIGHT_API_REFLECT_WALL_TIMEOUT"},
}
'''
POS = {
    "dispatcher-refresh-route": [('var notPorted = []string{"file_convert_retain", "import_documents",\n'
                                  '\t"clone_bank", "consolidation", "refresh_mental_model",\n\t"webhook_delivery"}'),
                                 ('var ported = []portedTask{\n\t{operationType: "refresh_mental_model", '
                                  'taskType: "refresh_mental_model", run: (*Executor).refresh},\n}')],
    "dispatcher-refresh-iface": ['type MentalModelRefresher interface {\n\tRefreshMentalModel(ctx context.Context, t *Task) error\n}',
                                 'type X interface {\n\tRefreshMentalModel(ctx context.Context) error\n}',
                                 'type MentalModelHandler func(ctx context.Context) error'],
    "wall-timeout-callback": ['func (w *Worker) OnTaskWallTimeout(taskType string, fn func()) {}',
                              'func RegisterWallTimeoutCallback(t string, f Callback) {}',
                              'type Hooks struct {\n\tOnWallTimeout map[string]func(ctx context.Context)\n}'],
    "consolidation-mm-trigger": ['type MentalModelTrigger interface {\n\tTrigger(ctx context.Context) (int, error)\n}',
                                 'type Deps struct {\n\tRefresher tasks.MentalModelRefresher\n}'],
    "cron-staleness": ['type StalenessChecker interface {\n\tIsStale(ctx context.Context, id string) (bool, error)\n}',
                       'type I interface {\n\tIsStale(ctx context.Context) (bool, error)\n}',
                       'type Loop struct {\n\tStaleness StalenessChecker\n}',
                       'func (l *Loop) f() {\n\tstale, err = mentalmodels.New(e, nil, nil).ComputeIsStale(ctx, c.Conn, bankID, r)'],
}

bad = 0
for cid, pat in rows.items():
    m = re.search(pat, pf.go_code(NEG), re.MULTILINE)
    if m:
        print("FALSE POSITIVE", cid, repr(m[0]))
        bad += 1
    for src in POS.get(cid) or ["<no positive sample>"]:
        if not re.search(pat, pf.go_code(src), re.MULTILINE):
            print("MISS", cid, repr(src))
            bad += 1
print(f"phase4 hook selftest: {len(rows)} hooks, {sum(map(len, POS.values()))} positives, {len(NEG.splitlines())}-line negative corpus, {bad} problems")
sys.exit(1 if bad else 0)
