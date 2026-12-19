package clog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_StructuredWarningSeverity(t *testing.T) {
	failure := errors.New("sessions could not start")
	for _, tt := range []struct {
		name    string
		err     error
		level   string
		message string
	}{
		{name: "success", level: "WARN", message: "start-sessions-success"},
		{name: "failure", err: failure, level: "ERROR", message: "start-sessions-failure"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			ctx := NewContextWithLogger(t.Context(), slog.New(NewJSONHandler(&buf, nil)))
			err := Run(ctx, "start-sessions", func(ctx context.Context) error {
				WithWarning(ctx, "responseMetadataUnavailable", nil)
				return tt.err
			})
			require.Equal(t, tt.err, err)

			var line Fields
			require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
			assert.Equal(t, tt.level, line["level"])
			assert.Equal(t, tt.message, line["message"])
			assert.Equal(t, []any{Fields{"code": "responseMetadataUnavailable"}}, line["warnings"])
		})
	}
}

func TestLoopEmit_ParentWarningsAreCorrelationContext(t *testing.T) {
	var buf bytes.Buffer
	handler := NewJSONHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if attr.Key == "upstreamDetail" && len(groups) == 1 && groups[0] == "request" {
				return slog.Attr{}
			}
			return attr
		},
	})
	ctx := NewContextWithLogger(t.Context(), slog.New(handler))
	err := Run(ctx, "sync-items", func(ctx context.Context) error {
		Group(ctx, "request").Warning("responseMetadataUnavailable", Fields{
			"upstreamDetail": "example internal diagnostic",
		})
		Group(ctx, "lookup").Set("sourceId", "primary")
		return LoopEmit(ctx, "sync-item", []string{"item-1", "item-2", "item-3"}, func(ctx context.Context, i int, _ string) error {
			switch i {
			case 1:
				WithWarning(ctx, "itemMetadataUnavailable", nil)
			case 2:
				Group(ctx, "parent.lookup").Set("warning", "fallback used")
			}
			return nil
		})
	})
	require.NoError(t, err)
	assert.NotContains(t, buf.String(), "example internal diagnostic")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 4)
	var child Fields
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &child))
	assert.Equal(t, "INFO", child["level"])
	parent := child["parent"].(Fields)
	assert.Equal(t, []any{Fields{"code": "responseMetadataUnavailable"}}, parent["request"].(Fields)["warnings"])
	var warnedChild Fields
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &warnedChild))
	assert.Equal(t, "WARN", warnedChild["level"])
	assert.Equal(t, []any{Fields{"code": "itemMetadataUnavailable"}}, warnedChild["warnings"])
	var legacyChild Fields
	require.NoError(t, json.Unmarshal([]byte(lines[2]), &legacyChild))
	assert.Equal(t, "WARN", legacyChild["level"])
	assert.Equal(t, Fields{"sourceId": "primary", "warning": "fallback used"}, legacyChild["parent"].(Fields)["lookup"])
}

// TestRecordResult_NilError verifies that a nil error sets message to "{baseEvent}-success".
func TestRecordResult_NilError(t *testing.T) {
	ctx := NewContext(context.Background())
	recordResult(ctx, "get-campaign", nil)
	assert.Equal(t, "get-campaign-success", BagFromContext(ctx).Message())
}

// TestRecordResult_WithError verifies that an error sets "{baseEvent}-failure" and the error group.
func TestRecordResult_WithError(t *testing.T) {
	ctx := NewContext(context.Background())
	recordResult(ctx, "get-campaign", errors.New("db error"))

	bag := BagFromContext(ctx)
	assert.Equal(t, "get-campaign-failure", bag.Message())
	assert.True(t, bag.hasGroup("error"))
	assert.Equal(t, "db error", bag.getGroup("error")["err"])
}

// TestRecordResult_NilBag verifies that recording on a context without a FieldBag is a no-op.
func TestRecordResult_NilBag(t *testing.T) {
	assert.NotPanics(t, func() { recordResult(context.Background(), "get-campaign", errors.New("x")) })
}

type codedError struct {
	msg      string
	code     string
	category string
	fields   map[string]any
	cause    error
}

func (e *codedError) Error() string               { return e.msg }
func (e *codedError) Code() string                { return e.code }
func (e *codedError) Category() string            { return e.category }
func (e *codedError) ErrorFields() map[string]any { return e.fields }
func (e *codedError) Unwrap() error               { return e.cause }

func TestDefaultErrorFormatter_ExtractsMetadataAndCause(t *testing.T) {
	rootErr := errors.New("connection refused")
	richErr := &codedError{
		msg:      "orderDAO.Insert: failed to connect",
		code:     "DB_CONN_ERR",
		category: "transient",
		fields:   map[string]any{"retryable": true},
		cause:    rootErr,
	}

	ctx := NewContext(context.Background())
	recordResult(ctx, "create-order", richErr)

	bag := BagFromContext(ctx)
	errGroup := bag.getGroup("error")
	require.NotNil(t, errGroup)
	assert.Equal(t, "orderDAO.Insert: failed to connect", errGroup["err"])
	assert.Equal(t, "DB_CONN_ERR", errGroup["code"])
	assert.Equal(t, "transient", errGroup["category"])
	assert.Equal(t, true, errGroup["retryable"])
	assert.Equal(t, "connection refused", errGroup["cause"])
}

func TestSetErrorFormatter_CustomAndReset(t *testing.T) {
	t.Cleanup(func() { SetErrorFormatter(nil) })

	SetErrorFormatter(func(err error) Fields {
		return Fields{
			"err":    err.Error(),
			"custom": "formatted",
		}
	})

	ctx := NewContext(context.Background())
	recordResult(ctx, "custom-op", errors.New("boom"))

	bag := BagFromContext(ctx)
	errGroup := bag.getGroup("error")
	require.NotNil(t, errGroup)
	assert.Equal(t, "boom", errGroup["err"])
	assert.Equal(t, "formatted", errGroup["custom"])

	// Reset to DefaultErrorFormatter
	SetErrorFormatter(nil)
	ctx2 := NewContext(context.Background())
	recordResult(ctx2, "default-op", errors.New("plain"))
	errGroup2 := BagFromContext(ctx2).getGroup("error")
	assert.Equal(t, "plain", errGroup2["err"])
	assert.NotContains(t, errGroup2, "custom")
}

// --- Return-value result flow (merged from result_flow_test.go) ---

var errProcess = errors.New("process failed")

func process(context.Context) (string, error) { return "", errProcess }

// TestRun_ShadowedErrorStillRecordsFailure is the regression test for the shadowing
// gotcha: inside Run the outcome comes from the return value, so := is harmless.
func TestRun_ShadowedErrorStillRecordsFailure(t *testing.T) {
	ctx := NewContext(context.Background())
	got := Run(ctx, "handle-action", func(ctx context.Context) error {
		if true {
			data, err := process(ctx) // := shadowing is harmless inside Run
			if err != nil {
				return err
			}
			_ = data
		}
		return nil
	})

	require.ErrorIs(t, got, errProcess)
	bag := BagFromContext(ctx)
	assert.Equal(t, "handle-action-failure", bag.Message())
	assert.Equal(t, "process failed", bag.getGroup("error")["err"])
}

func TestRun_Success(t *testing.T) {
	ctx := NewContext(context.Background())
	require.NoError(t, Run(ctx, "op", func(context.Context) error { return nil }))
	assert.Equal(t, "op-success", BagFromContext(ctx).Message())
}

func TestRun_PanicRecordsFailureAndRepanics(t *testing.T) {
	ctx := NewContext(context.Background())
	assert.PanicsWithValue(t, "kaboom", func() {
		_ = Run(ctx, "op", func(context.Context) error { panic("kaboom") })
	})
	bag := BagFromContext(ctx)
	assert.Equal(t, "op-failure", bag.Message())
	assert.Contains(t, bag.getGroup("error")["err"], "kaboom")
}

func TestRunValue(t *testing.T) {
	ctx := NewContext(context.Background())
	v, err := RunValue(ctx, "get-user", func(context.Context) (int, error) { return 42, nil })
	require.NoError(t, err)
	assert.Equal(t, 42, v)
	assert.Equal(t, "get-user-success", BagFromContext(ctx).Message())

	ctx2 := NewContext(context.Background())
	_, err = RunValue(ctx2, "get-user", func(ctx context.Context) (string, error) { return process(ctx) })
	require.ErrorIs(t, err, errProcess)
	assert.Equal(t, "get-user-failure", BagFromContext(ctx2).Message())
}

func TestRecordResult_FailureIsSticky(t *testing.T) {
	ctx := NewContext(context.Background())
	recordResult(ctx, "op", errProcess)
	recordResult(ctx, "op", nil)

	bag := BagFromContext(ctx)
	assert.Equal(t, "op-failure", bag.Message())
	assert.Equal(t, "process failed", bag.getGroup("error")["err"])
}

func TestRecordResult_NilErrorWithExistingErrorGroupIsFailure(t *testing.T) {
	ctx := NewContext(context.Background())
	// e.g. a router adapter attached framework errors to the "error" group.
	Group(ctx, "error").Set("err", "bind failed")
	recordResult(ctx, "op", nil)
	assert.Equal(t, "op-failure", BagFromContext(ctx).Message())
}

func TestHTTPHandler_RecordsReturnedError(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewJSONHandler(&buf, nil))

	h := HTTPHandler("handle-action", func(w http.ResponseWriter, r *http.Request) error {
		data, err := process(r.Context())
		if err != nil {
			http.Error(w, "internal", http.StatusInternalServerError)
			return err
		}
		_, _ = w.Write([]byte(data))
		return nil
	})

	// Simulate an outer transport middleware that opens a FieldBag and emits once on exit.
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := NewContext(NewContextWithLogger(r.Context(), logger))
		bag := BagFromContext(ctx)
		h.ServeHTTP(w, r.WithContext(ctx))
		LoggerFromContext(ctx).LogAttrs(ctx, slog.LevelError, bag.Message(), bag.Attrs()...)
	})

	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))

	var out map[string]any
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &out))
	assert.Equal(t, "handle-action-failure", out["message"])
	errGroup := out["error"].(map[string]any)
	assert.Equal(t, "process failed", errGroup["err"])
}

func TestRun_StandaloneFlushesAndReturnsError(t *testing.T) {
	var got error
	lines := captureBackground(t, func() {
		got = Run(context.Background(), "startup-migrations", func(ctx context.Context) error {
			Group(ctx, "db.migrate").Set("applied", 3)
			_, err := process(ctx)
			return err
		})
	})
	require.ErrorIs(t, got, errProcess)
	require.Len(t, lines, 1)
	assert.Equal(t, "startup-migrations", lines[0]["job"])
	assert.Equal(t, "startup-migrations-failure", lines[0]["message"])
	assert.Equal(t, "ERROR", lines[0]["level"])
	assert.NotEmpty(t, lines[0]["latency"])
	dbGrp := lines[0]["db"].(map[string]any)["migrate"].(map[string]any)
	assert.Equal(t, float64(3), dbGrp["applied"])
}

func TestRun_StandalonePanicFlushesThenPropagates(t *testing.T) {
	lines := captureBackground(t, func() {
		assert.Panics(t, func() {
			_ = Run(context.Background(), "boom-task", func(context.Context) error { panic("boom") })
		})
	})
	require.Len(t, lines, 1, "canonical line must still be flushed")
	assert.Equal(t, "boom-task-failure", lines[0]["message"])
}

func TestRunValue_StandaloneFlushes(t *testing.T) {
	var got int
	var gotErr error
	lines := captureBackground(t, func() {
		got, gotErr = RunValue(context.Background(), "get-user", func(ctx context.Context) (int, error) {
			Group(ctx, "request").Set("userId", "usr_1")
			return 42, nil
		})
	})
	require.NoError(t, gotErr)
	assert.Equal(t, 42, got)
	require.Len(t, lines, 1)
	assert.Equal(t, "get-user-success", lines[0]["message"])
	assert.Equal(t, "usr_1", lines[0]["request"].(map[string]any)["userId"])
}

func TestRunFunc_RecordsSuccess(t *testing.T) {
	lines := captureBackground(t, func() {
		RunFunc("sync", func(context.Context) error { return nil })()
	})
	require.Len(t, lines, 1)
	assert.Equal(t, "sync-success", lines[0]["message"])
}

func TestGo_RecordsReturnedError(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	lines := captureBackground(t, func() {
		Go(context.Background(), "send-email", func(ctx context.Context) error {
			defer wg.Done()
			_, err := process(ctx)
			return err
		})
		wg.Wait()
		goWait()
	})
	require.Len(t, lines, 1)
	assert.Equal(t, "send-email-failure", lines[0]["message"])
	assert.Equal(t, "process failed", lines[0]["error"].(map[string]any)["err"])
}

func TestRun_NestedOuterOwnsEventAndFailureIsSticky(t *testing.T) {
	ctx := NewContext(context.Background())
	_ = Run(ctx, "outer", func(ctx context.Context) error {
		_ = Run(ctx, "inner", func(context.Context) error { return errProcess })
		return nil // outer swallows the error, but the failure is sticky
	})
	assert.Equal(t, "inner-failure", BagFromContext(ctx).Message())

	ctx2 := NewContext(context.Background())
	_ = Run(ctx2, "outer", func(ctx context.Context) error {
		return Run(ctx, "inner", func(context.Context) error { return nil })
	})
	assert.Equal(t, "outer-success", BagFromContext(ctx2).Message())

	// Standalone nested Run without pre-existing bag flushes once at the outer boundary.
	lines := captureBackground(t, func() {
		_ = Run(context.Background(), "outer-standalone", func(ctx context.Context) error {
			return Run(ctx, "inner-standalone", func(ctx context.Context) error {
				WithField(ctx, "step", "done")
				return nil
			})
		})
	})
	require.Len(t, lines, 1)
	assert.Equal(t, "outer-standalone-success", lines[0]["message"])
	assert.Equal(t, "done", lines[0]["step"])
}

// TestHTTPHandler_WithoutMiddlewareStillFlushes verifies HTTPHandler works standalone:
// without a FieldBag on the request context, Run opens one and flushes the canonical
// log line when the handler returns.
func TestHTTPHandler_WithoutMiddlewareStillFlushes(t *testing.T) {
	h := HTTPHandler("no-bag", func(w http.ResponseWriter, r *http.Request) error {
		Group(r.Context(), "request").Set("tea", true)
		w.WriteHeader(http.StatusTeapot)
		return errProcess
	})
	rec := httptest.NewRecorder()
	lines := captureBackground(t, func() {
		assert.NotPanics(t, func() { h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil)) })
	})
	assert.Equal(t, http.StatusTeapot, rec.Code)
	require.Len(t, lines, 1)
	assert.Equal(t, "no-bag-failure", lines[0]["message"])
	assert.Equal(t, true, lines[0]["request"].(map[string]any)["tea"])
}

func TestLoopRollup_AllSuccess(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := []string{"itm_1", "itm_2", "itm_3", "itm_4", "itm_5"}

	err := Run(t.Context(), "sync-inventory", func(ctx context.Context) error {
		return LoopRollup(ctx, "inventoryService.processItem", items, func(iterCtx context.Context, i int, itemID string) error {
			Group(iterCtx, "request").Fields(Fields{
				"itemId": itemID,
				"index":  i,
			})
			return nil
		})
	})
	require.NoError(t, err)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	assert.Equal(t, "INFO", line["level"])
	assert.Equal(t, "sync-inventory-success", line["message"])

	svc, ok := line["inventoryService"].(map[string]any)
	require.True(t, ok)
	rollup, ok := svc["processItem"].(map[string]any)
	require.True(t, ok)

	assert.Equal(t, float64(5), rollup["total"])
	assert.Equal(t, float64(5), rollup["succeeded"])
	assert.Equal(t, float64(0), rollup["failed"])
	assert.NotContains(t, rollup, "failures", "successful iterations must not retain child snapshots")
	assert.NotContains(t, rollup, "omittedFailures")
}

func TestLoopRollup_CappedFailuresAndBoundedPayload(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := make([]string, 100)
	for i := range items {
		items[i] = fmt.Sprintf("itm_%d", i)
	}

	err := Run(t.Context(), "batch-charge", func(ctx context.Context) error {
		return LoopRollupWithOptions(ctx, "billingService.chargeItem", items, LoopOptions{
			MaxFailures: 2,
		}, func(iterCtx context.Context, i int, itemID string) error {
			Group(iterCtx, "request").Fields(Fields{
				"itemId": itemID,
			})
			if i == 10 || i == 20 || i == 30 || i == 40 || i == 50 {
				return fmt.Errorf("charge failed for %s", itemID)
			}
			return nil
		})
	})
	require.Error(t, err)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	assert.Equal(t, "ERROR", line["level"])
	assert.Equal(t, "batch-charge-failure", line["message"])

	svc, ok := line["billingService"].(map[string]any)
	require.True(t, ok)
	rollup, ok := svc["chargeItem"].(map[string]any)
	require.True(t, ok)

	assert.Equal(t, float64(100), rollup["total"])
	assert.Equal(t, float64(95), rollup["succeeded"])
	assert.Equal(t, float64(5), rollup["failed"])
	assert.Equal(t, float64(3), rollup["omittedFailures"])

	failures, ok := rollup["failures"].([]any)
	require.True(t, ok)
	require.Len(t, failures, 2)

	firstFail, ok := failures[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(10), firstFail["index"])
	reqGroup, ok := firstFail["request"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "itm_10", reqGroup["itemId"])
}

func TestLoopRollup_StopOnError(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := []string{"itm_0", "itm_1", "itm_2", "itm_3"}

	err := Run(t.Context(), "strict-batch", func(ctx context.Context) error {
		return LoopRollupWithOptions(ctx, "processor.run", items, LoopOptions{
			StopOnError: true,
		}, func(iterCtx context.Context, i int, itemID string) error {
			if i == 1 {
				return errors.New("abort at index 1")
			}
			return nil
		})
	})
	require.Error(t, err)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	proc := line["processor"].(map[string]any)["run"].(map[string]any)
	assert.Equal(t, float64(2), proc["total"])
	assert.Equal(t, float64(1), proc["succeeded"])
	assert.Equal(t, float64(1), proc["failed"])
}

func TestLoopEmit_EmitsCorrelatedLinesAndParentSummary(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := []string{"ord_1", "ord_2", "ord_3"}

	err := Run(t.Context(), "fulfill-orders", func(ctx context.Context) error {
		Group(ctx, "actor").Set("requestorId", "usr_admin")

		return LoopEmit(ctx, "fulfill-order-item", items, func(iterCtx context.Context, i int, orderID string) error {
			Group(iterCtx, "request").Set("orderId", orderID)
			if i == 1 {
				return errors.New("warehouse unavailable")
			}
			return nil
		})
	})
	require.Error(t, err)

	rawLines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, rawLines, 4)

	var parsed []map[string]any
	for _, raw := range rawLines {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &m))
		parsed = append(parsed, m)
	}

	assert.Equal(t, "fulfill-order-item-success", parsed[0]["message"])
	assert.Equal(t, float64(0), parsed[0]["index"])
	parent0 := parsed[0]["parent"].(map[string]any)
	assert.Equal(t, "usr_admin", parent0["actor"].(map[string]any)["requestorId"])

	assert.Equal(t, "fulfill-order-item-failure", parsed[1]["message"])
	assert.Equal(t, "ERROR", parsed[1]["level"])
	assert.Equal(t, float64(1), parsed[1]["index"])

	assert.Equal(t, "fulfill-order-item-success", parsed[2]["message"])
	assert.Equal(t, float64(2), parsed[2]["index"])

	parentLine := parsed[3]
	assert.Equal(t, "fulfill-orders-failure", parentLine["message"])
	loopSummary := parentLine["fulfill-order-item"].(map[string]any)
	assert.Equal(t, float64(3), loopSummary["total"])
	assert.Equal(t, float64(2), loopSummary["succeeded"])
	assert.Equal(t, float64(1), loopSummary["failed"])
}

func TestLoopEmit_WithRepresentativeSampling(t *testing.T) {
	var buf bytes.Buffer
	handler := NewSamplingHandler(NewJSONHandler(&buf, nil), 0.25)
	slog.SetDefault(slog.New(handler))

	items := make([]int, 8)
	for i := range items {
		items[i] = i
	}

	_ = Run(t.Context(), "dispatch-webhooks", func(ctx context.Context) error {
		return LoopEmit(ctx, "sampled-item", items, func(iterCtx context.Context, i int, val int) error {
			if i == 2 || i == 3 || i == 5 || i == 7 {
				return errors.New("webhook failure")
			}
			return nil
		})
	})

	rawLines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	// 8 iterations at 25% sample rate (2 windows of 4) -> 2 child lines + 1 parent line (never orphaned) = 3 lines
	require.Len(t, rawLines, 3)

	var parentLine map[string]any
	require.NoError(t, json.Unmarshal([]byte(rawLines[2]), &parentLine))
	assert.Equal(t, "dispatch-webhooks-failure", parentLine["message"])
}

func TestLoopEmit_StopOnError(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := []string{"ord_0", "ord_1", "ord_2", "ord_3"}

	err := Run(t.Context(), "strict-emit", func(ctx context.Context) error {
		return LoopEmitWithOptions(ctx, "emit-item", items, LoopOptions{
			StopOnError: true,
		}, func(iterCtx context.Context, i int, orderID string) error {
			if i == 1 {
				return errors.New("stop at 1")
			}
			return nil
		})
	})
	require.Error(t, err)

	rawLines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	// 2 child lines (index 0 and index 1) + 1 parent line = 3 lines
	require.Len(t, rawLines, 3)

	var parentLine map[string]any
	require.NoError(t, json.Unmarshal([]byte(rawLines[2]), &parentLine))
	summary := parentLine["emit-item"].(map[string]any)
	assert.Equal(t, float64(2), summary["total"])
	assert.Equal(t, float64(1), summary["succeeded"])
	assert.Equal(t, float64(1), summary["failed"])
}

func TestLoopRollup_WarningRollupEscalatesParentAndCapsSamples(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := []string{"itm_0", "itm_1", "itm_2", "itm_3", "itm_4", "itm_5"}

	err := Run(t.Context(), "sync-items", func(ctx context.Context) error {
		_ = LoopRollupWithOptions(ctx, "itemService.syncItem", items, LoopOptions{
			MaxWarnings: 2,
		}, func(iterCtx context.Context, i int, itemID string) error {
			itemLog := Group(iterCtx, "item").Set("itemId", itemID)
			switch i {
			case 1:
				itemLog.Warning("itemMetadataUnavailable", nil)
				return nil
			case 2, 4:
				itemLog.Set("warning", "incomplete upstream payload")
				return nil
			case 5:
				// Both warns and fails: captured in failures, counted in warned, not duplicated in warningSamples.
				itemLog.Set("warning", "retrying failed item")
				return errors.New("db write timeout")
			default:
				return nil
			}
		})
		return nil
	})
	require.NoError(t, err)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	assert.Equal(t, "WARN", line["level"])
	assert.Equal(t, "sync-items-success", line["message"])

	rollup := line["itemService"].(map[string]any)["syncItem"].(map[string]any)
	assert.Equal(t, float64(6), rollup["total"])
	assert.Equal(t, float64(5), rollup["succeeded"])
	assert.Equal(t, float64(1), rollup["failed"])
	assert.Equal(t, float64(4), rollup["warned"])
	assert.Equal(t, loopWarningMessage, rollup["warning"])
	assert.Equal(t, float64(1), rollup["omittedWarnings"])

	samples, ok := rollup["warningSamples"].([]any)
	require.True(t, ok)
	require.Len(t, samples, 2)
	assert.Equal(t, float64(1), samples[0].(map[string]any)["index"])
	assert.Equal(t, []any{Fields{"code": "itemMetadataUnavailable"}}, samples[0].(Fields)["item"].(Fields)["warnings"])
	assert.Equal(t, float64(2), samples[1].(map[string]any)["index"])
}

func TestLoopRollup_BoundedConcurrencyAndDeterministicOrder(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	const totalItems = 24
	const maxConc = 6
	items := make([]int, totalItems)
	for i := range items {
		items[i] = i
	}

	var inFlight atomic.Int32
	var peakInFlight atomic.Int32

	start := time.Now()
	err := Run(t.Context(), "parallel-tick", func(ctx context.Context) error {
		return LoopRollupWithOptions(ctx, "sessionService.processSession", items, LoopOptions{
			Concurrency: maxConc,
			MaxFailures: 2,
			MaxWarnings: 2,
		}, func(iterCtx context.Context, i int, val int) error {
			cur := inFlight.Add(1)
			for {
				prev := peakInFlight.Load()
				if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			sessionLog := Group(iterCtx, "session").Set("sessionId", fmt.Sprintf("ses_%d", val))

			// Make lower-index failures finish slower than higher-index failures to verify deterministic lowest-index retention.
			switch i {
			case 2:
				time.Sleep(45 * time.Millisecond)
				WithWarning(iterCtx, "itemMetadataUnavailable", nil)
				return fmt.Errorf("err_%d", i)
			case 5:
				time.Sleep(35 * time.Millisecond)
				return fmt.Errorf("err_%d", i)
			case 9:
				time.Sleep(5 * time.Millisecond)
				return fmt.Errorf("err_%d", i)
			case 3:
				time.Sleep(30 * time.Millisecond)
				sessionLog.Warning("sessionMetadataUnavailable", nil)
				return nil
			case 7, 11:
				time.Sleep(5 * time.Millisecond)
				sessionLog.Set("warning", "fast warning")
				return nil
			default:
				time.Sleep(20 * time.Millisecond)
				return nil
			}
		})
	})
	elapsed := time.Since(start)
	require.Error(t, err)
	assert.Equal(t, "err_2\nerr_5\nerr_9", err.Error())
	assert.LessOrEqual(t, peakInFlight.Load(), int32(maxConc))
	assert.GreaterOrEqual(t, peakInFlight.Load(), int32(2))
	// Sequential would take >500ms; 6 workers finish well under 350ms.
	assert.Less(t, elapsed, 350*time.Millisecond)

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	assert.Equal(t, "ERROR", line["level"])
	rollup := line["sessionService"].(map[string]any)["processSession"].(map[string]any)
	assert.Equal(t, float64(totalItems), rollup["total"])
	assert.Equal(t, float64(21), rollup["succeeded"])
	assert.Equal(t, float64(3), rollup["failed"])
	assert.Equal(t, float64(4), rollup["warned"])
	assert.Equal(t, float64(1), rollup["omittedFailures"])
	assert.Contains(t, rollup, "wallDurationMs")

	failures := rollup["failures"].([]any)
	require.Len(t, failures, 2)
	assert.Equal(t, float64(2), failures[0].(map[string]any)["index"])
	assert.Equal(t, []any{Fields{"code": "itemMetadataUnavailable"}}, failures[0].(Fields)["warnings"])
	assert.Equal(t, float64(5), failures[1].(map[string]any)["index"])

	warnSamples := rollup["warningSamples"].([]any)
	require.Len(t, warnSamples, 2)
	assert.Equal(t, float64(3), warnSamples[0].(map[string]any)["index"])
	assert.Equal(t, []any{Fields{"code": "sessionMetadataUnavailable"}}, warnSamples[0].(Fields)["session"].(Fields)["warnings"])
	assert.Equal(t, float64(7), warnSamples[1].(map[string]any)["index"])
	assert.Equal(t, float64(1), rollup["omittedWarnings"])
}

func TestLoopRollup_ConcurrentStopOnErrorAndPanicRecovery(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := make([]int, 20)
	for i := range items {
		items[i] = i
	}

	var executed atomic.Int32
	err := Run(t.Context(), "concurrent-stop", func(ctx context.Context) error {
		return LoopRollupWithOptions(ctx, "worker.exec", items, LoopOptions{
			Concurrency: 3,
			StopOnError: true,
		}, func(iterCtx context.Context, i int, _ int) error {
			executed.Add(1)
			if i == 1 {
				panic("worker kaboom")
			}
			select {
			case <-iterCtx.Done():
				return iterCtx.Err()
			case <-time.After(60 * time.Millisecond):
				return nil
			}
		})
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `panic in "worker.exec": worker kaboom`)
	assert.Less(t, int(executed.Load()), len(items))

	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	rollup := line["worker"].(map[string]any)["exec"].(map[string]any)
	assert.GreaterOrEqual(t, rollup["failed"].(float64), float64(1))
}

func TestLoopEmit_BoundedConcurrency(t *testing.T) {
	var buf bytes.Buffer
	slog.SetDefault(slog.New(NewJSONHandler(&buf, nil)))

	items := []string{"ord_0", "ord_1", "ord_2", "ord_3", "ord_4", "ord_5"}

	err := Run(t.Context(), "concurrent-emit", func(ctx context.Context) error {
		Group(ctx, "actor").Set("requestorId", "usr_admin")
		return LoopEmitWithOptions(ctx, "emit-item", items, LoopOptions{
			Concurrency: 3,
		}, func(iterCtx context.Context, i int, orderID string) error {
			Group(iterCtx, "request").Set("orderId", orderID)
			time.Sleep(10 * time.Millisecond)
			if i == 4 {
				return errors.New("delivery timeout")
			}
			return nil
		})
	})
	require.Error(t, err)

	rawLines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, rawLines, len(items)+1)

	var parentLine map[string]any
	require.NoError(t, json.Unmarshal([]byte(rawLines[len(rawLines)-1]), &parentLine))
	assert.Equal(t, "concurrent-emit-failure", parentLine["message"])
	summary := parentLine["emit-item"].(map[string]any)
	assert.Equal(t, float64(6), summary["total"])
	assert.Equal(t, float64(5), summary["succeeded"])
	assert.Equal(t, float64(1), summary["failed"])
	assert.Contains(t, summary, "wallDurationMs")
}
