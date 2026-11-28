package clog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// ErrorFormatter extracts structured metadata fields from an error for the "error" group.
type ErrorFormatter func(err error) Fields

var (
	errorFormatterMu sync.RWMutex
	errorFormatter   ErrorFormatter = DefaultErrorFormatter
)

// SetErrorFormatter configures the ErrorFormatter used when Run records a failure.
// Passing nil restores DefaultErrorFormatter.
func SetErrorFormatter(fn ErrorFormatter) {
	errorFormatterMu.Lock()
	defer errorFormatterMu.Unlock()
	if fn == nil {
		errorFormatter = DefaultErrorFormatter
		return
	}
	errorFormatter = fn
}

func getErrorFormatter() ErrorFormatter {
	errorFormatterMu.RLock()
	defer errorFormatterMu.RUnlock()
	return errorFormatter
}

// DefaultErrorFormatter extracts the error message ("err"), root cause ("cause" when wrapped),
// and optional Code(), Category(), and ErrorFields() metadata from the error chain.
func DefaultErrorFormatter(err error) Fields {
	if err == nil {
		return nil
	}
	fields := Fields{
		"err": err.Error(),
	}

	var fErr interface{ ErrorFields() map[string]any }
	if errors.As(err, &fErr) {
		if extra := fErr.ErrorFields(); len(extra) > 0 {
			maps.Copy(fields, extra)
		}
	}

	var codeErr interface{ Code() string }
	if errors.As(err, &codeErr) {
		if code := codeErr.Code(); code != "" {
			fields["code"] = code
		}
	}

	var catErr interface{ Category() string }
	if errors.As(err, &catErr) {
		if cat := catErr.Category(); cat != "" {
			fields["category"] = cat
		}
	}

	if cause := unwrapRootCause(err); cause != nil && cause != err {
		fields["cause"] = cause.Error()
	}

	return fields
}

func unwrapRootCause(err error) error {
	curr := err
	for {
		unwrapped := errors.Unwrap(curr)
		if unwrapped == nil {
			return curr
		}
		curr = unwrapped
	}
}

// Run executes fn as a unit-of-work boundary operation, recording its returned error as
// the outcome of the canonical log line:
//
//   - fn returns nil:     message becomes "<baseEvent>-success".
//   - fn returns an error: message becomes "<baseEvent>-failure", the line escalates to
//     ERROR, and the "error" group is populated via the active ErrorFormatter.
//
// If ctx does not already carry a FieldBag (for example, when no HTTP/RPC middleware is
// installed, or in a standalone task, CLI command, or consumer), Run opens a fresh
// FieldBag on the ctx passed to fn and flushes the canonical log line (with "job" and
// "latency") when fn returns. If ctx already carries a FieldBag (opened by a transport
// middleware, Go, or an enclosing Run), Run records the outcome on that existing bag and
// lets the outermost owner flush once at boundary exit.
//
// Run is the single primitive for recording outcomes. Because the outcome is taken from
// fn's return value rather than from a captured variable, := shadowing inside fn cannot
// produce a false success. Use it at boundary layers only (API handlers, webhooks,
// consumers, RPC handlers, synchronous tasks); Go, RunFunc, RunValue, and HTTPHandler
// are built on it.
//
// Failure is sticky: if a failure was already recorded on the bag (e.g. by a nested Run)
// or an "error" group was attached (e.g. by a router adapter), a nil result does not
// downgrade the line to "-success". When Runs are nested, the outermost Run owns the
// event name.
//
// If fn panics, the panic is recorded as a failure (and flushed if Run opened the bag)
// and then re-panicked so upstream recovery (http.Server, Go, cron schedulers) behaves
// as before.
//
//	func (api API) Create(c *gin.Context) {
//		_ = clog.Run(c.Request.Context(), "create-campaign", func(ctx context.Context) error {
//			req, err := bind(c) // shadowing is harmless
//			if err != nil {
//				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
//				return err
//			}
//			return api.svc.Create(ctx, req)
//		})
//	}
func Run(ctx context.Context, baseEvent string, fn func(ctx context.Context) error) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		ownBag *FieldBag
		start  time.Time
	)
	if BagFromContext(ctx) == nil {
		start = time.Now()
		ctx = NewContext(ctx)
		ownBag = BagFromContext(ctx)
	}
	defer func() {
		if r := recover(); r != nil {
			recordResult(ctx, baseEvent, panicError(baseEvent, r))
			if ownBag != nil {
				flushBag(ctx, ownBag, baseEvent, start)
			}
			panic(r)
		}
		recordResult(ctx, baseEvent, err)
		if ownBag != nil {
			flushBag(ctx, ownBag, baseEvent, start)
		}
	}()
	return fn(ctx)
}

func flushBag(ctx context.Context, bag *FieldBag, name string, start time.Time) {
	latency := time.Since(start)
	logger := LoggerFromContext(ctx)
	level := slog.LevelInfo
	if bag.hasGroup("error") {
		level = slog.LevelError
	} else if bag.hasWarning() {
		level = slog.LevelWarn
	}

	baseAttrs := [2]slog.Attr{
		slog.String("job", name),
		slog.String("latency", latency.String()),
	}
	attrs := bag.appendAttrs(baseAttrs[:])

	logger.LogAttrs(ctx, level, bag.Message(), attrs...)
}

// RunValue is the value-returning form of Run, convenient for RPC handlers:
//
//	func (s Server) GetUser(ctx context.Context, req *pb.GetUserRequest) (*pb.User, error) {
//		return clog.RunValue(ctx, "get-user", func(ctx context.Context) (*pb.User, error) {
//			return s.users.Get(ctx, req.GetId())
//		})
//	}
func RunValue[T any](ctx context.Context, baseEvent string, fn func(ctx context.Context) (T, error)) (T, error) {
	var v T
	err := Run(ctx, baseEvent, func(ctx context.Context) error {
		var err error
		v, err = fn(ctx)
		return err
	})
	return v, err
}

// HTTPHandlerFunc is an HTTP handler that returns its outcome as an error (the
// "appHandler" pattern from https://go.dev/blog/error-handling-and-go).
// The handler is still responsible for writing the HTTP response.
type HTTPHandlerFunc func(w http.ResponseWriter, r *http.Request) error

// HTTPHandler adapts an error-returning HTTPHandlerFunc into an http.Handler that records the
// returned error as the canonical outcome for baseEvent (via Run).
//
//	mux.Handle("POST /campaigns", clog.HTTPHandler("create-campaign", func(w http.ResponseWriter, r *http.Request) error {
//		data, err := api.service.Process(r.Context()) // shadowing is harmless
//		if err != nil {
//			http.Error(w, "internal error", http.StatusInternalServerError)
//			return err // recorded as create-campaign-failure
//		}
//		return json.NewEncoder(w).Encode(data)
//	}))
func HTTPHandler(baseEvent string, fn HTTPHandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rCtx := r.Context()
		_ = Run(rCtx, baseEvent, func(ctx context.Context) error {
			if ctx != rCtx {
				r = r.WithContext(ctx)
			}
			return fn(w, r)
		})
	})
}

// recordResult applies an outcome to the bag in ctx. It is the internal implementation
// behind Run; it is intentionally unexported so outcomes can only be derived from return
// values.
func recordResult(ctx context.Context, baseEvent string, err error) {
	bag := BagFromContext(ctx)
	if bag == nil {
		return
	}
	var fields Fields
	if err != nil {
		// Run the (user-supplied) formatter outside the bag lock.
		fields = getErrorFormatter()(err)
		if len(fields) == 0 {
			fields = Fields{"err": err.Error()}
		}
	}
	bag.setResult(baseEvent, err != nil, fields)
}

// setResult atomically applies an outcome to the bag. errFields is only applied when
// failed is true and no "error" group exists yet.
func (b *FieldBag) setResult(baseEvent string, failed bool, errFields Fields) {
	b.mu.Lock()
	defer b.mu.Unlock()

	_, hasErrGroup := b.groups["error"]
	if failed {
		if !hasErrGroup && len(errFields) > 0 {
			maps.Copy(b.ensurePath("error"), errFields)
		}
		b.outcome = outcomeFailure
		b.message = baseEvent + "-failure"
		return
	}

	// Sticky failure: never downgrade a recorded failure (or an attached error group).
	if b.outcome == outcomeFailure {
		return
	}
	if hasErrGroup {
		b.outcome = outcomeFailure
		b.message = baseEvent + "-failure"
		return
	}
	b.outcome = outcomeSuccess
	b.message = baseEvent + "-success"
}

func panicError(name string, r any) error {
	if e, ok := r.(error); ok {
		return fmt.Errorf("panic in %q: %w", name, e)
	}
	return fmt.Errorf("panic in %q: %v", name, r)
}

// DefaultMaxRollupFailures is the default maximum number of failed iteration
// FieldBag snapshots retained in a LoopRollup summary when LoopOptions.MaxFailures <= 0.
const DefaultMaxRollupFailures = 10

// DefaultMaxRollupWarnings is the default maximum number of non-failed warning iteration
// FieldBag snapshots retained in a LoopRollup summary when LoopOptions.MaxWarnings <= 0.
const DefaultMaxRollupWarnings = 10

const loopWarningMessage = "one or more iterations recorded a warning"

// LoopOptions configures the behavior of LoopRollupWithOptions and LoopEmitWithOptions.
type LoopOptions struct {
	// Concurrency sets the maximum number of iterations executed concurrently.
	// When <= 1, iterations run sequentially on the caller's goroutine.
	Concurrency int

	// MaxFailures caps the number of failed iteration FieldBag snapshots
	// retained in a LoopRollup summary. If <= 0, DefaultMaxRollupFailures (10) is used.
	MaxFailures int

	// MaxWarnings caps the number of non-failed warning iteration FieldBag snapshots
	// retained in a LoopRollup summary. If <= 0, DefaultMaxRollupWarnings (10) is used.
	MaxWarnings int

	// StopOnError stops launching new iterations upon the first failed iteration.
	// When Concurrency > 1, a derived child context is canceled so in-flight
	// iterations can observe cancellation promptly.
	StopOnError bool
}

type indexedErr struct {
	index int
	err   error
}

type indexedSnap struct {
	index int
	snap  Fields
}

func canInsertIndexedSnap(snaps []indexedSnap, capLimit, idx int) bool {
	return capLimit > 0 && (len(snaps) < capLimit || idx < snaps[capLimit-1].index)
}

func insertIndexedSnap(snaps []indexedSnap, capLimit, idx int, snap Fields) []indexedSnap {
	if !canInsertIndexedSnap(snaps, capLimit, idx) {
		return snaps
	}
	pos, _ := slices.BinarySearchFunc(snaps, idx, func(elem indexedSnap, target int) int {
		return cmp.Compare(elem.index, target)
	})
	entry := indexedSnap{index: idx, snap: snap}
	if len(snaps) < capLimit {
		return slices.Insert(snaps, pos, entry)
	}
	copy(snaps[pos+1:], snaps[pos:capLimit-1])
	snaps[pos] = entry
	return snaps
}

func unwrapIndexedSnaps(snaps []indexedSnap) []Fields {
	out := make([]Fields, len(snaps))
	for i, s := range snaps {
		out[i] = s.snap
	}
	return out
}

func joinIndexedErrors(indexed []indexedErr) error {
	if len(indexed) == 0 {
		return nil
	}
	slices.SortFunc(indexed, func(a, b indexedErr) int {
		return cmp.Compare(a.index, b.index)
	})
	errs := make([]error, len(indexed))
	for i, ie := range indexed {
		errs[i] = ie.err
	}
	return errors.Join(errs...)
}

func snapshotIterationBag(iterBag *FieldBag, idx int, dur time.Duration) Fields {
	snap := iterBag.snapshot()
	if snap == nil {
		snap = make(Fields)
	}
	snap["index"] = idx
	snap["durationMs"] = dur.Milliseconds()
	return snap
}

func callIterationSafe[T any](name string, fn func(ctx context.Context, index int, item T) error, iterCtx context.Context, idx int, item T) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicError(name, r)
		}
	}()
	return fn(iterCtx, idx, item)
}

// LoopRollup executes fn for each item in items inside an isolated child FieldBag,
// rolling up aggregate execution metrics into the parent FieldBag under group name
// in O(1) bounded space:
//
//   - "total":           number of iterations executed
//   - "succeeded":       number of successful iterations
//   - "failed":          number of failed iterations
//   - "totalDurationMs": cumulative duration across iterations in milliseconds
//   - "wallDurationMs":  elapsed wall-clock duration in milliseconds (set when Concurrency > 1)
//   - "maxDurationMs":   slowest single iteration in milliseconds
//   - "failures":        capped slice of child FieldBag snapshots for failed iterations
//     (up to DefaultMaxRollupFailures)
//   - "omittedFailures": count of additional failures beyond the cap (only set when > 0)
//   - "warned":          count of iterations that recorded a warning (only set when > 0)
//   - "warning":         plain string summary when warned > 0 so parent Bag.HasWarning() escalates
//   - "warningSamples":  capped slice of child FieldBag snapshots for non-failed warning iterations
//   - "omittedWarnings": count of additional non-failed warning iterations beyond the cap
//
// Successful child FieldBags without warnings are discarded immediately after each iteration
// so payload size and memory remain bounded regardless of len(items). Returns errors.Join of
// any iteration errors.
func LoopRollup[T any](ctx context.Context, name string, items []T, fn func(ctx context.Context, index int, item T) error) error {
	return LoopRollupWithOptions(ctx, name, items, LoopOptions{}, fn)
}

// LoopRollupWithOptions is like LoopRollup but accepts LoopOptions to customize Concurrency,
// MaxFailures, MaxWarnings, and StopOnError behavior.
func LoopRollupWithOptions[T any](ctx context.Context, name string, items []T, opts LoopOptions, fn func(ctx context.Context, index int, item T) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	maxFailures := opts.MaxFailures
	if maxFailures <= 0 {
		maxFailures = DefaultMaxRollupFailures
	}
	maxWarnings := opts.MaxWarnings
	if maxWarnings <= 0 {
		maxWarnings = DefaultMaxRollupWarnings
	}

	loopStart := time.Now()

	var (
		mu                sync.Mutex
		total             int
		succeeded         int
		failed            int
		warned            int
		nonFailedWarnings int
		totalDuration     time.Duration
		maxDuration       time.Duration
		failureSnaps      []indexedSnap
		warningSnaps      []indexedSnap
		errs              []indexedErr
	)

	defer func() {
		summary := Fields{
			"total":           total,
			"succeeded":       succeeded,
			"failed":          failed,
			"totalDurationMs": totalDuration.Milliseconds(),
			"maxDurationMs":   maxDuration.Milliseconds(),
		}
		if opts.Concurrency > 1 {
			summary["wallDurationMs"] = time.Since(loopStart).Milliseconds()
		}
		if len(failureSnaps) > 0 {
			summary["failures"] = unwrapIndexedSnaps(failureSnaps)
			if failed > len(failureSnaps) {
				summary["omittedFailures"] = failed - len(failureSnaps)
			}
		}
		if warned > 0 {
			summary["warned"] = warned
			summary["warning"] = loopWarningMessage
			if len(warningSnaps) > 0 {
				summary["warningSamples"] = unwrapIndexedSnaps(warningSnaps)
			}
			if nonFailedWarnings > len(warningSnaps) {
				summary["omittedWarnings"] = nonFailedWarnings - len(warningSnaps)
			}
		}
		WithGroupFields(ctx, name, summary)
	}()

	recordOutcome := func(i int, iterCtx context.Context, iterBag *FieldBag, iterDuration time.Duration, iterErr error) bool {
		isFailed := iterErr != nil || iterBag.hasGroup("error")
		hasWarn := iterBag.HasWarning()
		if isFailed && iterErr != nil {
			recordResult(iterCtx, name, iterErr)
		}

		mu.Lock()
		defer mu.Unlock()

		total++
		totalDuration += iterDuration
		if iterDuration > maxDuration {
			maxDuration = iterDuration
		}

		if isFailed {
			failed++
			if iterErr != nil {
				errs = append(errs, indexedErr{index: i, err: iterErr})
			}
			if canInsertIndexedSnap(failureSnaps, maxFailures, i) {
				failureSnaps = insertIndexedSnap(failureSnaps, maxFailures, i, snapshotIterationBag(iterBag, i, iterDuration))
			}
		} else {
			succeeded++
		}

		if hasWarn {
			warned++
			if !isFailed {
				nonFailedWarnings++
				if canInsertIndexedSnap(warningSnaps, maxWarnings, i) {
					warningSnaps = insertIndexedSnap(warningSnaps, maxWarnings, i, snapshotIterationBag(iterBag, i, iterDuration))
				}
			}
		}
		return isFailed
	}

	if opts.Concurrency <= 1 {
		for i, item := range items {
			iterStart := time.Now()
			iterCtx := NewContext(ctx)
			iterBag := BagFromContext(iterCtx)

			iterErr := fn(iterCtx, i, item)
			iterDuration := time.Since(iterStart)

			isFailed := recordOutcome(i, iterCtx, iterBag, iterDuration, iterErr)
			if isFailed && opts.StopOnError {
				break
			}
		}
		return joinIndexedErrors(errs)
	}

	if len(items) == 0 {
		return nil
	}

	limit := min(opts.Concurrency, len(items))
	sem := make(chan struct{}, limit)
	var (
		wg      sync.WaitGroup
		stopped atomic.Bool
	)
	loopCtx := ctx
	var cancel context.CancelFunc
	if opts.StopOnError {
		loopCtx, cancel = context.WithCancel(ctx)
		defer cancel()
	}

	for i, item := range items {
		if opts.StopOnError && stopped.Load() {
			break
		}
		sem <- struct{}{}
		if opts.StopOnError && stopped.Load() {
			<-sem
			break
		}

		wg.Add(1)
		go func(idx int, it T) {
			defer wg.Done()
			defer func() { <-sem }()

			iterStart := time.Now()
			iterCtx := NewContext(loopCtx)
			iterBag := BagFromContext(iterCtx)

			iterErr := callIterationSafe(name, fn, iterCtx, idx, it)
			iterDuration := time.Since(iterStart)

			isFailed := recordOutcome(idx, iterCtx, iterBag, iterDuration, iterErr)
			if isFailed && opts.StopOnError {
				if stopped.CompareAndSwap(false, true) && cancel != nil {
					cancel()
				}
			}
		}(i, item)
	}

	wg.Wait()
	return joinIndexedErrors(errs)
}

// LoopEmit executes fn for each item in items inside an isolated child FieldBag and
// immediately flushes an independent canonical log line at the end of each iteration,
// correlated to the parent FieldBag via a "parent" group and an "index" root field.
//
// In addition to emitting per-iteration canonical lines (which pass through any configured
// SamplingHandler for uniform representative sampling), LoopEmit records lightweight
// aggregate counts ("total", "succeeded", "failed", "totalDurationMs", "maxDurationMs")
// under group name on the parent FieldBag. Returns errors.Join of any iteration errors.
func LoopEmit[T any](ctx context.Context, name string, items []T, fn func(ctx context.Context, index int, item T) error) error {
	return LoopEmitWithOptions(ctx, name, items, LoopOptions{}, fn)
}

// LoopEmitWithOptions is like LoopEmit but accepts LoopOptions to customize Concurrency
// and StopOnError behavior.
func LoopEmitWithOptions[T any](ctx context.Context, name string, items []T, opts LoopOptions, fn func(ctx context.Context, index int, item T) error) error {
	if ctx == nil {
		ctx = context.Background()
	}

	parentSnap := BagFromContext(ctx).snapshot()
	parentLogger := rawLoggerFromContext(ctx)
	loopStart := time.Now()

	var (
		mu            sync.Mutex
		total         int
		succeeded     int
		failed        int
		totalDuration time.Duration
		maxDuration   time.Duration
		errs          []indexedErr
	)

	defer func() {
		summary := Fields{
			"total":           total,
			"succeeded":       succeeded,
			"failed":          failed,
			"totalDurationMs": totalDuration.Milliseconds(),
			"maxDurationMs":   maxDuration.Milliseconds(),
		}
		if opts.Concurrency > 1 {
			summary["wallDurationMs"] = time.Since(loopStart).Milliseconds()
		}
		WithGroupFields(ctx, name, summary)
	}()

	recordEmitOutcome := func(i int, iterBag *FieldBag, iterDuration time.Duration, iterErr error) bool {
		isFailed := iterErr != nil || iterBag.hasGroup("error")

		mu.Lock()
		defer mu.Unlock()

		total++
		totalDuration += iterDuration
		if iterDuration > maxDuration {
			maxDuration = iterDuration
		}
		if isFailed {
			failed++
			if iterErr != nil {
				errs = append(errs, indexedErr{index: i, err: iterErr})
			}
		} else {
			succeeded++
		}
		return isFailed
	}

	if opts.Concurrency <= 1 {
		for i, item := range items {
			iterStart := time.Now()
			iterCtx := NewContext(ctx)
			if parentLogger != nil {
				iterCtx = NewContextWithLogger(iterCtx, parentLogger)
			}
			iterBag := BagFromContext(iterCtx)
			iterBag.Set("index", i)
			if len(parentSnap) > 0 {
				iterBag.setGroupMany("parent", deepCopyMap(parentSnap))
			}

			iterErr := fn(iterCtx, i, item)
			recordResult(iterCtx, name, iterErr)
			flushBag(iterCtx, iterBag, name, iterStart)

			iterDuration := time.Since(iterStart)
			isFailed := recordEmitOutcome(i, iterBag, iterDuration, iterErr)
			if isFailed && opts.StopOnError {
				break
			}
		}
		return joinIndexedErrors(errs)
	}

	if len(items) == 0 {
		return nil
	}

	limit := min(opts.Concurrency, len(items))
	sem := make(chan struct{}, limit)
	var (
		wg      sync.WaitGroup
		stopped atomic.Bool
	)
	loopCtx := ctx
	var cancel context.CancelFunc
	if opts.StopOnError {
		loopCtx, cancel = context.WithCancel(ctx)
		defer cancel()
	}

	for i, item := range items {
		if opts.StopOnError && stopped.Load() {
			break
		}
		sem <- struct{}{}
		if opts.StopOnError && stopped.Load() {
			<-sem
			break
		}

		wg.Add(1)
		go func(idx int, it T) {
			defer wg.Done()
			defer func() { <-sem }()

			iterStart := time.Now()
			iterCtx := NewContext(loopCtx)
			if parentLogger != nil {
				iterCtx = NewContextWithLogger(iterCtx, parentLogger)
			}
			iterBag := BagFromContext(iterCtx)
			iterBag.Set("index", idx)
			if len(parentSnap) > 0 {
				iterBag.setGroupMany("parent", deepCopyMap(parentSnap))
			}

			iterErr := callIterationSafe(name, fn, iterCtx, idx, it)
			recordResult(iterCtx, name, iterErr)
			flushBag(iterCtx, iterBag, name, iterStart)

			iterDuration := time.Since(iterStart)
			isFailed := recordEmitOutcome(idx, iterBag, iterDuration, iterErr)
			if isFailed && opts.StopOnError {
				if stopped.CompareAndSwap(false, true) && cancel != nil {
					cancel()
				}
			}
		}(i, item)
	}

	wg.Wait()
	return joinIndexedErrors(errs)
}
