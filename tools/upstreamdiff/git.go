package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Git runs read-only git commands in one repository and caches blobs.
type Git struct {
	Dir   string
	blobs map[string]*blob
}

type blob struct {
	data []byte
	ok   bool
}

func (g *Git) run(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", g.Dir, "-c", "core.quotepath=off"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Resolve returns the commit sha of a ref.
func (g *Git) Resolve(ref string) (string, error) {
	out, err := g.run("rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("unknown ref %q: %w", ref, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Show returns a file at a commit; ok is false when the file does not exist there.
func (g *Git) Show(commit, path string) ([]byte, bool, error) {
	if g.blobs == nil {
		g.blobs = map[string]*blob{}
	}
	key := commit + ":" + path
	if b, ok := g.blobs[key]; ok {
		return b.data, b.ok, nil
	}
	out, err := g.run("ls-tree", commit, "--", path)
	if err != nil {
		return nil, false, err
	}
	b := &blob{}
	if len(bytes.TrimSpace(out)) > 0 {
		if b.data, err = g.run("show", key); err != nil {
			return nil, false, err
		}
		b.ok = true
	}
	g.blobs[key] = b
	return b.data, b.ok, nil
}

// Change is one file of a diff.
type Change struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
}

// DiffFiles lists the files changed between two commits under paths, without rename detection.
func (g *Git) DiffFiles(from, to string, paths []string) ([]Change, error) {
	ns, err := g.run(append([]string{"diff", "--no-renames", "--name-status", from, to, "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	num, err := g.run(append([]string{"diff", "--no-renames", "--numstat", from, to, "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	stats := map[string][3]int{}
	for line := range strings.SplitSeq(strings.TrimRight(string(num), "\n"), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			continue
		}
		a, errA := strconv.Atoi(f[0])
		d, errD := strconv.Atoi(f[1])
		bin := 0
		if errA != nil || errD != nil {
			bin = 1
		}
		stats[f[2]] = [3]int{a, d, bin}
	}
	var out []Change
	for line := range strings.SplitSeq(strings.TrimRight(string(ns), "\n"), "\n") {
		f := strings.SplitN(line, "\t", 2)
		if len(f) != 2 {
			continue
		}
		s := stats[f[1]]
		out = append(out, Change{Path: f[1], Status: f[0], Added: s[0], Deleted: s[1], Binary: s[2] == 1})
	}
	return out, nil
}

// LogEntry is one commit of a range with its files.
type LogEntry struct {
	SHA     string
	Parent  string
	Date    string
	Subject string
	Files   []Change
}

// Log lists the commits of from..to that touch paths, oldest first.
func (g *Git) Log(from, to string, paths []string) ([]LogEntry, error) {
	out, err := g.run(append([]string{"log", "--reverse", "--no-renames", "--format=%x1e%H%x1f%P%x1f%as%x1f%s",
		"--name-status", from + ".." + to, "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	var entries []LogEntry
	for rec := range strings.SplitSeq(string(out), "\x1e") {
		if strings.TrimSpace(rec) == "" {
			continue
		}
		head, body, _ := strings.Cut(rec, "\n")
		f := strings.SplitN(head, "\x1f", 4)
		if len(f) != 4 {
			return nil, fmt.Errorf("git log: bad record %q", head)
		}
		e := LogEntry{SHA: f[0], Date: f[2], Subject: f[3]}
		if ps := strings.Fields(f[1]); len(ps) > 0 {
			e.Parent = ps[0]
		}
		for line := range strings.SplitSeq(body, "\n") {
			st, p, ok := strings.Cut(line, "\t")
			if ok {
				e.Files = append(e.Files, Change{Path: p, Status: st})
			}
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// ListTree lists the files under a path at a commit.
func (g *Git) ListTree(commit, path string) ([]string, error) {
	out, err := g.run("ls-tree", "-r", "--name-only", commit, "--", path)
	if err != nil {
		return nil, err
	}
	var files []string
	for l := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		if l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}
