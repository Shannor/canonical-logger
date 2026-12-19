package clog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syncWriter is a mutex-protected io.Writer used so that concurrent goroutines
// (the test's background goroutine flushing its canonical line) can safely write
// to the capture buffer while the test reads from it after synchronization.
type syncWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := make([]byte, w.buf.Len())
	copy(b, w.buf.Bytes())
	return b
}

// captureBackground redirects the default slog logger to a thread-safe buffer
// for the duration of fn, then returns all JSON lines emitted.
func captureBackground(t *testing.T, fn func()) []map[string]any {
	t.Helper()
	w := &syncWriter{}
	orig := slog.Default()
	h := NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug})
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(orig) })

	fn()

	raw := w.Bytes()
	var lines []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal(line, &m))
		lines = append(lines, m)
	}
	return lines
}

// goWait sleeps briefly to allow a goroutine spawned by xlog.Go to execute its
// deferred flush() after its fn body returns.
func goWait() { time.Sleep(20 * time.Millisecond) }

// --- Run (standalone synchronous task) ---

func TestRun_StandaloneEmitsCanonicalLine(t *testing.T) {
	lines := captureBackground(t, func() {
		_ = Run(context.Background(), "startup-task", func(ctx context.Context) error { return nil })
	})

	require.Len(t, lines, 1)
	assert.Equal(t, "startup-task", lines[0]["job"])
	assert.Equal(t, "startup-task-success", lines[0]["message"], "outcome is recorded from fn's return value")
	assert.NotEmpty(t, lines[0]["latency"])
}

func TestRun_StandaloneContextHasBag(t *testing.T) {
	var captured *FieldBag
	captureBackground(t, func() {
		_ = Run(context.Background(), "bag-func", func(ctx context.Context) error {
			captured = BagFromContext(ctx)
			return nil
		})
	})
	require.NotNil(t, captured, "ctx passed to Run fn must have a FieldBag")
}

func TestRun_StandaloneFieldsAppearedInCanonicalLine(t *testing.T) {
	lines := captureBackground(t, func() {
		_ = Run(context.Background(), "fields-func", func(ctx context.Context) error {
			WithField(ctx, "records_synced", 7)
			return nil
		})
	})

	require.Len(t, lines, 1)
	assert.Equal(t, float64(7), lines[0]["records_synced"])
}

func TestRun_StandaloneRunsSynchronously(t *testing.T) {
	ran := false
	_ = Run(context.Background(), "sync-func", func(ctx context.Context) error {
		ran = true
		return nil
	})
	assert.True(t, ran, "Run must run fn before returning")
}

// --- RunFunc ---

func TestRunFunc_ReturnsCallable(t *testing.T) {
	fn := RunFunc("cron-job", func(ctx context.Context) error { return nil })
	require.NotNil(t, fn)
}

func TestRunFunc_EmitsCanonicalLine(t *testing.T) {
	lines := captureBackground(t, func() {
		RunFunc("my-cron", func(ctx context.Context) error { return nil })()
	})

	require.Len(t, lines, 1)
	assert.Equal(t, "my-cron", lines[0]["job"])
	assert.Equal(t, "my-cron-success", lines[0]["message"], "outcome is recorded from fn's return value")
}

func TestRunFunc_ContextHasBag(t *testing.T) {
	var captured *FieldBag
	captureBackground(t, func() {
		RunFunc("bag-cron", func(ctx context.Context) error {
			captured = BagFromContext(ctx)
			return nil
		})()
	})
	require.NotNil(t, captured, "ctx passed to RunFunc fn must have a FieldBag")
}

func TestRunFunc_FieldsAppearedInCanonicalLine(t *testing.T) {
	lines := captureBackground(t, func() {
		RunFunc("fields-cron", func(ctx context.Context) error {
			WithField(ctx, "users_processed", 10)
			return nil
		})()
	})

	require.Len(t, lines, 1)
	assert.Equal(t, float64(10), lines[0]["users_processed"])
}

func TestRunFunc_WarningsAreScopedToAnInvocation(t *testing.T) {
	lines := captureBackground(t, func() {
		firstRun := true
		run := RunFunc("sync-items", func(ctx context.Context) error {
			if firstRun {
				WithWarning(ctx, "itemMetadataUnavailable", nil)
				firstRun = false
			}
			return nil
		})
		run()
		run()
	})

	require.Len(t, lines, 2)
	assert.Equal(t, "WARN", lines[0]["level"])
	assert.Equal(t, "sync-items-success", lines[0]["message"])
	assert.Equal(t, []any{Fields{"code": "itemMetadataUnavailable"}}, lines[0]["warnings"])
	assert.Equal(t, "INFO", lines[1]["level"])
	assert.NotContains(t, lines[1], "warnings")
}

// --- Go ---

func TestGo_SpawnsGoroutine(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)

	captureBackground(t, func() {
		Go(context.Background(), "test-go", func(ctx context.Context) error {
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})
}

func TestGo_EmitsCanonicalLine(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)

	lines := captureBackground(t, func() {
		Go(context.Background(), "go-job", func(ctx context.Context) error {
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})

	require.Len(t, lines, 1)
	assert.Equal(t, "go-job", lines[0]["job"])
	assert.Equal(t, "go-job-success", lines[0]["message"], "outcome is recorded from fn's return value")
	assert.NotEmpty(t, lines[0]["latency"])
}

func TestGo_ContextHasBag(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	var captured *FieldBag

	captureBackground(t, func() {
		Go(context.Background(), "bag-go", func(ctx context.Context) error {
			captured = BagFromContext(ctx)
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})

	require.NotNil(t, captured)
}

func TestGo_ContextNotCancelledWhenParentCancelled(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	var innerErr error

	captureBackground(t, func() {
		Go(parent, "detach-go", func(ctx context.Context) error {
			cancel()
			time.Sleep(5 * time.Millisecond)
			innerErr = ctx.Err()
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})

	assert.NoError(t, innerErr, "goroutine context must not be cancelled when parent is cancelled")
}

func TestGo_ParentBagSnapshotted(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)

	lines := captureBackground(t, func() {
		parentCtx := NewContext(context.Background())
		WithField(parentCtx, "actor_id", "u1")
		Group(parentCtx, "campaign").Fields(Fields{"id": "c1"})

		Go(parentCtx, "child-go", func(ctx context.Context) error {
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})

	require.Len(t, lines, 1)
	parent, ok := lines[0]["parent"].(map[string]any)
	require.True(t, ok, "canonical line must contain a 'parent' group with the parent bag snapshot")
	assert.Equal(t, "u1", parent["actor_id"])
	campaign, ok := parent["campaign"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "c1", campaign["id"])
}

func TestGo_StructuredWarningsUseTheirOwningScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		handler := NewJSONHandler(&buf, &slog.HandlerOptions{
			ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
				if attr.Key == "upstreamDetail" && slices.Equal(groups, []string{"worker", "request"}) {
					return slog.Attr{}
				}
				return attr
			},
		})
		ctx := NewContextWithLogger(t.Context(), slog.New(handler).WithGroup("worker"))
		require.NoError(t, Run(ctx, "queue-job", func(ctx context.Context) error {
			Group(ctx, "request").Warning("requestMetadataUnavailable", Fields{
				"upstreamDetail": "example internal diagnostic",
			})
			Go(ctx, "process-job", func(ctx context.Context) error {
				Go(ctx, "verify-job", func(context.Context) error { return nil })
				return nil
			})
			Go(ctx, "retry-job", func(ctx context.Context) error {
				WithWarning(ctx, "retryMetadataUnavailable", nil)
				return errors.New("job failed")
			})
			Go(ctx, "sync-items", func(ctx context.Context) error {
				return LoopRollupWithOptions(ctx, "items", []int{1, 2}, LoopOptions{
					Concurrency: 2,
					MaxWarnings: 1,
				}, func(ctx context.Context, _ int, _ int) error {
					WithWarning(ctx, "itemMetadataUnavailable", nil)
					return nil
				})
			})
			return nil
		}))
		synctest.Wait()

		assert.NotContains(t, buf.String(), "example internal diagnostic")
		lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
		require.Len(t, lines, 5)
		byMessage := make(map[string]Fields, len(lines))
		for _, line := range lines {
			var event Fields
			require.NoError(t, json.Unmarshal(line, &event))
			byMessage[event["message"].(string)] = event
		}
		assert.Equal(t, "WARN", byMessage["queue-job-success"]["level"])
		assert.Equal(t, "INFO", byMessage["process-job-success"]["level"])
		assert.Equal(t, "INFO", byMessage["verify-job-success"]["level"])
		failed := byMessage["retry-job-failure"]
		assert.Equal(t, "ERROR", failed["level"])
		assert.Equal(t, []any{Fields{"code": "retryMetadataUnavailable"}}, failed["worker"].(Fields)["warnings"])
		parent := byMessage["verify-job-success"]["worker"].(Fields)["parent"].(Fields)["parent"].(Fields)
		assert.Equal(t, []any{Fields{"code": "requestMetadataUnavailable"}}, parent["request"].(Fields)["warnings"])
		batch := byMessage["sync-items-success"]
		assert.Equal(t, "WARN", batch["level"])
		rollup := batch["worker"].(Fields)["items"].(Fields)
		assert.Equal(t, float64(2), rollup["warned"])
		assert.Equal(t, float64(1), rollup["omittedWarnings"])
		samples := rollup["warningSamples"].([]any)
		require.Len(t, samples, 1)
		assert.Equal(t, []any{Fields{"code": "itemMetadataUnavailable"}}, samples[0].(Fields)["warnings"])
	})
}

func TestGo_NilParentBag_NoParentGroup(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)

	lines := captureBackground(t, func() {
		Go(context.Background(), "no-parent-go", func(ctx context.Context) error {
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})

	require.Len(t, lines, 1)
	assert.NotContains(t, lines[0], "parent")
}

// --- Go panic recovery ---

func TestGo_RecoversPanic_EmitsErrorLog(t *testing.T) {
	lines := captureBackground(t, func() {
		var wg sync.WaitGroup
		wg.Add(1)

		Go(context.Background(), "panic-job", func(ctx context.Context) error {
			defer wg.Done()
			panic("something went wrong")
		})
		wg.Wait()
		goWait()
	})

	require.Len(t, lines, 2, "expected error log + canonical log line")

	var errorLine map[string]any
	var canonicalLine map[string]any
	for _, l := range lines {
		if l["message"] == "recovered panic in background goroutine" {
			errorLine = l
		} else {
			canonicalLine = l
		}
	}

	require.NotNil(t, errorLine, "must emit an error-level log")
	assert.Contains(t, errorLine["error"], "panic in background goroutine")
	assert.Contains(t, errorLine["error"], "something went wrong")
	assert.Equal(t, "panic-job", errorLine["job"])
	assert.Equal(t, "recovered panic in background goroutine", errorLine["message"])

	require.NotNil(t, canonicalLine, "must still emit canonical log line")
	assert.Equal(t, "panic-job", canonicalLine["job"])
}

func TestGo_RecoversPanic_SetsResult(t *testing.T) {
	lines := captureBackground(t, func() {
		var wg sync.WaitGroup
		wg.Add(1)

		Go(context.Background(), "panic-result", func(ctx context.Context) error {
			defer wg.Done()
			panic("bad data")
		})
		wg.Wait()
		goWait()
	})

	require.Len(t, lines, 2)

	var canonicalLine map[string]any
	for _, l := range lines {
		if l["message"] == "panic-result-failure" {
			canonicalLine = l
		}
	}
	require.NotNil(t, canonicalLine)
	assert.Contains(t, canonicalLine["message"], "panic-result-failure")
}

func TestBackground_ErrorLogLevel(t *testing.T) {
	lines := captureBackground(t, func() {
		_ = Run(t.Context(), "error-job", func(ctx context.Context) error {
			Group(ctx, "error").Fields(Fields{"msg": "something broke"})
			return nil
		})
	})

	require.Len(t, lines, 1)
	assert.Equal(t, "ERROR", lines[0]["level"])
}

func TestBackground_WarningLevel(t *testing.T) {
	lines := captureBackground(t, func() {
		_ = Run(t.Context(), "warn-job", func(ctx context.Context) error {
			Group(ctx, "warning").Fields(Fields{"msg": "something is fishy"})
			return nil
		})
	})

	require.Len(t, lines, 1)
	assert.Equal(t, "WARN", lines[0]["level"])
}

func TestBackground_ErrorTakesPrecedenceOverWarning(t *testing.T) {
	lines := captureBackground(t, func() {
		_ = Run(t.Context(), "both-job", func(ctx context.Context) error {
			WithField(ctx, "warning", "minor issue")
			Group(ctx, "error").Fields(Fields{"msg": "major issue"})
			return nil
		})
	})

	require.Len(t, lines, 1)
	assert.Equal(t, "ERROR", lines[0]["level"])
}

func TestGo_InheritsParentContextLogger(t *testing.T) {
	w := &syncWriter{}
	customLogger := slog.New(NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}).WithAttrs([]slog.Attr{
		slog.String("logger_scope", "custom-request"),
	}))

	parentCtx := NewContext(context.Background())
	parentCtx = NewContextWithLogger(parentCtx, customLogger)
	WithField(parentCtx, "requestId", "req-123")

	var wg sync.WaitGroup
	wg.Add(1)
	Go(parentCtx, "inherited-logger-job", func(ctx context.Context) error {
		defer wg.Done()
		WithField(ctx, "worker_step", "done")
		return nil
	})
	wg.Wait()
	goWait()

	var line map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(w.Bytes()), &line))
	assert.Equal(t, "inherited-logger-job", line["job"])
	assert.Equal(t, "custom-request", line["logger_scope"])
	assert.Equal(t, "done", line["worker_step"])
}

func TestGo_PreservesParentContextValuesWithoutCancel(t *testing.T) {
	type customCtxKey struct{}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), customCtxKey{}, "tenant-42"))

	var wg sync.WaitGroup
	wg.Add(1)
	var gotVal any
	var gotErr error

	captureBackground(t, func() {
		Go(parent, "ctx-val-job", func(ctx context.Context) error {
			cancel()
			gotVal = ctx.Value(customCtxKey{})
			gotErr = ctx.Err()
			wg.Done()
			return nil
		})
		wg.Wait()
		goWait()
	})

	assert.Equal(t, "tenant-42", gotVal)
	assert.NoError(t, gotErr)
}

func TestRun_LoggerUpdatedInsideFn(t *testing.T) {
	w := &syncWriter{}
	customLogger := slog.New(NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))

	_ = Run(context.Background(), "custom-logger-func", func(ctx context.Context) error {
		NewContextWithLogger(ctx, customLogger)
		WithField(ctx, "migrated", true)
		return nil
	})

	var line map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(w.Bytes()), &line))
	assert.Equal(t, "custom-logger-func", line["job"])
	assert.Equal(t, true, line["migrated"])
}
