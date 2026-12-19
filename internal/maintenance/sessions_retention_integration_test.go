//go:build integration

package maintenance

import (
	"fmt"
	"testing"
)

func (v *env) session(bankID, sessionID, settings string, savedSeq int, turns ...int) {
	v.t.Helper()
	v.exec(`INSERT INTO public.sessions (bank_id, session_id, document_id, settings, saved_seq, last_seq)
        VALUES ($1, $2, $2, $3::jsonb, $4, $5)`, bankID, sessionID, settings, savedSeq, len(turns))
	for _, seq := range turns {
		v.exec(`INSERT INTO public.session_turns (bank_id, session_id, seq, role, created_at, text, message_id)
            VALUES ($1, $2, $3, 'user', now() - interval '30 days', 'hi', $4)`, bankID, sessionID, seq, fmt.Sprint(seq))
		v.exec(`INSERT INTO public.session_moments (bank_id, session_id, seq, at, record)
            VALUES ($1, $2, $3, now() - interval '30 days', '{}'::jsonb)`, bankID, sessionID, seq)
	}
}

// test_retention_removes_old_moments_and_saved_turns_never_an_unsaved_one and
// test_retention_removes_old_turns_of_a_session_that_does_not_save (test_sessions.py).
func TestSessionRetention(t *testing.T) {
	v := newEnv(t)
	b := v.bank("ret", "")
	v.session(b, "saves", `{"document": true}`, 1, 1, 2)
	v.session(b, "never-saves", `{"document": false}`, 0, 1)
	l := v.loop()
	if _, err := l.purgeExpired(v.ctx, "session_moments", "at", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := l.purgeExpired(v.ctx, "session_turns", "created_at", 7); err != nil {
		t.Fatal(err)
	}
	if got := v.strings(`SELECT session_id, seq FROM public.session_turns WHERE bank_id = $1 ORDER BY 1, 2`, b); len(got) != 1 || got[0] != "saves|2" {
		t.Errorf("turns left %v, want only the unsaved one", got)
	}
	if n := v.count(`SELECT count(*) FROM public.session_moments WHERE bank_id = $1`, b); n != 0 {
		t.Errorf("%d moments left", n)
	}
	if n := v.count(`SELECT count(*) FROM public.sessions WHERE bank_id = $1`, b); n != 2 {
		t.Errorf("%d session rows, want 2", n)
	}
}

func TestSessionRetentionRunsOnlyWithSessionsOn(t *testing.T) {
	v := newEnv(t)
	for _, c := range []struct {
		env  []string
		want bool
	}{
		{[]string{"HINDSIGHT_API_ENABLE_SESSIONS=true", "HINDSIGHT_API_SESSION_RETENTION_DAYS=7"}, true},
		{[]string{"HINDSIGHT_API_ENABLE_SESSIONS=false", "HINDSIGHT_API_SESSION_RETENTION_DAYS=7"}, false},
		{[]string{"HINDSIGHT_API_ENABLE_SESSIONS=true", "HINDSIGHT_API_SESSION_RETENTION_DAYS=0"}, false},
	} {
		v.e = openEngine(t, v.url, "public", c.env...)
		b := v.bank("ret", "")
		v.session(b, "s", `{"document": false}`, 0, 1)
		l := v.loop()
		if err := l.runRetention(v.ctx); err != nil {
			t.Fatal(err)
		}
		if gone := v.count(`SELECT count(*) FROM public.session_turns WHERE bank_id = $1`, b) == 0; gone != c.want {
			t.Errorf("%v: turn removed %v, want %v", c.env, gone, c.want)
		}
	}
}
