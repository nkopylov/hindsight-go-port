package drivertest

import (
	"context"
	"errors"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// OpMockLLMFailOn makes the retain MockLLM raise RuntimeError(message) from the first call whose
// messages contain marker on (the sticky mock exception); OpMockLLMReset undoes it.
const (
	OpMockLLMFailOn = "mock_llm_fail_on"
	OpMockLLMReset  = "mock_llm_reset"
)

func init() {
	Register(OpMockLLMFailOn, mockLLMFailOn)
	Register(OpMockLLMReset, mockLLMReset)
}

type failOn struct {
	*mock.LLM
	marker string
	err    error
}

func (f *failOn) Call(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	for _, m := range p.Messages {
		if strings.Contains(m.Content, f.marker) {
			f.SetMockException(f.err)
			break
		}
	}
	return f.LLM.Call(ctx, p)
}

func retainMock(e *Env) (*llm.Provider, *mock.LLM, error) {
	rl, err := retainLLMOf(e)
	if err != nil {
		return nil, nil, err
	}
	switch impl := rl.provider.Impl.(type) {
	case *mock.LLM:
		return rl.provider, impl, nil
	case *failOn:
		return rl.provider, impl.LLM, nil
	}
	return nil, nil, errors.Join(ErrNotImplemented, errors.New("the retain LLM is not a MockLLM"))
}

func mockLLMFailOn(_ context.Context, e *Env, a map[string]any) (any, error) {
	marker, err := String(a, "marker")
	if err != nil {
		return nil, err
	}
	msg, err := String(a, "message")
	if err != nil {
		return nil, err
	}
	p, m, err := retainMock(e)
	if err != nil {
		return nil, err
	}
	p.Impl = &failOn{LLM: m, marker: marker, err: &pyval.Exception{Class: "RuntimeError", Msg: msg}}
	return nil, nil
}

func mockLLMReset(_ context.Context, e *Env, _ map[string]any) (any, error) {
	p, m, err := retainMock(e)
	if err != nil {
		return nil, err
	}
	m.SetMockException(nil)
	p.Impl = m
	return nil, nil
}
