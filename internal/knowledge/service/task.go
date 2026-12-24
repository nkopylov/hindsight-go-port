package service

import (
	"context"
)

// job is a running background step of a batch.
type job struct {
	done chan struct{}
	err  error
}

func start(fn func() error) *job {
	j := &job{done: make(chan struct{})}
	go func() {
		defer close(j.done)
		j.err = fn()
	}()
	return j
}

// waitAll waits for every job and answers the first error in their order.
func waitAll(jobs []*job) error {
	var first error
	for _, j := range jobs {
		if <-j.done; j.err != nil && first == nil {
			first = j.err
		}
	}
	return first
}

// together runs the steps, at most limit at a time, and answers the first error in their order.
func together(limit int, steps []func() error) error {
	slots := make(chan struct{}, limit)
	jobs := make([]*job, len(steps))
	for i, step := range steps {
		slots <- struct{}{}
		jobs[i] = start(func() error {
			defer func() { <-slots }()
			return step()
		})
	}
	return waitAll(jobs)
}

type semaphore chan struct{}

func (s semaphore) take(ctx context.Context) error {
	select {
	case s <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s semaphore) give() { <-s }
