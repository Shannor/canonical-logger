package clog

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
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
		if userReplace != nil {
			return userReplace(groups, a)
		}
		return a
	}
	return slog.NewJSONHandler(w, &optsCopy)
}

// PrettyJSONHandler wraps an slog.JSONHandler to emit multi-line, indented JSON
// records for human-readable local development and debugging while preserving
// the exact production JSON schema.
type PrettyJSONHandler struct {
	handler slog.Handler
	writer  *prettyJSONWriter
}

type prettyJSONWriter struct {
	mu     sync.Mutex
	w      io.Writer
	prefix string
	indent string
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

	if err := json.Indent(buf, trimmed, pw.prefix, pw.indent); err != nil {
		pw.mu.Lock()
		_, wErr := pw.w.Write(p)
		pw.mu.Unlock()
		if wErr != nil {
			return 0, wErr
		}
		return len(p), nil
	}
	buf.WriteByte('\n')

	pw.mu.Lock()
	_, err := pw.w.Write(buf.Bytes())
	pw.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// NewPrettyJSONHandler creates a PrettyJSONHandler with canonical logger standard options,
// formatting each JSON log record across multiple lines with 2-space indentation.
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
