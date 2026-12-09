// Package stage carries the stage breadcrumb of a running worker task: the poller binds a Holder
// to the task's context, engine code names its current phase with Set, and the poller reads the
// last name when a wall-clock ceiling cuts the task off. Outside a worker task Set is a no-op.
package stage

import (
	"context"
	"sync"
)

// Holder is the current stage of one task, with an optional callback fired on every change.
type Holder struct {
	mu         sync.Mutex
	stage      string
	onProgress func()
}

// NewHolder is a holder reading name.
func NewHolder(name string) *Holder { return &Holder{stage: name} }

// Stage is the last stage set.
func (h *Holder) Stage() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stage
}

// SetOnProgress installs f, fired after every Set; nil removes it. f must not block.
func (h *Holder) SetOnProgress(f func()) {
	h.mu.Lock()
	h.onProgress = f
	h.mu.Unlock()
}

func (h *Holder) set(name string) {
	h.mu.Lock()
	h.stage = name
	f := h.onProgress
	h.mu.Unlock()
	if f != nil {
		f()
	}
}

type holderKey struct{}

// Bind is ctx carrying h.
func Bind(ctx context.Context, h *Holder) context.Context {
	return context.WithValue(ctx, holderKey{}, h)
}

func holder(ctx context.Context) *Holder {
	h, _ := ctx.Value(holderKey{}).(*Holder)
	return h
}

// Set names the current stage of the task ctx runs under.
func Set(ctx context.Context, name string) {
	if h := holder(ctx); h != nil {
		h.set(name)
	}
}

// Get is the current stage, false outside a worker task.
func Get(ctx context.Context) (string, bool) {
	if h := holder(ctx); h != nil {
		return h.Stage(), true
	}
	return "", false
}
