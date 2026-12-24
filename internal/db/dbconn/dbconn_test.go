package dbconn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// The test binary is its own password command: it notes each call and prints the file "answer".
func TestMain(m *testing.M) {
	if dir := os.Getenv("DBCONN_TEST_DIR"); dir != "" {
		f, _ := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		_, _ = fmt.Fprintln(f, strings.Join(os.Args[1:], " "))
		time.Sleep(50 * time.Millisecond)
		b, err := os.ReadFile(filepath.Join(dir, "answer"))
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "a secret detail")
			os.Exit(3)
		}
		if string(b) == "hang" {
			time.Sleep(time.Minute)
		}
		fmt.Print(string(b))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type command struct{ dir string }

func use(t *testing.T, answer string, args ...string) command {
	c := command{t.TempDir()}
	t.Setenv("DBCONN_TEST_DIR", c.dir)
	c.answer(answer)
	UseCommand(append([]string{os.Args[0]}, args...))
	t.Cleanup(func() { UseCommand(nil) })
	return c
}

func (c command) answer(s string) {
	if err := os.WriteFile(filepath.Join(c.dir, "answer"), []byte(s), 0o600); err != nil {
		panic(err)
	}
}

func (c command) calls() []string {
	b, _ := os.ReadFile(filepath.Join(c.dir, "calls"))
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func credentials(t *testing.T, url string) (host, user, password, database string, err error) {
	t.Helper()
	cfg, err := parse(url)
	if err != nil {
		t.Fatal(err)
	}
	err = Credentials(context.Background(), cfg)
	return cfg.Host, cfg.User, cfg.Password, cfg.Database, err
}

func TestNoCommandKeepsThePassword(t *testing.T) {
	if _, _, pw, _, err := credentials(t, "postgresql://u:old@h/db"); pw != "old" || err != nil {
		t.Errorf("%q %v", pw, err)
	}
}

func TestPasswordOfACommand(t *testing.T) {
	c := use(t, "p w=/@\n", "{host}:{port}", "{user}", "{database}", "$HOME;ls")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if host, user, pw, db, err := credentials(t, "postgresql+asyncpg://u:old@h:6543/db?ssl=require"); host+user+db != "hudb" || pw != "p w=/@" || err != nil {
				t.Errorf("%q %q %q %q %v", host, user, pw, db, err)
			}
		})
	}
	wg.Wait()
	if got := c.calls(); len(got) != 1 || got[0] != "h:6543 u db $HOME;ls" {
		t.Errorf("calls %q, want one", got)
	}
	if _, _, _, _, err := credentials(t, "postgresql://u@replica/db"); err != nil || len(c.calls()) != 2 {
		t.Errorf("another server: %v, calls %q", err, c.calls())
	}
}

func TestURLOfACommand(t *testing.T) {
	use(t, "postgresql+asyncpg://new:secret@other:7000/db2?ssl=disable")
	if host, user, pw, db, err := credentials(t, "postgresql://u:old@h/db"); host != "other" || user != "new" || pw != "secret" || db != "db2" || err != nil {
		t.Errorf("%q %q %q %q %v", host, user, pw, db, err)
	}
}

func TestRefusedPasswordIsAskedForAgain(t *testing.T) {
	defer func(d time.Duration) { renewAfter = d }(renewAfter)
	c := use(t, "one")
	refused := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01"})
	read := func() string {
		_, _, pw, _, err := credentials(t, "postgresql://u@h/db")
		if err != nil {
			t.Fatal(err)
		}
		return pw
	}
	read()
	c.answer("two")
	if !Renew(refused) || read() != "two" {
		t.Error("the refused password stayed")
	}
	c.answer("three")
	if !Renew(refused) || read() != "two" {
		t.Error("the command ran again at once")
	}
	renewAfter = 0
	if !Renew(refused) || read() != "three" {
		t.Error("the refused password stayed")
	}
	if Renew(errors.New("other")) || Renew(nil) || Renew(&pgconn.PgError{Code: "53300"}) {
		t.Error("another error counts as a refused password")
	}
}

func TestFailingCommand(t *testing.T) {
	defer func(d time.Duration) { commandTimeout = d }(commandTimeout)
	commandTimeout = 2 * time.Second
	c := use(t, "")
	for answer, want := range map[string]string{"": "printed nothing", "a\nb": "more than one line", "hang": "no answer within", "postgresql://u:hidden@h:x/": "cannot be read"} {
		c.answer(answer)
		_, _, _, _, err := credentials(t, "postgresql://u@h/db")
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%q: %v", answer, err)
		}
		UseCommand([]string{os.Args[0]})
	}
	_ = os.Remove(filepath.Join(c.dir, "answer"))
	if _, _, _, _, err := credentials(t, "postgresql://u@h/db"); err == nil || !strings.Contains(err.Error(), "exit status 3") || strings.Contains(err.Error(), "secret") {
		t.Errorf("exit 3: %v", err)
	}
	UseCommand([]string{"/nonexistent"})
	if _, _, _, _, err := credentials(t, "postgresql://u@h/db"); err == nil || !strings.Contains(err.Error(), "HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND") {
		t.Errorf("no program: %v", err)
	}
}
