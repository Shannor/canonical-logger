package clog

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"sync"
)

const (
	LevelTrace = slog.Level(-8)
	LevelDebug = slog.LevelDebug
	LevelInfo  = slog.LevelInfo
	LevelWarn  = slog.LevelWarn
	LevelError = slog.LevelError
	LevelFatal = slog.Level(12)
	LevelPanic = slog.Level(16)
)

// NewJSONHandler creates an slog.JSONHandler with canonical logger standard options,
// mapping the default slog message key ("msg") to "message" and rendering extended
// levels (LevelTrace, LevelFatal, LevelPanic) as "TRACE", "FATAL", and "PANIC".
// ReplaceAttr also visits structured warning fields at their owning group path.
func NewJSONHandler(w io.Writer, opts *slog.HandlerOptions) *slog.JSONHandler {
	if opts == nil {
		opts = &slog.HandlerOptions{}
	}
	userReplace := opts.ReplaceAttr
	optsCopy := *opts
	optsCopy.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 {
			switch a.Key {
			case slog.MessageKey:
				a.Key = "message"
			case slog.LevelKey:
				if level, ok := a.Value.Any().(slog.Level); ok {
					switch {
					case level >= LevelPanic:
						a.Value = slog.StringValue("PANIC")
					case level >= LevelFatal:
						a.Value = slog.StringValue("FATAL")
					case level < LevelDebug:
						a.Value = slog.StringValue("TRACE")
					}
				}
			}
		}
		if userReplace == nil {
			return a
		}
		if a.Value.Kind() == slog.KindAny {
			switch value := a.Value.Any().(type) {
			case warningEntries:
				a.Value = slog.AnyValue(replaceWarningEntries(groups, value, userReplace))
			case inheritedWarnings:
				a.Value = slog.AnyValue(value.replaceEntries(groups, userReplace))
			case iterationSnapshots:
				a.Value = slog.AnyValue(replaceIterationWarnings(value, userReplace))
			}
		}
		return userReplace(groups, a)
	}
	return slog.NewJSONHandler(w, &optsCopy)
}

func (w inheritedWarnings) MarshalJSON() ([]byte, error) {
	return json.Marshal(w.entries)
}

func (w inheritedWarnings) replaceEntries(groups []string, replace func([]string, slog.Attr) slog.Attr) []Fields {
	// Preserve groups added by the logger. Only omit the correlation scopes.
	start := len(groups) - w.ownerDepth - w.parentDepth
	if start >= 0 {
		end := start + w.parentDepth
		groups = slices.Concat(groups[:start], groups[end:])
	}
	return replaceWarningEntries(groups, w.entries, replace)
}

func replaceWarningEntries(groups []string, entries warningEntries, replace func([]string, slog.Attr) slog.Attr) []Fields {
	// Nested paths must not append into the handler's group buffer.
	groups = groups[:len(groups):len(groups)]
	out := make([]Fields, len(entries))
	for i, entry := range entries {
		out[i] = replaceWarningFields(groups, entry, replace)
	}
	return out
}

func replaceWarningFields(groups []string, fields Fields, replace func([]string, slog.Attr) slog.Attr) Fields {
	out := make(Fields, len(fields))
	for key, value := range fields {
		if group, ok := value.(Fields); ok {
			children := replaceWarningFields(append(groups, key), group, replace)
			if len(children) != 0 {
				out[key] = children
			}
			continue
		}
		attr := toSlogAttr(key, value)
		attr.Value = attr.Value.Resolve()
		addWarningAttr(out, replace(groups, attr))
	}
	return out
}

func replaceIterationWarnings(snapshots iterationSnapshots, replace func([]string, slog.Attr) slog.Attr) []Fields {
	out := make([]Fields, len(snapshots))
	for i, snapshot := range snapshots {
		out[i] = replaceSnapshotWarnings(nil, snapshot, replace)
	}
	return out
}

// Only descend into the field bag's groups and typed lists. Caller-provided
// arrays retain the ordinary slog behavior for opaque values.
func replaceSnapshotWarnings(groups []string, snapshot Fields, replace func([]string, slog.Attr) slog.Attr) Fields {
	out := make(Fields, len(snapshot))
	for key, value := range snapshot {
		switch v := value.(type) {
		case Fields:
			value = replaceSnapshotWarnings(append(groups, key), v, replace)
		case warningEntries:
			value = replaceWarningEntries(groups, v, replace)
		case inheritedWarnings:
			value = v.replaceEntries(groups, replace)
		case iterationSnapshots:
			value = replaceIterationWarnings(v, replace)
		}
		out[key] = value
	}
	return out
}

// PrettyJSONHandler wraps an slog.JSONHandler to emit multi-line, indented JSON
// records for human-readable local development and debugging while preserving
// the exact production JSON schema.
type PrettyJSONHandler struct {
	handler slog.Handler
	writer  *prettyJSONWriter
}

type prettyJSONWriter struct {
	mu      sync.Mutex
	w       io.Writer
	prefix  string
	indent  string
	noColor bool
}

func (pw *prettyJSONWriter) Write(p []byte) (int, error) {
	trimmed := bytes.TrimSpace(p)
	if len(trimmed) == 0 {
		return len(p), nil
	}

	buf := consoleBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= 16384 {
			consoleBufPool.Put(buf)
		}
	}()

	pw.mu.Lock()
	prefix := pw.prefix
	indent := pw.indent
	noColor := pw.noColor
	pw.mu.Unlock()

	if err := json.Indent(buf, trimmed, prefix, indent); err != nil {
		pw.mu.Lock()
		_, wErr := pw.w.Write(p)
		pw.mu.Unlock()
		if wErr != nil {
			return 0, wErr
		}
		return len(p), nil
	}
	buf.WriteByte('\n')

	outBytes := buf.Bytes()
	var colorBuf *bytes.Buffer
	if !noColor {
		colorBuf = consoleBufPool.Get().(*bytes.Buffer)
		colorBuf.Reset()
		defer func() {
			if colorBuf.Cap() <= 16384 {
				consoleBufPool.Put(colorBuf)
			}
		}()
		colorizeIndentedJSON(colorBuf, outBytes)
		outBytes = colorBuf.Bytes()
	}

	pw.mu.Lock()
	_, err := pw.w.Write(outBytes)
	pw.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func colorizeIndentedJSON(dst *bytes.Buffer, src []byte) {
	var (
		depth         int
		errGroupDepth int
		lastKey       string
	)

	for i := 0; i < len(src); {
		c := src[i]

		// Whitespace
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			dst.WriteByte(c)
			i++
			continue
		}

		// Structural punctuation
		if c == '{' || c == '}' || c == '[' || c == ']' || c == ':' || c == ',' {
			if c == '{' {
				depth++
				if lastKey == "error" && errGroupDepth == 0 {
					errGroupDepth = depth
				}
			} else if c == '}' {
				if depth == errGroupDepth {
					errGroupDepth = 0
				}
				if depth > 0 {
					depth--
				}
			}
			dst.WriteString(ansiDim)
			dst.WriteByte(c)
			dst.WriteString(ansiReset)
			i++
			continue
		}

		// String token (key or value)
		if c == '"' {
			end := i + 1
			for end < len(src) {
				if src[end] == '\\' {
					end += 2
					continue
				}
				if src[end] == '"' {
					break
				}
				end++
			}
			if end >= len(src) {
				end = len(src) - 1
			}
			token := src[i : end+1]
			unquoted := string(src[i+1 : end])

			// Look ahead past horizontal whitespace to check for ':'
			look := end + 1
			for look < len(src) && (src[look] == ' ' || src[look] == '\t') {
				look++
			}
			isKey := look < len(src) && src[look] == ':'
			inError := errGroupDepth > 0

			if isKey {
				lastKey = unquoted
				keyColor := ansiCyan
				if unquoted == "error" && errGroupDepth == 0 {
					keyColor = ansiBold + ansiRed
				} else if inError || unquoted == "err" || unquoted == "error" {
					keyColor = ansiRed
				}
				dst.WriteString(keyColor)
				dst.Write(token)
				dst.WriteString(ansiReset)
			} else {
				valColor := jsonStringValueColor(lastKey, unquoted, inError)
				dst.WriteString(valColor)
				dst.Write(token)
				dst.WriteString(ansiReset)
			}
			i = end + 1
			continue
		}

		// Number token
		if c == '-' || (c >= '0' && c <= '9') {
			end := i + 1
			for end < len(src) {
				b := src[end]
				if (b >= '0' && b <= '9') || b == '.' || b == 'e' || b == 'E' || b == '+' || b == '-' {
					end++
				} else {
					break
				}
			}
			dst.WriteString(ansiMagenta)
			dst.Write(src[i:end])
			dst.WriteString(ansiReset)
			i = end
			continue
		}

		// Boolean or null literal
		if c >= 'a' && c <= 'z' {
			end := i + 1
			for end < len(src) && src[end] >= 'a' && src[end] <= 'z' {
				end++
			}
			dst.WriteString(ansiYellow)
			dst.Write(src[i:end])
			dst.WriteString(ansiReset)
			i = end
			continue
		}

		dst.WriteByte(c)
		i++
	}
}

func jsonStringValueColor(key, val string, inError bool) string {
	if inError || key == "err" || key == "error" {
		return ansiRed
	}
	switch key {
	case "level", "severity":
		switch val {
		case "PANIC", "FATAL", "ERROR":
			return ansiBold + ansiRed
		case "WARN", "WARNING":
			return ansiYellow
		case "INFO":
			return ansiGreen
		case "DEBUG":
			return ansiBlue
		case "TRACE":
			return ansiMagenta
		}
	case "message":
		return ansiBold
	}
	return ansiGreen
}

// NewPrettyJSONHandler creates a PrettyJSONHandler with canonical logger standard options,
// formatting each JSON log record across multiple lines with 2-space indentation and
// ANSI syntax coloring enabled by default.
// It is a drop-in local development replacement for NewJSONHandler.
func NewPrettyJSONHandler(w io.Writer, opts *slog.HandlerOptions) *PrettyJSONHandler {
	pw := &prettyJSONWriter{
		w:      w,
		indent: "  ",
	}
	return &PrettyJSONHandler{
		handler: NewJSONHandler(pw, opts),
		writer:  pw,
	}
}

// WithIndent configures custom line prefix and indentation strings on the PrettyJSONHandler
// and returns the receiver for chaining. If indent is empty, it defaults to "  ".
func (h *PrettyJSONHandler) WithIndent(prefix, indent string) *PrettyJSONHandler {
	if indent == "" {
		indent = "  "
	}
	h.writer.mu.Lock()
	h.writer.prefix = prefix
	h.writer.indent = indent
	h.writer.mu.Unlock()
	return h
}

// WithNoColor disables or enables ANSI syntax coloring on the PrettyJSONHandler
// and returns the receiver for chaining.
func (h *PrettyJSONHandler) WithNoColor(noColor bool) *PrettyJSONHandler {
	h.writer.mu.Lock()
	h.writer.noColor = noColor
	h.writer.mu.Unlock()
	return h
}

// Enabled implements slog.Handler.Enabled.
func (h *PrettyJSONHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.handler.Enabled(ctx, level)
}

// Handle implements slog.Handler.Handle.
func (h *PrettyJSONHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.WithAttrs.
func (h *PrettyJSONHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &PrettyJSONHandler{
		handler: h.handler.WithAttrs(attrs),
		writer:  h.writer,
	}
}

// WithGroup implements slog.Handler.WithGroup.
func (h *PrettyJSONHandler) WithGroup(name string) slog.Handler {
	return &PrettyJSONHandler{
		handler: h.handler.WithGroup(name),
		writer:  h.writer,
	}
}

// GCPReplaceAttr maps slog.Level keys to Google Cloud Logging "severity" strings
// ("DEBUG", "INFO", "WARNING", "ERROR") and the message key to "message".
// Pass this to slog.HandlerOptions.ReplaceAttr when streaming logs to GCP.
func GCPReplaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.LevelKey:
			level, ok := a.Value.Any().(slog.Level)
			if !ok {
				return a
			}
			var sev string
			switch {
			case level >= slog.LevelError:
				sev = "ERROR"
			case level >= slog.LevelWarn:
				sev = "WARNING"
			case level >= slog.LevelInfo:
				sev = "INFO"
			default:
				sev = "DEBUG"
			}
			return slog.String("severity", sev)
		case slog.MessageKey:
			return slog.String("message", a.Value.String())
		}
	}
	return a
}
