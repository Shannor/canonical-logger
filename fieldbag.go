package clog

import (
	"context"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"
)

// Fields is a convenience alias for map[string]any.
// Fields are the leaf properties of a log line or group.
type Fields = map[string]any

// Groups is a convenience alias for map[string]any.
// Groups represent named sections of the log that are emitted
// as nested JSON objects on the root canonical log line.
type Groups = map[string]any

// Root is a convenience alias for map[string]any.
// Used for the root level of the entire canonical log body.
type Root = map[string]any

// ContextResolver extracts a *FieldBag from a framework-specific context
// when standard context.Value lookup does not match.
type ContextResolver func(ctx context.Context) *FieldBag

var (
	contextResolversMu sync.RWMutex
	contextResolvers   []ContextResolver
)

// RegisterContextResolver registers a fallback ContextResolver invoked by BagFromContext
// when the standard context key is not present (e.g. when a framework wraps or replaces request contexts).
func RegisterContextResolver(resolver ContextResolver) {
	if resolver == nil {
		return
	}
	contextResolversMu.Lock()
	defer contextResolversMu.Unlock()
	contextResolvers = append(contextResolvers, resolver)
}

type fieldBagCtxKey struct{}
type loggerCtxKey struct{}

const defaultCanonicalMessage = "canonical-log-line"

// maxGroupDepth is the maximum nesting depth for dot-separated group paths.
const maxGroupDepth = 3

// FieldBag is a thread-safe accumulator for structured log fields.
// It supports root-level flat fields and named group fields that are
// emitted as nested JSON objects in the canonical log line.
// Groups support dot-separated paths (e.g. "db.getCampaignById") for nesting
// up to maxGroupDepth levels deep.
type FieldBag struct {
	mu             sync.Mutex
	root           Root
	groups         Groups
	message        string
	logger         *slog.Logger
	parent         *FieldBag
	parentSnapshot Fields
	childEmitted   bool
	warned         bool

	// outcome tracks the boundary result recorded by Run so failures are sticky.
	outcome outcome
}

func (b *FieldBag) markParentChildEmitted() {
	if b == nil || b.parent == nil {
		return
	}
	b.parent.setChildEmitted()
}

func (b *FieldBag) setChildEmitted() {
	b.mu.Lock()
	b.childEmitted = true
	b.mu.Unlock()
	if b.parent != nil {
		b.parent.setChildEmitted()
	}
}

func (b *FieldBag) hasEmittedChild() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.childEmitted
}

// outcome is the boundary result recorded on a FieldBag.
type outcome uint8

const (
	outcomeUnset outcome = iota
	outcomeSuccess
	outcomeFailure
)

func (b *FieldBag) setLogger(l *slog.Logger) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logger = l
}

func (b *FieldBag) getLogger() *slog.Logger {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.logger
}

// ensurePath navigates or creates nested maps for a dot-separated group path.
// Returns the deepest map. Caller must hold b.mu.
func (b *FieldBag) ensurePath(path string) Groups {
	parts, depth := splitGroupPath(path)
	return b.ensureParts(parts[:depth])
}

func splitGroupPath(path string) (parts [maxGroupDepth]string, depth uint8) {
	return appendGroupParts(parts, 0, path)
}

func appendGroupParts(parts [maxGroupDepth]string, depth uint8, path string) ([maxGroupDepth]string, uint8) {
	rest := path
	for depth < maxGroupDepth {
		part, after, found := strings.Cut(rest, ".")
		if part != "" {
			parts[depth] = part
			depth++
		}
		if !found {
			break
		}
		rest = after
	}
	return parts, depth
}

func (b *FieldBag) ensureParts(parts []string) Groups {
	if b.groups == nil {
		b.groups = make(Groups)
	}

	current := b.groups
	for _, part := range parts {
		if existing, ok := current[part]; ok {
			if m, ok := existing.(Groups); ok {
				current = m
				continue
			}
		}
		next := make(Groups)
		current[part] = next
		current = next
	}
	return current
}

// deepCopyMap recursively copies nested maps and library-owned warning lists.
func deepCopyMap(src Root) Root {
	out := make(Root, len(src))
	for k, v := range src {
		out[k] = copyFieldValue(v)
	}
	return out
}

func copyFieldValue(value any) any {
	switch value := value.(type) {
	case Fields:
		return deepCopyMap(value)
	case warningEntries:
		return value.clone()
	case inheritedWarnings:
		value.entries = value.entries.clone()
		return value
	default:
		return value
	}
}

// toSlogAttr converts a key-value pair into a typed slog.Attr without reflection
// for common types, nested maps, slog.Attr/Value/LogValuer, and errors.
func toSlogAttr(key string, v any) slog.Attr {
	switch val := v.(type) {
	case string:
		return slog.String(key, val)
	case int:
		return slog.Int(key, val)
	case int64:
		return slog.Int64(key, val)
	case int32:
		return slog.Int64(key, int64(val))
	case uint:
		return slog.Uint64(key, uint64(val))
	case uint64:
		return slog.Uint64(key, val)
	case uint32:
		return slog.Uint64(key, uint64(val))
	case float64:
		return slog.Float64(key, val)
	case float32:
		return slog.Float64(key, float64(val))
	case bool:
		return slog.Bool(key, val)
	case time.Duration:
		return slog.Duration(key, val)
	case time.Time:
		return slog.Time(key, val)
	case map[string]any:
		return buildGroupAttr(key, val)
	case slog.Attr:
		if val.Key == "" {
			val.Key = key
		}
		return val
	case slog.Value:
		return slog.Attr{Key: key, Value: val}
	case slog.LogValuer:
		return slog.Attr{Key: key, Value: val.LogValue()}
	case error:
		return slog.String(key, val.Error())
	default:
		return slog.Any(key, v)
	}
}

// buildGroupAttr recursively constructs a nested slog.Attr group from a map.
func buildGroupAttr(key string, m Groups) slog.Attr {
	attrs := make([]slog.Attr, 0, len(m))
	for k, v := range m {
		attrs = append(attrs, toSlogAttr(k, v))
	}
	return slog.GroupAttrs(key, attrs...)
}

// Set stores a root-level field.
func (b *FieldBag) Set(key string, value any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.root == nil {
		b.root = make(Root)
	}
	b.root[key] = value
}

// SetMany stores multiple root-level fields.
func (b *FieldBag) SetMany(fields Fields) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.root == nil {
		b.root = make(Root, len(fields))
	}
	maps.Copy(b.root, fields)
}

// setGroup stores a single field within a named group.
// The group parameter supports dot-separated paths (e.g. "db.getCampaignById")
// for nesting up to 3 levels deep.
func (b *FieldBag) setGroup(group, key string, value any) {
	parts, depth := splitGroupPath(group)
	if depth == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	target := b.ensureParts(parts[:depth])
	target[key] = value
}

// setGroupMany stores multiple fields within a named group.
// The group parameter supports dot-separated paths (e.g. "db.getCampaignById")
// for nesting up to 3 levels deep.
func (b *FieldBag) setGroupMany(group string, fields Fields) {
	if len(fields) == 0 {
		return
	}
	parts, depth := splitGroupPath(group)
	if depth == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	target := b.ensureParts(parts[:depth])
	maps.Copy(target, fields)
}

// setParentSnapshot stores a detached, read-only snapshot for correlation.
func (b *FieldBag) setParentSnapshot(snapshot Fields) {
	if len(snapshot) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.parentSnapshot = snapshot
}

// groupsWithParent overlays child fields for output and inspection. Warning
// detection reads only the child-owned groups. Caller must hold b.mu.
func (b *FieldBag) groupsWithParent() Groups {
	if b.parentSnapshot == nil {
		return b.groups
	}
	groups := make(Groups, len(b.groups)+1)
	maps.Copy(groups, b.groups)
	parentFields, _ := b.groups["parent"].(Fields)
	groups["parent"] = mergeParentFields(b.parentSnapshot, parentFields)
	return groups
}

func mergeParentFields(snapshot, child Fields) Fields {
	if len(child) == 0 {
		return snapshot
	}
	merged := make(Fields, len(snapshot)+len(child))
	maps.Copy(merged, snapshot)
	for key, value := range child {
		if inherited, ok := snapshot[key].(Fields); ok {
			if local, ok := value.(Fields); ok {
				value = mergeParentFields(inherited, local)
			}
		}
		merged[key] = value
	}
	return merged
}

// setMessage overrides the canonical log line message string.
func (b *FieldBag) setMessage(msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.message = msg
}

// Message returns the message for the canonical log line.
// Falls back to "canonical-log-line" if never set.
func (b *FieldBag) Message() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.message == "" {
		return defaultCanonicalMessage
	}
	return b.message
}

// Attrs returns all accumulated root fields and nested groups as slog.Attrs.
// It is safe to call on a nil *FieldBag (returns nil).
func (b *FieldBag) Attrs() []slog.Attr {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	groups := b.groupsWithParent()
	attrs := make([]slog.Attr, 0, len(b.root)+len(groups))
	return b.appendAttrsLocked(attrs, groups)
}

func (b *FieldBag) appendAttrs(prefix []slog.Attr) []slog.Attr {
	if b == nil {
		return prefix
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	groups := b.groupsWithParent()
	needed := len(b.root) + len(groups)
	if needed == 0 {
		return prefix
	}
	out := make([]slog.Attr, len(prefix), len(prefix)+needed)
	copy(out, prefix)
	return b.appendAttrsLocked(out, groups)
}

func (b *FieldBag) appendAttrsLocked(attrs []slog.Attr, groups Groups) []slog.Attr {
	for k, v := range b.root {
		attrs = append(attrs, toSlogAttr(k, v))
	}

	for groupName, groupValue := range groups {
		attrs = append(attrs, toSlogAttr(groupName, groupValue))
	}

	return attrs
}

// NewContext creates a new FieldBag, stores it in the context, and returns the updated context.
// If ctx already carries a custom *slog.Logger, the new FieldBag inherits it.
func NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, fieldBagCtxKey{}, &FieldBag{
		logger: rawLoggerFromContext(ctx),
		parent: BagFromContext(ctx),
	})
}

// NewContextWithLogger returns a new context carrying the given *slog.Logger.
// If a FieldBag is present in ctx, its logger is also updated so canonical flushes
// use the updated logger even when callers do not reassign the outer request/task context.
func NewContextWithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	if bag := BagFromContext(ctx); bag != nil {
		bag.setLogger(logger)
	}
	return context.WithValue(ctx, loggerCtxKey{}, logger)
}

func rawLoggerFromContext(ctx context.Context) *slog.Logger {
	if ctx == nil {
		return nil
	}
	if l, ok := ctx.Value(loggerCtxKey{}).(*slog.Logger); ok && l != nil {
		if bag := BagFromContext(ctx); bag != nil {
			if bagLogger := bag.getLogger(); bagLogger != nil {
				return bagLogger
			}
		}
		return l
	}
	if bag := BagFromContext(ctx); bag != nil {
		if l := bag.getLogger(); l != nil {
			return l
		}
	}
	return nil
}

// LoggerFromContext retrieves the *slog.Logger from the context, or returns slog.Default() if none is set.
func LoggerFromContext(ctx context.Context) *slog.Logger {
	if l := rawLoggerFromContext(ctx); l != nil {
		return l
	}
	return slog.Default()
}

// BagFromContext retrieves the FieldBag from the context. Returns nil if not present.
// It checks the standard context chain first, then evaluates any registered ContextResolver hooks.
func BagFromContext(ctx context.Context) *FieldBag {
	if ctx == nil {
		return nil
	}

	if bag, ok := ctx.Value(fieldBagCtxKey{}).(*FieldBag); ok && bag != nil {
		return bag
	}

	contextResolversMu.RLock()
	resolvers := contextResolvers
	contextResolversMu.RUnlock()

	for _, resolve := range resolvers {
		if bag := resolve(ctx); bag != nil {
			return bag
		}
	}

	return nil
}

// WithField adds a root-level field to the FieldBag in the context.
// No-op if no FieldBag is present.
func WithField(ctx context.Context, key string, value any) context.Context {
	bag := BagFromContext(ctx)
	if bag == nil {
		return ctx
	}
	bag.Set(key, value)
	return ctx
}

// WithFields adds multiple root-level fields to the FieldBag in the context.
// No-op if no FieldBag is present.
func WithFields(ctx context.Context, fields Fields) context.Context {
	bag := BagFromContext(ctx)
	if bag == nil {
		return ctx
	}
	bag.SetMany(fields)
	return ctx
}

// WithWarning appends a structured warning to the root "warnings" list in the
// active FieldBag. The code identifies the condition and fields supplies
// optional details. A warning can raise the final log level without changing
// the outcome.
// The "warnings" key is reserved in scopes using this API. No-op if there is
// no FieldBag or code is empty.
func WithWarning(ctx context.Context, code string, fields Fields) context.Context {
	if bag := BagFromContext(ctx); bag != nil && code != "" {
		bag.addWarning(nil, code, fields)
	}
	return ctx
}

// WithAttrs adds strongly-typed slog.Attr values as root-level fields to the FieldBag in the context.
// No-op if no FieldBag is present.
func WithAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	bag := BagFromContext(ctx)
	if bag == nil || len(attrs) == 0 {
		return ctx
	}
	bag.mu.Lock()
	defer bag.mu.Unlock()
	if bag.root == nil {
		bag.root = make(Root, len(attrs))
	}
	for _, a := range attrs {
		if a.Key != "" {
			bag.root[a.Key] = a.Value
		}
	}
	return ctx
}

// WithGroupField adds a single field to a named group in the FieldBag in the context.
// No-op if no FieldBag is present.
//
// Deprecated: Use [Group] with [GroupScope.Set] instead (e.g. clog.Group(ctx, group).Set(key, value)).
// Will be removed in a future release.
func WithGroupField(ctx context.Context, group, key string, value any) context.Context {
	Group(ctx, group).Set(key, value)
	return ctx
}

// WithGroupFields adds multiple fields to a named group in the FieldBag in the context.
// No-op if no FieldBag is present.
//
// Deprecated: Use [Group] with [GroupScope.Fields] instead (e.g. clog.Group(ctx, group).Fields(fields)).
// Will be removed in a future release.
func WithGroupFields(ctx context.Context, group string, fields Fields) context.Context {
	Group(ctx, group).Fields(fields)
	return ctx
}

// WithGroupAttrs adds strongly-typed slog.Attr values to a named group in the FieldBag in the context.
// No-op if no FieldBag is present.
//
// Deprecated: Use [Group] with [GroupScope.Attrs] instead (e.g. clog.Group(ctx, group).Attrs(attrs...)).
// Will be removed in a future release.
func WithGroupAttrs(ctx context.Context, group string, attrs ...slog.Attr) context.Context {
	Group(ctx, group).Attrs(attrs...)
	return ctx
}

// GroupScope is a zero-allocation handle bound to a named group path on a FieldBag.
// Its zero value is valid and acts as a no-op.
type GroupScope struct {
	bag   *FieldBag
	parts [maxGroupDepth]string
	depth uint8
}

// Group binds a GroupScope to the dot-separated group path (up to 3 levels deep,
// e.g. "fireteamService.startSessions") on ctx's FieldBag.
//
// Binding is lazy: no group object is created in the FieldBag until a field is written,
// so an early return before any write never emits an empty group. If ctx carries no
// FieldBag, all methods on the returned GroupScope are safe no-ops.
func Group(ctx context.Context, group string) GroupScope {
	bag := BagFromContext(ctx)
	if bag == nil {
		return GroupScope{}
	}
	parts, depth := splitGroupPath(group)
	return GroupScope{
		bag:   bag,
		parts: parts,
		depth: depth,
	}
}

// Group returns a derived GroupScope nested under g by appending the dot-separated
// segments in group (capped at 3 total levels) without modifying g.
// No-op if no FieldBag is bound.
func (g GroupScope) Group(group string) GroupScope {
	if g.bag == nil || group == "" || g.depth >= maxGroupDepth {
		return g
	}
	g.parts, g.depth = appendGroupParts(g.parts, g.depth, group)
	return g
}

// Set adds a single field to the group and returns g for optional chaining.
// No-op if no FieldBag is bound or the group path is empty.
func (g GroupScope) Set(key string, value any) GroupScope {
	if g.bag == nil || g.depth == 0 {
		return g
	}
	g.bag.mu.Lock()
	defer g.bag.mu.Unlock()
	target := g.bag.ensureParts(g.parts[:g.depth])
	target[key] = value
	return g
}

// Fields adds multiple fields to the group and returns g for optional chaining.
// No-op if no FieldBag is bound, the group path is empty, or fields is empty.
func (g GroupScope) Fields(fields Fields) GroupScope {
	if g.bag == nil || g.depth == 0 || len(fields) == 0 {
		return g
	}
	g.bag.mu.Lock()
	defer g.bag.mu.Unlock()
	target := g.bag.ensureParts(g.parts[:g.depth])
	maps.Copy(target, fields)
	return g
}

// Warning appends a structured warning to the group's "warnings" list and
// returns g for optional chaining. The code identifies the condition and fields
// supplies optional details. The "warnings" key is reserved in scopes using this
// API. No-op if the scope is unbound, the path is empty, or code is empty.
func (g GroupScope) Warning(code string, fields Fields) GroupScope {
	if g.bag != nil && g.depth != 0 && code != "" {
		g.bag.addWarning(g.parts[:g.depth], code, fields)
	}
	return g
}

// Attrs adds strongly-typed slog.Attr values to the group and returns g for optional chaining.
// No-op if no FieldBag is bound, the group path is empty, or attrs has no non-empty keys.
func (g GroupScope) Attrs(attrs ...slog.Attr) GroupScope {
	if g.bag == nil || g.depth == 0 || len(attrs) == 0 {
		return g
	}
	g.bag.mu.Lock()
	defer g.bag.mu.Unlock()
	var target Groups
	for _, a := range attrs {
		if a.Key != "" {
			if target == nil {
				target = g.bag.ensureParts(g.parts[:g.depth])
			}
			target[a.Key] = a.Value
		}
	}
	return g
}

// DurationMs records elapsed milliseconds since start under the "durationMs" key
// and returns g for optional chaining. No-op if no FieldBag is bound or the group path is empty.
func (g GroupScope) DurationMs(start time.Time) GroupScope {
	if g.bag == nil || g.depth == 0 {
		return g
	}
	return g.Set("durationMs", time.Since(start).Milliseconds())
}

// WithMessage overrides the canonical log line message string in the context's FieldBag.
// No-op if no FieldBag is present.
func WithMessage(ctx context.Context, msg string) context.Context {
	bag := BagFromContext(ctx)
	if bag == nil {
		return ctx
	}
	bag.setMessage(msg)
	return ctx
}

// getGroup returns a deep copy of the named group's fields, or nil if not present.
// Supports dot-separated paths (e.g. "db.getCampaignById").
// Safe to call on a nil *FieldBag (returns nil).
func (b *FieldBag) getGroup(name string) Groups {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	current := b.groupsWithParent()
	rest := name
	for {
		part, after, found := strings.Cut(rest, ".")
		if part != "" {
			v, ok := current[part]
			if !ok {
				return nil
			}
			m, ok := v.(Groups)
			if !ok {
				return nil
			}
			current = m
		}
		if !found {
			break
		}
		rest = after
	}
	return deepCopyMap(current)
}

// snapshot returns a deep copy of all root fields and all groups as a single map.
// Groups fields are stored as nested map[string]any under their group name.
// Safe to call on a nil *FieldBag (returns nil).
func (b *FieldBag) snapshot() Root {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	groups := b.groupsWithParent()
	out := make(Root, len(b.root)+len(groups))
	for k, v := range b.root {
		out[k] = copyFieldValue(v)
	}
	for k, v := range groups {
		out[k] = copyFieldValue(v)
	}
	return out
}

func (b *FieldBag) correlationSnapshot() Fields {
	snapshot := b.snapshot()
	markInheritedWarnings(snapshot, 0)
	return snapshot
}

// Record the added parent scope on warning lists without changing the snapshot's
// JSON shape. Rollup samples already resolve their warnings in the item scope.
func markInheritedWarnings(fields Fields, depth int) {
	for key, value := range fields {
		switch value := value.(type) {
		case Fields:
			markInheritedWarnings(value, depth+1)
		case warningEntries:
			fields[key] = inheritedWarnings{entries: value, ownerDepth: depth, parentDepth: 1}
		case inheritedWarnings:
			value.parentDepth++
			fields[key] = value
		}
	}
}

// HasGroup reports whether the named group path exists in the FieldBag.
// Supports dot-separated paths (e.g. "db.getCampaignById").
// Safe to call on a nil *FieldBag (returns false).
func (b *FieldBag) HasGroup(name string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	current := b.groups
	if b.parentSnapshot != nil {
		first, _, _ := strings.Cut(strings.TrimLeft(name, "."), ".")
		if first == "parent" {
			current = b.groupsWithParent()
		}
	}
	rest := name
	for {
		part, after, found := strings.Cut(rest, ".")
		if part != "" {
			v, ok := current[part]
			if !ok {
				return false
			}
			if m, ok := v.(Groups); ok {
				current = m
			} else {
				return true
			}
		}
		if !found {
			break
		}
		rest = after
	}
	return true
}

func (b *FieldBag) hasGroup(name string) bool {
	return b.HasGroup(name)
}

const (
	warning  = "warning"
	warnings = "warnings"
)

type warningEntries []Fields

func (entries warningEntries) clone() warningEntries {
	out := make(warningEntries, len(entries))
	for i, entry := range entries {
		out[i] = deepCopyMap(entry)
	}
	return out
}

type inheritedWarnings struct {
	entries     warningEntries
	ownerDepth  int
	parentDepth int
}

// HasWarning reports whether the bag has a structured warning or a legacy
// "warning" or "warnings" field or group. Copied parent data is correlation
// context and does not contribute to the child's severity.
// Safe to call on a nil *FieldBag (returns false).
func (b *FieldBag) HasWarning() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.warned {
		return true
	}
	if _, ok := b.root[warning]; ok {
		return true
	}
	if _, ok := b.root[warnings]; ok {
		return true
	}
	for key, value := range b.groups {
		if isWarning(key, value) {
			return true
		}
	}
	return false
}

func (b *FieldBag) hasWarning() bool {
	return b.HasWarning()
}

func isWarning(key string, value any) bool {
	if key == warning || key == warnings {
		return true
	}
	if group, ok := value.(Fields); ok {
		for key, value := range group {
			if isWarning(key, value) {
				return true
			}
		}
	}
	return false
}

func (b *FieldBag) addWarning(path []string, code string, fields Fields) {
	entry := make(Fields, len(fields)+1)
	for key, value := range fields {
		addWarningAttr(entry, toSlogAttr(key, value))
	}
	entry["code"] = code

	b.mu.Lock()
	defer b.mu.Unlock()
	var target Fields
	if len(path) == 0 {
		if b.root == nil {
			b.root = make(Root)
		}
		target = b.root
	} else {
		target = b.ensureParts(path)
	}
	entries, _ := target[warnings].(warningEntries)
	target[warnings] = append(entries, entry)
	b.warned = true
}

// Resolve attrs before placing them in the warning array, where slog treats
// the array as a single value and does not resolve its members.
func addWarningAttr(fields Fields, attr slog.Attr) {
	value := attr.Value.Resolve()
	if value.Kind() == slog.KindGroup {
		group := fields
		if attr.Key != "" {
			group = make(Fields, len(value.Group()))
		}
		for _, member := range value.Group() {
			addWarningAttr(group, member)
		}
		if attr.Key != "" && len(group) != 0 {
			fields[attr.Key] = group
		}
	} else if attr.Key != "" {
		fields[attr.Key] = value.Any()
	}
}
