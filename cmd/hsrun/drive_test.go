package main

import "testing"

func TestDriveSQLCanon(t *testing.T) {
	for in, want := range map[string]string{
		"BEGIN;":                             "BEGIN",
		"begin":                              "BEGIN",
		"commit":                             "COMMIT",
		"SAVEPOINT sp_1":                     "SAVEPOINT",
		"SAVEPOINT __asyncpg_savepoint_1__;": "SAVEPOINT",
		"release savepoint sp_1":             "RELEASE SAVEPOINT",
		"ROLLBACK TO SAVEPOINT __asyncpg_savepoint_2__": "ROLLBACK TO SAVEPOINT",
		"SELECT 1 FROM x WHERE":                         "SELECT 1 FROM x WHERE",
		"BEGINNING":                                     "BEGINNING",
	} {
		if got := sqlCanon(in); got != want {
			t.Errorf("sqlCanon(%q) = %q, want %q", in, got, want)
		}
	}
	for q, noise := range map[string]bool{
		"SELECT current_setting('jit') AS cur, set_config('jit', 'off', false) AS new": true,
		"RESET ALL": true,
		"SELECT original_text FROM <schema>.documents WHERE id = $1": false,
	} {
		if sqlNoise(q) != noise {
			t.Errorf("sqlNoise(%q) != %t", q, noise)
		}
	}
}
