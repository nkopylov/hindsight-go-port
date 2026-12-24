package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Op is what an operation does to a bank, for the operation validator: a plugin.BankRead, a plugin.BankWrite or
// Unasked.
type Op any

// Unasked is an operation the validator is not asked about under a name of its own; the text says why.
type Unasked string

// Reasons of Unasked.
const (
	OwnHook  Unasked = "the operation calls a hook of its own"
	NoBank   Unasked = "no bank is touched"
	AskedYet Unasked = "the operation around it asked"
	NoHook   Unasked = "Hindsight has no hook for it"
)

type (
	subOperationKey struct{}
	operationIDKey  struct{}
	unscopedKey     struct{}
)

// Authorized marks what an operation does as a part of itself: the validator was asked about the whole.
func Authorized(ctx context.Context) context.Context {
	return context.WithValue(ctx, subOperationKey{}, true)
}

// IsAuthorized is whether ctx is inside an operation that the validator was asked about.
func IsAuthorized(ctx context.Context) bool { return ctx.Value(subOperationKey{}) != nil }

// ServerOwned marks work whose results belong to the server and not to the caller, so no limit by tags applies.
func ServerOwned(ctx context.Context) context.Context {
	return context.WithValue(ctx, unscopedKey{}, true)
}

// WithOperation is ctx for the work of a background operation.
func WithOperation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, operationIDKey{}, id)
}

// Actor is who an operation is for, as plugins see it.
func Actor(ctx context.Context, rc *RequestContext) plugin.Actor {
	c := apikey.CallerFrom(ctx)
	a := plugin.Actor{Caller: plugin.Caller{Schema: c.Schema, TenantID: c.TenantID, KeyID: c.KeyID, Data: c.Data}, SubOperation: IsAuthorized(ctx)}
	a.OperationID, _ = ctx.Value(operationIDKey{}).(string)
	if rc != nil {
		a.Request = plugin.Request{Headers: rc.Headers, MCP: rc.MCP}
		if rc.APIKey != nil {
			a.APIKey = *rc.APIKey
		}
		a.Internal = rc.Internal
	}
	return a
}

// Ask runs a hook that may refuse. Its name is that of Hindsight's metric.
func (e *Engine) Ask(ctx context.Context, name string, hook func(v plugin.OperationValidator) error) error {
	if e == nil || e.Validator == nil {
		return nil
	}
	defer e.timeHook(ctx, name, "pre")()
	return Refused(hook(e.Validator))
}

// Refused turns a plugin's *Rejection into the answer of the API.
func Refused(err error) error {
	var r *plugin.Rejection
	if !errors.As(err, &r) {
		return err
	}
	v := &ErrValidation{Status: r.Status, Reason: r.Reason}
	if v.Status == 0 {
		v.Status = 403
	}
	if v.Reason == "" {
		v.Reason = "Operation not allowed"
	}
	return v
}

// Tell runs a hook after an operation: its error is logged and changes nothing.
func (e *Engine) Tell(ctx context.Context, name string, hook func(v plugin.OperationValidator) error) {
	if e == nil || e.Validator == nil {
		return
	}
	defer e.timeHook(ctx, name, "post")()
	if err := hook(e.Validator); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Post-%s hook error (non-fatal): %v", strings.ReplaceAll(name, "_", "-"), err))
	}
}

func (e *Engine) timeHook(ctx context.Context, name, phase string) func() {
	if name == "precheck" || strings.HasPrefix(name, "filter_") || strings.HasPrefix(name, "resolve_") || name == "on_session_turns_appended" {
		phase = "other"
	}
	start := clock.MonoNow()
	return func() {
		if e.HookTimer != nil {
			e.HookTimer(ctx, name, phase, clock.Since(start))
		}
	}
}

// HookTimer records how long one hook of the validator took.
type HookTimer func(ctx context.Context, operation, phase string, d time.Duration)

// askBank asks the validator about op on bank. Work the server does by itself is not asked about.
func (e *Engine) askBank(ctx context.Context, rc *RequestContext, bank string, op Op) error {
	if e == nil || e.Validator == nil || rc.Internal || IsAuthorized(ctx) {
		return nil
	}
	switch op := op.(type) {
	case plugin.BankRead:
		return e.Ask(ctx, "bank_read", func(v plugin.OperationValidator) error {
			return v.ValidateBankRead(ctx, &plugin.BankReadRequest{By: Actor(ctx, rc), Bank: bank, Operation: op})
		})
	case plugin.BankWrite:
		return e.Ask(ctx, "bank_write", func(v plugin.OperationValidator) error {
			return v.ValidateBankWrite(ctx, &plugin.BankWriteRequest{By: Actor(ctx, rc), Bank: bank, Operation: op})
		})
	case Unasked:
		return nil
	}
	return fmt.Errorf("engine: %T is no operation", op)
}

// AskBank asks about ops on the bank, in this order.
func (e *Engine) AskBank(ctx context.Context, rc *RequestContext, bank string, ops ...Op) error {
	for _, op := range ops {
		if err := e.askBank(ctx, rc, bank, op); err != nil {
			return err
		}
	}
	return nil
}

// askCaller runs a hook for the operation of a caller: nobody asks about the server's own work.
func (e *Engine) askCaller(ctx context.Context, rc *RequestContext, name string, hook func(v plugin.OperationValidator, by plugin.Actor) error) error {
	if e == nil || e.Validator == nil || rc == nil || rc.Internal || IsAuthorized(ctx) {
		return nil
	}
	return e.Ask(ctx, name, func(v plugin.OperationValidator) error { return hook(v, Actor(ctx, rc)) })
}

// AskCreateBank asks whether the caller may create the bank.
func (e *Engine) AskCreateBank(ctx context.Context, rc *RequestContext, bank string) error {
	return e.askCaller(ctx, rc, "create_bank", func(v plugin.OperationValidator, by plugin.Actor) error {
		return v.ValidateCreateBank(ctx, by, bank)
	})
}

// AskModelGet asks whether the caller may read the text of a mental model.
func (e *Engine) AskModelGet(ctx context.Context, rc *RequestContext, bank, model string) error {
	return e.askCaller(ctx, rc, "mental_model_get", func(v plugin.OperationValidator, by plugin.Actor) error {
		return v.ValidateMentalModelGet(ctx, by, bank, model)
	})
}

// AskModelRefresh asks whether the caller may refresh a mental model.
func (e *Engine) AskModelRefresh(ctx context.Context, rc *RequestContext, bank, model string) error {
	return e.askCaller(ctx, rc, "mental_model_refresh", func(v plugin.OperationValidator, by plugin.Actor) error {
		return v.ValidateMentalModelRefresh(ctx, by, bank, model)
	})
}

// Precheck asks about a costly request before its body is read.
func (e *Engine) Precheck(ctx context.Context, rc *RequestContext, bank string, op plugin.PrecheckOperation, contentLength int64) error {
	if e == nil || e.Validator == nil {
		return nil
	}
	ctx, err := e.authenticate(ctx, rc)
	if err != nil {
		return err
	}
	return e.askCaller(ctx, rc, "precheck", func(v plugin.OperationValidator, by plugin.Actor) error {
		return v.Precheck(ctx, &plugin.PrecheckRequest{By: by, Bank: bank, Operation: op, ContentLength: contentLength})
	})
}

// AskPages asks about a read of pages or mental models that filters by tags; the validator may change the filter in r.
func (e *Engine) AskPages(ctx context.Context, rc *RequestContext, r *plugin.BankReadRequest) error {
	return e.askCaller(ctx, rc, "bank_read", func(v plugin.OperationValidator, by plugin.Actor) error {
		r.By = by
		return v.ValidateBankRead(ctx, r)
	})
}

// validatorScope adds the limits by tags that the validator sets for the caller in a bank.
func (e *Engine) validatorScope(ctx context.Context, rc *RequestContext, bank string, s Scope) (Scope, error) {
	if e.Validator == nil || rc.Internal || bank == "" {
		return s, nil
	}
	by := Actor(ctx, rc)
	var read []tags.Group
	var write []string
	if err := e.Ask(ctx, "resolve_tag_scope", func(v plugin.OperationValidator) (err error) {
		read, err = v.ReadScope(ctx, by, bank)
		return err
	}); err != nil {
		return s, err
	}
	if err := e.Ask(ctx, "resolve_write_tag_scope", func(v plugin.OperationValidator) (err error) {
		write, err = v.WriteScope(ctx, by, bank)
		return err
	}); err != nil {
		return s, err
	}
	s.Read = append(s.Read[:len(s.Read):len(s.Read)], read...)
	if write != nil {
		s.write = append(s.write[:len(s.write):len(s.write)], write)
	}
	return s, nil
}
