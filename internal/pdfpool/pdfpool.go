// Package pdfpool runs PDFium, which is WebAssembly here, for the packages that read PDF files.
package pdfpool

import (
	"context"
	"errors"
	"io"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

const (
	// memoryPages is 512 MiB in pages of 64 KiB, for one file.
	memoryPages = 8_192
	atOnce      = 2
	// compileGCPercent holds down the garbage of the compiler, which otherwise doubles 250 MB.
	compileGCPercent = 25
)

// ErrTimeout is Run's answer for work that took longer than its limit.
var ErrTimeout = errors.New("PDFium took too long")

// pool compiles PDFium at the first PDF. The module gets no file system.
var pool = sync.OnceValues(func() (pdfium.Pool, error) {
	before := debug.SetGCPercent(compileGCPercent)
	defer debug.FreeOSMemory()
	defer debug.SetGCPercent(before)
	return webassembly.Init(webassembly.Config{
		Context:  experimental.WithCompilationWorkers(context.Background(), min(runtime.GOMAXPROCS(0), 4)),
		MaxTotal: atOnce,
		FSConfig: wazero.NewFSConfig(),
		RuntimeConfig: wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithCloseOnContextDone(true).
			WithMemoryLimitPages(memoryPages),
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
})

// Run gives fn an instance of its own and stops it when ctx ends or the limit passes; waiting for
// an instance does not count.
func Run(ctx context.Context, limit time.Duration, fn func(pdfium.Pdfium) error) (err error) {
	p, err := pool()
	if err != nil {
		return err
	}
	in, err := p.GetInstanceWithContext(ctx)
	if err != nil {
		return err
	}
	inner, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	killed := make(chan struct{})
	stop := context.AfterFunc(inner, func() {
		defer close(killed)
		_ = in.Kill()
	})
	defer func() {
		if stop() {
			_ = in.Close()
			return
		}
		<-killed
		if err != nil {
			if err = ctx.Err(); err == nil {
				err = ErrTimeout
			}
		}
	}()
	return fn(in)
}

// Crashed tells whether err is a trap of the module, after which its instance is of no use.
func Crashed(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "wasm error") || strings.Contains(err.Error(), "module closed"))
}
