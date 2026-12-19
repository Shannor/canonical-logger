package clog

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ansiReset   = "\x1b[0m"
	ansiDim     = "\x1b[2m"
	ansiBold    = "\x1b[1m"
	ansiRed     = "\x1b[31m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiBlue    = "\x1b[34m"
	ansiMagenta = "\x1b[35m"
	ansiCyan    = "\x1b[36m"
)

// ConsoleFormat specifies the output layout used by ConsoleHandler.
type ConsoleFormat int

const (
	// ConsoleFormatInline renders each canonical log line on a single line (default).
	ConsoleFormatInline ConsoleFormat = iota

	// ConsoleFormatTree renders each canonical log line as a multi-line box-drawing
	// tree with aligned key-value pairs per group.
	ConsoleFormatTree
)

// ConsoleHandlerOptions configures ConsoleHandler behavior.
type ConsoleHandlerOptions struct {
	// Level reports the minimum record level that will be logged.
	// If nil, slog.LevelInfo is used.
	Level slog.Leveler

	// NoColor disables ANSI color escape sequences when true.
	NoColor bool

	// TimeFormat specifies the time layout for timestamps.
	// Defaults to "15:04:05.000" if empty.
	TimeFormat string

	// Format selects single-line inline output (ConsoleFormatInline) or
	// multi-line tree output (ConsoleFormatTree).
	Format ConsoleFormat
}

// ConsoleHandler is a human-readable, optionally colorized slog.Handler
// modeled after zerolog.ConsoleWriter for local development.
type ConsoleHandler struct {
	opts         ConsoleHandlerOptions
	w            io.Writer
	mu           *sync.Mutex
	preformatted []slog.Attr
	groups       []string
}

// NewConsoleHandler creates a new ConsoleHandler writing to w.
func NewConsoleHandler(w io.Writer, opts *ConsoleHandlerOptions) *ConsoleHandler {
	var o ConsoleHandlerOptions
	if opts != nil {
		o = *opts
	}
	if o.TimeFormat == "" {
		o.TimeFormat = "15:04:05.000"
	}
	return &ConsoleHandler{
		opts: o,
		w:    w,
		mu:   &sync.Mutex{},
	}
}

// NewTreeHandler creates a ConsoleHandler configured with ConsoleFormatTree for
// colorized, multi-line tree output in local development.
func NewTreeHandler(w io.Writer, opts *ConsoleHandlerOptions) *ConsoleHandler {
	var o ConsoleHandlerOptions
	if opts != nil {
		o = *opts
	}
	o.Format = ConsoleFormatTree
	return NewConsoleHandler(w, &o)
}

var consoleBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 512))
	},
}

// Enabled implements slog.Handler.Enabled.
func (h *ConsoleHandler) Enabled(_ context.Context, level slog.Level) bool {
	minLevel := slog.LevelInfo
	if h.opts.Level != nil {
		minLevel = h.opts.Level.Level()
	}
	return level >= minLevel
}

// Handle implements slog.Handler.Handle.
func (h *ConsoleHandler) Handle(_ context.Context, r slog.Record) error {
	buf := consoleBufPool.Get().(*bytes.Buffer)
	buf.Reset()

	if h.opts.Format == ConsoleFormatTree {
		h.handleTree(buf, r)
	} else {
		h.handleInline(buf, r)
	}

	h.mu.Lock()
	_, err := h.w.Write(buf.Bytes())
	h.mu.Unlock()

	if buf.Cap() <= 16384 {
		consoleBufPool.Put(buf)
	}
	return err
}

func (h *ConsoleHandler) handleInline(buf *bytes.Buffer, r slog.Record) {
	if !r.Time.IsZero() {
		var timeBuf [64]byte
		ts := r.Time.AppendFormat(timeBuf[:0], h.opts.TimeFormat)
		h.writeColored(buf, ansiDim, string(ts))
		buf.WriteByte(' ')
	}

	lvlLabel, lvlColor := formatConsoleLevel(r.Level)
	h.writeColored(buf, lvlColor, lvlLabel)
	buf.WriteByte(' ')

	h.writeColored(buf, ansiBold, r.Message)

	for _, a := range h.preformatted {
		h.formatAttr(buf, "", a)
	}

	if len(h.groups) == 0 {
		r.Attrs(func(a slog.Attr) bool {
			h.formatAttr(buf, "", a)
			return true
		})
	} else if r.NumAttrs() > 0 {
		recordAttrs := make([]slog.Attr, 0, r.NumAttrs())
		r.Attrs(func(a slog.Attr) bool {
			recordAttrs = append(recordAttrs, a)
			return true
		})
		for i := len(h.groups) - 1; i >= 0; i-- {
			recordAttrs = []slog.Attr{slog.GroupAttrs(h.groups[i], recordAttrs...)}
		}
		for _, a := range recordAttrs {
			h.formatAttr(buf, "", a)
		}
	}

	buf.WriteByte('\n')
}

// WithAttrs implements slog.Handler.WithAttrs.
func (h *ConsoleHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	wrapped := slices.Clone(attrs)
	for i := len(h.groups) - 1; i >= 0; i-- {
		wrapped = []slog.Attr{slog.GroupAttrs(h.groups[i], wrapped...)}
	}
	pre := make([]slog.Attr, 0, len(h.preformatted)+len(wrapped))
	pre = append(pre, h.preformatted...)
	pre = append(pre, wrapped...)
	return &ConsoleHandler{
		opts:         h.opts,
		w:            h.w,
		mu:           h.mu,
		preformatted: pre,
		groups:       slices.Clone(h.groups),
	}
}

// WithGroup implements slog.Handler.WithGroup.
func (h *ConsoleHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	groups := make([]string, 0, len(h.groups)+1)
	groups = append(groups, h.groups...)
	groups = append(groups, name)
	return &ConsoleHandler{
		opts:         h.opts,
		w:            h.w,
		mu:           h.mu,
		preformatted: slices.Clone(h.preformatted),
		groups:       groups,
	}
}

func (h *ConsoleHandler) formatAttr(buf *bytes.Buffer, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}

	key := a.Key
	if prefix != "" && key != "" {
		key = prefix + "." + key
	} else if prefix != "" {
		key = prefix
	}

	if a.Value.Kind() == slog.KindGroup {
		groupAttrs := a.Value.Group()
		if len(groupAttrs) == 0 {
			return
		}
		buf.WriteByte(' ')
		keyColor := ansiCyan
		if key == "error" || strings.HasPrefix(key, "error.") {
			keyColor = ansiRed
		}
		h.writeColored(buf, keyColor, key)
		buf.WriteString("={")
		for i, ga := range groupAttrs {
			if i > 0 {
				buf.WriteByte(' ')
			}
			h.formatGroupMember(buf, key == "error", ga)
		}
		buf.WriteByte('}')
		return
	}

	buf.WriteByte(' ')
	keyColor := ansiCyan
	if key == "error" || key == "err" || key == "gin_error" {
		keyColor = ansiRed
	}
	h.writeColored(buf, keyColor, key)
	buf.WriteByte('=')
	h.writeValue(buf, keyColor == ansiRed, a.Value)
}

func (h *ConsoleHandler) formatGroupMember(buf *bytes.Buffer, isErrGroup bool, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		groupAttrs := a.Value.Group()
		keyColor := ansiCyan
		if isErrGroup || a.Key == "error" {
			keyColor = ansiRed
		}
		h.writeColored(buf, keyColor, a.Key)
		buf.WriteString("={")
		for i, ga := range groupAttrs {
			if i > 0 {
				buf.WriteByte(' ')
			}
			h.formatGroupMember(buf, isErrGroup || a.Key == "error", ga)
		}
		buf.WriteByte('}')
		return
	}

	keyColor := ansiCyan
	if isErrGroup || a.Key == "err" || a.Key == "error" {
		keyColor = ansiRed
	}
	h.writeColored(buf, keyColor, a.Key)
	buf.WriteByte('=')
	h.writeValue(buf, isErrGroup, a.Value)
}

func (h *ConsoleHandler) writeValue(buf *bytes.Buffer, isError bool, v slog.Value) {
	colored := isError && !h.opts.NoColor
	if colored {
		buf.WriteString(ansiRed)
	}
	writeSlogValue(buf, v)
	if colored {
		buf.WriteString(ansiReset)
	}
}

func writeSlogValue(buf *bytes.Buffer, v slog.Value) {
	var scratch [64]byte
	switch v.Kind() {
	case slog.KindString:
		s := v.String()
		if needsQuoting(s) {
			buf.Write(strconv.AppendQuote(scratch[:0], s))
		} else {
			buf.WriteString(s)
		}
	case slog.KindInt64:
		buf.Write(strconv.AppendInt(scratch[:0], v.Int64(), 10))
	case slog.KindUint64:
		buf.Write(strconv.AppendUint(scratch[:0], v.Uint64(), 10))
	case slog.KindFloat64:
		buf.Write(strconv.AppendFloat(scratch[:0], v.Float64(), 'f', -1, 64))
	case slog.KindBool:
		buf.Write(strconv.AppendBool(scratch[:0], v.Bool()))
	case slog.KindDuration:
		buf.WriteString(v.Duration().String())
	case slog.KindTime:
		buf.Write(v.Time().AppendFormat(scratch[:0], time.RFC3339))
	default:
		s := fmt.Sprint(v.Any())
		if needsQuoting(s) {
			buf.Write(strconv.AppendQuote(scratch[:0], s))
		} else {
			buf.WriteString(s)
		}
	}
}

func needsQuoting(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == '"' || c == '=' || c == '{' || c == '}' {
			return true
		}
	}
	return false
}

func (h *ConsoleHandler) writeColored(buf *bytes.Buffer, color, text string) {
	if h.opts.NoColor || color == "" {
		buf.WriteString(text)
		return
	}
	buf.WriteString(color)
	buf.WriteString(text)
	buf.WriteString(ansiReset)
}

func formatConsoleLevel(level slog.Level) (string, string) {
	switch {
	case level >= LevelPanic:
		return "PNC", ansiBold + ansiMagenta
	case level >= LevelFatal:
		return "FTL", ansiBold + ansiRed
	case level >= LevelError:
		return "ERR", ansiRed
	case level >= LevelWarn:
		return "WRN", ansiYellow
	case level >= LevelInfo:
		return "INF", ansiGreen
	case level >= LevelDebug:
		return "DBG", ansiBlue
	default:
		return "TRC", ansiMagenta
	}
}

type treeNode struct {
	name   string
	leaves []slog.Attr
	groups []treeNode
}

func (h *ConsoleHandler) collectAttrs(r slog.Record) []slog.Attr {
	total := len(h.preformatted) + r.NumAttrs()
	if total == 0 {
		return nil
	}
	all := make([]slog.Attr, 0, total)
	all = append(all, h.preformatted...)

	if len(h.groups) == 0 {
		r.Attrs(func(a slog.Attr) bool {
			all = append(all, a)
			return true
		})
	} else if r.NumAttrs() > 0 {
		recordAttrs := make([]slog.Attr, 0, r.NumAttrs())
		r.Attrs(func(a slog.Attr) bool {
			recordAttrs = append(recordAttrs, a)
			return true
		})
		for i := len(h.groups) - 1; i >= 0; i-- {
			recordAttrs = []slog.Attr{slog.GroupAttrs(h.groups[i], recordAttrs...)}
		}
		all = append(all, recordAttrs...)
	}
	return all
}

func (h *ConsoleHandler) handleTree(buf *bytes.Buffer, r slog.Record) {
	if !r.Time.IsZero() {
		var timeBuf [64]byte
		ts := r.Time.AppendFormat(timeBuf[:0], h.opts.TimeFormat)
		h.writeColored(buf, ansiDim, string(ts))
		buf.WriteByte(' ')
	}

	lvlLabel, lvlColor := formatConsoleLevel(r.Level)
	h.writeColored(buf, lvlColor, lvlLabel)
	buf.WriteByte(' ')

	msgColor := ansiBold
	if r.Level >= LevelError {
		msgColor = ansiBold + ansiRed
	}
	h.writeColored(buf, msgColor, r.Message)

	var rootScalars []slog.Attr
	var groups []treeNode

	for _, a := range h.collectAttrs(r) {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			continue
		}
		if a.Value.Kind() == slog.KindGroup {
			groups = append(groups, buildTreeNodes(a.Key, a.Value.Group())...)
		} else {
			rootScalars = append(rootScalars, a)
		}
	}

	if len(rootScalars) > 0 {
		buf.WriteString("  ")
		h.writeColored(buf, ansiDim, "(")
		for i, a := range rootScalars {
			if i > 0 {
				buf.WriteByte(' ')
			}
			keyColor := ansiCyan
			isErr := a.Key == "error" || a.Key == "err"
			if isErr {
				keyColor = ansiRed
			}
			h.writeColored(buf, keyColor, a.Key)
			h.writeColored(buf, ansiDim, "=")
			h.writeTreeValue(buf, isErr, a.Value)
		}
		h.writeColored(buf, ansiDim, ")")
	}
	buf.WriteByte('\n')

	for i, g := range groups {
		isLast := i == len(groups)-1
		isErrGroup := g.name == "error" || strings.HasPrefix(g.name, "error.")
		h.renderTreeNode(buf, "", isLast, isErrGroup, g)
	}
}

func buildTreeNodes(prefix string, attrs []slog.Attr) []treeNode {
	var leaves []slog.Attr
	var subGroups []slog.Attr
	hasSliceElements := false

	for _, a := range attrs {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			continue
		}
		if a.Value.Kind() == slog.KindGroup {
			if len(a.Value.Group()) > 0 {
				if strings.HasPrefix(a.Key, "[") {
					hasSliceElements = true
				}
				subGroups = append(subGroups, a)
			}
			continue
		}
		if a.Value.Kind() == slog.KindAny {
			var slice []Fields
			switch value := a.Value.Any().(type) {
			case []Fields:
				slice = value
			case warningEntries:
				slice = value
			case inheritedWarnings:
				slice = value.entries
			case iterationSnapshots:
				slice = value
			}
			if len(slice) > 0 {
				elemAttrs := make([]slog.Attr, 0, len(slice))
				for idx, elem := range slice {
					elemAttrs = append(elemAttrs, buildGroupAttr(fmt.Sprintf("[%d]", idx), elem))
				}
				subGroups = append(subGroups, slog.GroupAttrs(a.Key, elemAttrs...))
				continue
			}
		}
		leaves = append(leaves, a)
	}

	// If this group only wraps sub-groups (e.g. "campaignService" -> "create"),
	// collapse the path to "campaignService.create" (unless children are slice elements like "[0]").
	if len(leaves) == 0 && len(subGroups) > 0 && !hasSliceElements {
		var collapsed []treeNode
		for _, sg := range subGroups {
			name := sg.Key
			if prefix != "" && name != "" {
				name = prefix + "." + name
			} else if prefix != "" {
				name = prefix
			}
			collapsed = append(collapsed, buildTreeNodes(name, sg.Value.Group())...)
		}
		return collapsed
	}

	if len(leaves) == 0 && len(subGroups) == 0 {
		return nil
	}

	node := treeNode{
		name:   prefix,
		leaves: leaves,
	}
	for _, sg := range subGroups {
		node.groups = append(node.groups, buildTreeNodes(sg.Key, sg.Value.Group())...)
	}
	return []treeNode{node}
}

func (w inheritedWarnings) String() string {
	return fmt.Sprint(w.entries)
}

func (h *ConsoleHandler) renderTreeNode(buf *bytes.Buffer, indent string, isLast, isErrGroup bool, node treeNode) {
	connector := "├─ "
	childIndent := indent + "│  "
	if isLast {
		connector = "└─ "
		childIndent = indent + "   "
	}

	h.writeColored(buf, ansiDim, indent+connector)
	headerColor := ansiBold + ansiCyan
	if isErrGroup {
		headerColor = ansiBold + ansiRed
	}
	h.writeColored(buf, headerColor, node.name)
	buf.WriteByte('\n')

	maxKeyLen := 0
	for _, leaf := range node.leaves {
		if len(leaf.Key) > maxKeyLen {
			maxKeyLen = len(leaf.Key)
		}
	}

	totalChildren := len(node.leaves) + len(node.groups)
	childIdx := 0

	for _, leaf := range node.leaves {
		childIdx++
		leafLast := childIdx == totalChildren
		leafConn := "├─ "
		if leafLast {
			leafConn = "└─ "
		}
		h.writeColored(buf, ansiDim, childIndent+leafConn)

		isErrKey := isErrGroup || leaf.Key == "err" || leaf.Key == "error"
		keyColor := ansiCyan
		if isErrKey {
			keyColor = ansiRed
		}
		h.writeColored(buf, keyColor, leaf.Key)
		h.writeColored(buf, ansiDim, ":")

		padding := maxKeyLen - len(leaf.Key) + 2
		for range padding {
			buf.WriteByte(' ')
		}
		h.writeTreeValue(buf, isErrKey, leaf.Value)
		buf.WriteByte('\n')
	}

	for _, sg := range node.groups {
		childIdx++
		sgLast := childIdx == totalChildren
		sgErr := isErrGroup || sg.name == "error"
		h.renderTreeNode(buf, childIndent, sgLast, sgErr, sg)
	}
}

func (h *ConsoleHandler) writeTreeValue(buf *bytes.Buffer, isError bool, v slog.Value) {
	if h.opts.NoColor {
		writeSlogValue(buf, v)
		return
	}
	color := ""
	switch {
	case isError:
		color = ansiRed
	case v.Kind() == slog.KindBool:
		color = ansiYellow
	case v.Kind() == slog.KindInt64, v.Kind() == slog.KindUint64, v.Kind() == slog.KindFloat64, v.Kind() == slog.KindDuration:
		color = ansiMagenta
	}
	if color != "" {
		buf.WriteString(color)
	}
	writeSlogValue(buf, v)
	if color != "" {
		buf.WriteString(ansiReset)
	}
}
