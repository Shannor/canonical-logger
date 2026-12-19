// Package clog tests for FieldBag
package clog

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureEvent logs the FieldBag's attributes using slog.NewJSONHandler and returns the unmarshaled JSON.
func captureEvent(t *testing.T, bag *FieldBag) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	h := NewJSONHandler(&buf, nil)
	logger := slog.New(h)
	msg := "canonical-log-line"
	if bag != nil {
		msg = bag.Message()
	}
	logger.LogAttrs(context.Background(), slog.LevelInfo, msg, bag.Attrs()...)

	var out map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out))
	return out
}

func TestFieldBag_RootFields(t *testing.T) {
	bag := &FieldBag{}
	bag.Set("key1", "val1")
	bag.Set("key2", 42)

	out := captureEvent(t, bag)
	assert.Equal(t, "val1", out["key1"])
	assert.Equal(t, float64(42), out["key2"])
}

func TestFieldBag_SetMany(t *testing.T) {
	bag := &FieldBag{}
	bag.SetMany(Fields{
		"k1": "v1",
		"k2": 100,
	})

	out := captureEvent(t, bag)
	assert.Equal(t, "v1", out["k1"])
	assert.Equal(t, float64(100), out["k2"])
}

func TestFieldBag_GroupFields(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("user", "id", "usr-123")
	bag.setGroup("user", "is_admin", false)

	out := captureEvent(t, bag)
	userGroup, ok := out["user"].(map[string]any)
	require.True(t, ok, "expected 'user' to be a JSON object")
	assert.Equal(t, "usr-123", userGroup["id"])
	assert.Equal(t, false, userGroup["is_admin"])
}

func TestFieldBag_SetGroupMany(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroupMany("event", map[string]any{
		"id":    "evt-456",
		"title": "Concert",
	})

	out := captureEvent(t, bag)
	eventGroup, ok := out["event"].(map[string]any)
	require.True(t, ok, "expected 'event' to be a JSON object")
	assert.Equal(t, "evt-456", eventGroup["id"])
	assert.Equal(t, "Concert", eventGroup["title"])
}

func TestFieldBag_SameKeyOverwrite(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("user", "id", "first")
	bag.setGroup("user", "id", "second")

	out := captureEvent(t, bag)
	userGroup, ok := out["user"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "second", userGroup["id"])
}

func TestFieldBag_MultipleGroups(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("user", "id", "usr-1")
	bag.setGroup("campaign", "id", "cmp-1")
	bag.setGroup("campaign", "status", "sent")

	out := captureEvent(t, bag)

	userGroup, ok := out["user"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "usr-1", userGroup["id"])

	campaignGroup, ok := out["campaign"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "cmp-1", campaignGroup["id"])
	assert.Equal(t, "sent", campaignGroup["status"])
}

func TestFieldBag_ConcurrentWrites(t *testing.T) {
	bag := &FieldBag{}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			bag.Set("root_key", n)
			bag.setGroup("group", "key", n)
		}(i)
	}
	wg.Wait()

	out := captureEvent(t, bag)
	assert.Contains(t, out, "root_key")
	assert.Contains(t, out, "group")
}

func TestFieldBag_NilBag_Attrs(t *testing.T) {
	var bag *FieldBag
	var buf bytes.Buffer
	logger := slog.New(NewJSONHandler(&buf, nil))
	logger.LogAttrs(context.Background(), slog.LevelInfo, "ok", bag.Attrs()...)

	var out map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out))
	assert.Equal(t, "ok", out["message"])
	assert.NotContains(t, out, "user")
}

func TestFieldBag_ContextHelpers(t *testing.T) {
	ctx := context.Background()

	// BagFromContext on empty context returns nil
	assert.Nil(t, BagFromContext(ctx))

	// WithField on empty context is a no-op
	ctx2 := WithField(ctx, "k", "v")
	assert.Equal(t, ctx, ctx2)

	// WithFields on empty context is a no-op
	ctxFields := WithFields(ctx, Fields{"k": "v"})
	assert.Equal(t, ctx, ctxFields)

	// WithMessage on empty context is a no-op
	ctxMsg := WithMessage(ctx, "msg")
	assert.Equal(t, ctx, ctxMsg)

	// NewContext creates a FieldBag and stores it
	ctx3 := NewContext(ctx)
	bag := BagFromContext(ctx3)
	require.NotNil(t, bag)

	ctx3 = WithField(ctx3, "root", "r1")
	ctx3 = WithFields(ctx3, Fields{"extra_root": "r2"})
	ctx3 = WithGroupField(ctx3, "user", "id", "u1")
	ctx3 = WithGroupFields(ctx3, "event", map[string]any{"id": "e1"})
	ctx3 = WithMessage(ctx3, "custom-message")

	bag = BagFromContext(ctx3)
	require.NotNil(t, bag)

	out := captureEvent(t, bag)
	assert.Equal(t, "r1", out["root"])
	assert.Equal(t, "r2", out["extra_root"])

	userGroup, ok := out["user"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "u1", userGroup["id"])

	eventGroup, ok := out["event"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "e1", eventGroup["id"])

	assert.Equal(t, "custom-message", bag.Message())
}

func TestFieldBag_MessageDefault(t *testing.T) {
	bag := &FieldBag{}
	assert.Equal(t, "canonical-log-line", bag.Message())
}

func TestFieldBag_MessageOverride(t *testing.T) {
	bag := &FieldBag{}
	bag.setMessage("my-override")
	assert.Equal(t, "my-override", bag.Message())
}

func TestFieldBag_GetGroup(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("actor", "id", "u1")
	bag.setGroup("actor", "is_admin", true)

	got := bag.getGroup("actor")
	require.NotNil(t, got)
	assert.Equal(t, "u1", got["id"])
	assert.Equal(t, true, got["is_admin"])
}

func TestFieldBag_GetGroup_Missing(t *testing.T) {
	bag := &FieldBag{}
	assert.Nil(t, bag.getGroup("nonexistent"))
}

func TestFieldBag_GetGroup_NilBag(t *testing.T) {
	var bag *FieldBag
	assert.Nil(t, bag.getGroup("actor"))
}

func TestFieldBag_GetGroup_IsCopy(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("actor", "id", "u1")

	got := bag.getGroup("actor")
	got["extra"] = "injected"

	got2 := bag.getGroup("actor")
	assert.NotContains(t, got2, "extra")
}

func TestFieldBag_Snapshot_Empty(t *testing.T) {
	bag := &FieldBag{}
	snap := bag.snapshot()
	assert.NotNil(t, snap)
	assert.Empty(t, snap)
}

func TestFieldBag_Snapshot_NilBag(t *testing.T) {
	var bag *FieldBag
	assert.Nil(t, bag.snapshot())
}

func TestFieldBag_Snapshot_RootAndGroups(t *testing.T) {
	bag := &FieldBag{}
	bag.Set("job", "cron")
	bag.setGroup("actor", "id", "u1")
	bag.setGroup("actor", "is_admin", false)
	bag.setGroup("campaign", "id", "c1")

	snap := bag.snapshot()
	require.NotNil(t, snap)

	assert.Equal(t, "cron", snap["job"])

	actor, ok := snap["actor"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "u1", actor["id"])
	assert.Equal(t, false, actor["is_admin"])

	campaign, ok := snap["campaign"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "c1", campaign["id"])
}

func TestFieldBag_Snapshot_IsCopy(t *testing.T) {
	bag := &FieldBag{}
	bag.Set("job", "cron")
	bag.setGroup("actor", "id", "u1")

	snap := bag.snapshot()
	snap["job"] = "mutated"
	actorSnap := snap["actor"].(map[string]any)
	actorSnap["id"] = "mutated"

	assert.Equal(t, "cron", bag.root["job"])
	got := bag.getGroup("actor")
	assert.Equal(t, "u1", got["id"])
}

func TestFieldBag_SnapshotLeavesCallerSlicesOpaque(t *testing.T) {
	ctx := NewContext(t.Context())
	items := []Fields{{}}
	items[0]["relatedItems"] = items
	Group(ctx, "job.sync").Set("items", items)

	snapshot := BagFromContext(ctx).snapshot()
	stored := snapshot["job"].(Fields)["sync"].(Fields)["items"].([]Fields)
	assert.Same(t, &items[0], &stored[0])
}

// --- Nested sub-group tests ---

func TestFieldBag_NestedGroup_TwoLevels(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroupMany("db.getCampaign", map[string]any{
		"table":     "campaigns",
		"operation": "findFirst",
	})

	out := captureEvent(t, bag)
	db, ok := out["db"].(map[string]any)
	require.True(t, ok, "expected 'db' to be a JSON object")
	getCampaign, ok := db["getCampaign"].(map[string]any)
	require.True(t, ok, "expected 'db.getCampaign' to be a JSON object")
	assert.Equal(t, "campaigns", getCampaign["table"])
	assert.Equal(t, "findFirst", getCampaign["operation"])
}

func TestFieldBag_NestedGroup_ThreeLevels(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("db.getCampaign.timing", "durationMs", float64(42))

	out := captureEvent(t, bag)
	db := out["db"].(map[string]any)
	getCampaign := db["getCampaign"].(map[string]any)
	timing := getCampaign["timing"].(map[string]any)
	assert.Equal(t, float64(42), timing["durationMs"])
}

func TestFieldBag_NestedGroup_DepthTruncation(t *testing.T) {
	bag := &FieldBag{}
	// "a.b.c.d" should truncate to "a.b.c" — field goes into level 3
	bag.setGroup("a.b.c.d", "key", "value")

	out := captureEvent(t, bag)
	a := out["a"].(map[string]any)
	b := a["b"].(map[string]any)
	c := b["c"].(map[string]any)
	assert.Equal(t, "value", c["key"])
	assert.Nil(t, c["d"])
}

func TestFieldBag_NestedGroup_SiblingMerge(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroupMany("db.getCampaign", map[string]any{"table": "campaigns"})
	bag.setGroupMany("db.getAttendees", map[string]any{"table": "attendees"})

	out := captureEvent(t, bag)
	db := out["db"].(map[string]any)

	getCampaign := db["getCampaign"].(map[string]any)
	assert.Equal(t, "campaigns", getCampaign["table"])

	getAttendees := db["getAttendees"].(map[string]any)
	assert.Equal(t, "attendees", getAttendees["table"])
}

func TestFieldBag_NestedGroup_FlatAndNestedCoexist(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("db", "connectionPool", "active")
	bag.setGroupMany("db.getCampaign", map[string]any{"table": "campaigns"})

	out := captureEvent(t, bag)
	db := out["db"].(map[string]any)
	assert.Equal(t, "active", db["connectionPool"])

	getCampaign := db["getCampaign"].(map[string]any)
	assert.Equal(t, "campaigns", getCampaign["table"])
}

func TestFieldBag_HasGroup_PartialPath(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("db.getCampaign", "table", "campaigns")

	assert.True(t, bag.hasGroup("db"))
	assert.True(t, bag.hasGroup("db.getCampaign"))
	assert.False(t, bag.hasGroup("db.nonexistent"))
	assert.False(t, bag.hasGroup("other"))
}

func TestFieldBag_GetGroup_PartialPath(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroupMany("db.getCampaign", map[string]any{"table": "campaigns"})
	bag.setGroupMany("db.getAttendees", map[string]any{"table": "attendees"})

	dbGroup := bag.getGroup("db")
	require.NotNil(t, dbGroup)

	getCampaign, ok := dbGroup["getCampaign"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "campaigns", getCampaign["table"])

	getAttendees, ok := dbGroup["getAttendees"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "attendees", getAttendees["table"])
}

func TestFieldBag_GetGroup_FullPath(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroupMany("db.getCampaign", map[string]any{"table": "campaigns", "operation": "findFirst"})

	got := bag.getGroup("db.getCampaign")
	require.NotNil(t, got)
	assert.Equal(t, "campaigns", got["table"])
	assert.Equal(t, "findFirst", got["operation"])
	assert.Nil(t, got["getCampaign"])
}

func TestFieldBag_GetGroup_DeepCopy(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroupMany("db.getCampaign", map[string]any{"table": "campaigns"})

	got := bag.getGroup("db")
	getCampaign := got["getCampaign"].(map[string]any)
	getCampaign["table"] = "mutated"

	original := bag.getGroup("db.getCampaign")
	assert.Equal(t, "campaigns", original["table"])
}

func TestFieldBag_Snapshot_WithNestedGroups(t *testing.T) {
	bag := &FieldBag{}
	bag.Set("job", "cron")
	bag.setGroupMany("db.getCampaign", map[string]any{"table": "campaigns"})

	snap := bag.snapshot()
	assert.Equal(t, "cron", snap["job"])

	db, ok := snap["db"].(map[string]any)
	require.True(t, ok)
	getCampaign, ok := db["getCampaign"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "campaigns", getCampaign["table"])

	getCampaign["table"] = "mutated"
	original := bag.getGroup("db.getCampaign")
	assert.Equal(t, "campaigns", original["table"])
}

func TestFieldBag_NestedGroup_EdgeCase_EmptySegments(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup(".db.method", "k1", "v1")
	bag.setGroup("db.method.", "k2", "v2")
	bag.setGroup("db..method", "k3", "v3")
	bag.setGroup(".db..method.sub", "k4", "v4")

	got := bag.getGroup("db.method")
	require.NotNil(t, got)
	assert.Equal(t, "v1", got["k1"])
	assert.Equal(t, "v2", got["k2"])
	assert.Equal(t, "v3", got["k3"])

	sub := bag.getGroup("db.method.sub")
	require.NotNil(t, sub)
	assert.Equal(t, "v4", sub["k4"])
}

func TestFieldBag_NestedGroup_ConcurrentWrites(t *testing.T) {
	bag := &FieldBag{}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			group := "db.method" + string(rune('A'+n%26))
			bag.setGroup(group, "n", n)
		}(i)
	}
	wg.Wait()

	out := captureEvent(t, bag)
	assert.Contains(t, out, "db")
}

func TestFieldBag_NestedGroup_BackwardCompat_FlatGroups(t *testing.T) {
	bag := &FieldBag{}
	bag.setGroup("user", "id", "usr-123")
	bag.setGroup("user", "isAdmin", false)
	bag.setGroupMany("campaign", map[string]any{"id": "cmp-1", "status": "sent"})

	out := captureEvent(t, bag)

	userGroup := out["user"].(map[string]any)
	assert.Equal(t, "usr-123", userGroup["id"])
	assert.Equal(t, false, userGroup["isAdmin"])

	campaignGroup := out["campaign"].(map[string]any)
	assert.Equal(t, "cmp-1", campaignGroup["id"])
	assert.Equal(t, "sent", campaignGroup["status"])
}

func TestFieldBag_HasWarning(t *testing.T) {
	var nilBag *FieldBag
	assert.False(t, nilBag.hasWarning())

	bag := &FieldBag{}
	assert.False(t, bag.hasWarning())

	bag.Set("warning", "disk space low")
	assert.True(t, bag.hasWarning())

	bag2 := &FieldBag{}
	bag2.Set("warnings", []string{"w1", "w2"})
	assert.True(t, bag2.hasWarning())

	bag3 := &FieldBag{}
	bag3.setGroup("db.query", "warning", "slow query")
	assert.True(t, bag3.hasWarning())

	bag4 := &FieldBag{}
	bag4.setGroup("warning", "detail", "something")
	assert.True(t, bag4.hasWarning())
}

type sampleLogValuer struct {
	id string
}

func (s sampleLogValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("entityId", s.id), slog.Bool("redacted", true))
}

func TestStructuredWarnings_AppendWithinScope(t *testing.T) {
	ctx := NewContext(t.Context())
	bag := BagFromContext(ctx)
	log := Group(ctx, "fireteamService.startSessions").Group("competitiveRank")

	assert.Same(t, ctx, WithWarning(ctx, "responseMetadataUnavailable", nil))
	WithWarning(ctx, "responseWasTruncated", Fields{"omittedCount": 2})
	log.Warning("competitiveRankUnavailable", Fields{"failedCount": 3}).Set("requestedCount", 8)
	log.Warning("rankSourceUnavailable", Fields{"source": sampleLogValuer{id: "source-1"}})

	require.True(t, bag.HasWarning())
	out := captureEvent(t, bag)
	assert.Equal(t, []any{
		Fields{"code": "responseMetadataUnavailable"},
		Fields{"code": "responseWasTruncated", "omittedCount": float64(2)},
	}, out["warnings"])
	group := out["fireteamService"].(Fields)["startSessions"].(Fields)["competitiveRank"].(Fields)
	assert.Equal(t, float64(8), group["requestedCount"])
	assert.Equal(t, []any{
		Fields{"code": "competitiveRankUnavailable", "failedCount": float64(3)},
		Fields{"code": "rankSourceUnavailable", "source": Fields{"entityId": "source-1", "redacted": true}},
	}, group["warnings"])
}

func TestStructuredWarnings_SnapshotOwnsDetails(t *testing.T) {
	ctx := NewContext(t.Context())
	bag := BagFromContext(ctx)
	fields := Fields{"cause": Fields{"category": "timeout"}}
	WithWarning(ctx, "primaryMembershipUnresolved", fields)
	fields["cause"].(Fields)["category"] = "modified"

	snap := bag.snapshot()
	entries := snap["warnings"].(warningEntries)
	entries[0]["cause"].(Fields)["category"] = "modified"
	WithWarning(ctx, "responseWasTruncated", nil)

	out := captureEvent(t, bag)
	assert.Equal(t, []any{
		Fields{"code": "primaryMembershipUnresolved", "cause": Fields{"category": "timeout"}},
		Fields{"code": "responseWasTruncated"},
	}, out["warnings"])
}

func TestStructuredWarnings_ConcurrentAppends(t *testing.T) {
	ctx := NewContext(t.Context())
	log := Group(ctx, "job.sync")
	const attempts = 20
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Go(func() {
			log.Warning("itemMetadataUnavailable", Fields{"index": i})
		})
	}
	wg.Wait()

	bag := BagFromContext(ctx)
	entries := bag.getGroup("job.sync")["warnings"].(warningEntries)
	assert.Len(t, entries, attempts)
	indices := make([]int64, 0, attempts)
	for _, entry := range entries {
		indices = append(indices, entry["index"].(int64))
	}
	var want []int64
	for i := range attempts {
		want = append(want, int64(i))
	}
	assert.ElementsMatch(t, want, indices)
}

func TestStructuredWarnings_NoOpWithoutScopeOrCode(t *testing.T) {
	assert.Equal(t, t.Context(), WithWarning(t.Context(), "responseWasTruncated", nil))
	Group(t.Context(), "request").Warning("responseWasTruncated", nil)

	ctx := NewContext(t.Context())
	WithWarning(ctx, "", nil)
	Group(ctx, "request").Warning("", nil)
	Group(ctx, "").Warning("responseWasTruncated", nil)
	bag := BagFromContext(ctx)
	assert.False(t, bag.HasWarning())
	assert.Empty(t, bag.Attrs())
}

func TestFieldBag_WithAttrsAndLogValuer(t *testing.T) {
	ctx := NewContext(context.Background())
	WithAttrs(ctx, slog.String("region", "us-east-1"), slog.Int("attempt", 2))
	WithGroupAttrs(ctx, "orderService.create", slog.String("orderId", "ord_99"), slog.Int64("durationMs", 15))
	WithField(ctx, "valuer", sampleLogValuer{id: "ent_1"})

	out := captureEvent(t, BagFromContext(ctx))
	assert.Equal(t, "us-east-1", out["region"])
	assert.Equal(t, float64(2), out["attempt"])

	svcGroup, ok := out["orderService"].(map[string]any)
	require.True(t, ok)
	createGroup, ok := svcGroup["create"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ord_99", createGroup["orderId"])
	assert.Equal(t, float64(15), createGroup["durationMs"])

	valuerGroup, ok := out["valuer"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ent_1", valuerGroup["entityId"])
	assert.Equal(t, true, valuerGroup["redacted"])
}

func TestRegisterContextResolver(t *testing.T) {
	type customKey struct{}
	expectedBag := &FieldBag{}
	expectedBag.Set("resolvedVia", "custom-adapter")

	RegisterContextResolver(nil) // no-op when nil
	RegisterContextResolver(func(ctx context.Context) *FieldBag {
		if b, ok := ctx.Value(customKey{}).(*FieldBag); ok {
			return b
		}
		return nil
	})

	ctx := context.WithValue(context.Background(), customKey{}, expectedBag)
	got := BagFromContext(ctx)
	require.Same(t, expectedBag, got)

	WithField(ctx, "addedField", 123)
	out := captureEvent(t, got)
	assert.Equal(t, "custom-adapter", out["resolvedVia"])
	assert.Equal(t, float64(123), out["addedField"])
}

func TestGroup_LazyBinding_NoEmptyGroupOnEarlyExit(t *testing.T) {
	ctx := NewContext(t.Context())
	bag := BagFromContext(ctx)

	g := Group(ctx, "fireteamService.startSessions")
	g.Fields(nil)
	g.Fields(Fields{})
	g.Attrs()
	g.Attrs(slog.Attr{})
	_ = g.Group("normalize")

	assert.False(t, bag.HasGroup("fireteamService"))
	out := captureEvent(t, bag)
	assert.NotContains(t, out, "fireteamService")
}

func TestGroup_NoBagAndZeroValue_NoOp(t *testing.T) {
	now := time.Now()

	var zero GroupScope
	zero.Set("k", "v").
		Fields(Fields{"a": 1}).
		Attrs(slog.String("b", "x")).
		Group("nested").
		DurationMs(now)

	noBag := Group(t.Context(), "fireteamService.startSessions")
	noBag.Set("k", "v").
		Fields(Fields{"a": 1}).
		Attrs(slog.String("b", "x")).
		Group("nested").
		DurationMs(now)
}

func TestGroup_IncrementalStagesAndEarlyReturnPreservation(t *testing.T) {
	runAttempt := func(targetCount int) map[string]any {
		ctx := NewContext(t.Context())
		_ = Run(ctx, "start-sessions", func(ctx context.Context) error {
			g := Group(ctx, "fireteamService.startSessions").
				Set("actorUserId", "usr_42").
				Set("requestedCount", targetCount).
				Set("trackComp", true)

			if targetCount > 4 {
				return assert.AnError
			}

			g.Fields(Fields{
				"uniquePairCount":  targetCount,
				"nonSelfUserCount": targetCount - 1,
			})
			g.Attrs(slog.Int("createdCount", targetCount))
			return nil
		})
		return captureEvent(t, BagFromContext(ctx))
	}

	failedOut := runAttempt(10)
	assert.Equal(t, "start-sessions-failure", failedOut["message"])
	failedSvc := failedOut["fireteamService"].(map[string]any)["startSessions"].(map[string]any)
	assert.Equal(t, "usr_42", failedSvc["actorUserId"])
	assert.Equal(t, float64(10), failedSvc["requestedCount"])
	assert.Equal(t, true, failedSvc["trackComp"])
	assert.NotContains(t, failedSvc, "uniquePairCount")

	okOut := runAttempt(3)
	assert.Equal(t, "start-sessions-success", okOut["message"])
	okSvc := okOut["fireteamService"].(map[string]any)["startSessions"].(map[string]any)
	assert.Equal(t, "usr_42", okSvc["actorUserId"])
	assert.Equal(t, float64(3), okSvc["requestedCount"])
	assert.Equal(t, float64(3), okSvc["uniquePairCount"])
	assert.Equal(t, float64(2), okSvc["nonSelfUserCount"])
	assert.Equal(t, float64(3), okSvc["createdCount"])
}

func TestGroup_NestedGroup_ValueSemanticsAndDepthCap(t *testing.T) {
	ctx := NewContext(t.Context())

	svc := Group(ctx, ".fireteamService.")
	start := svc.Group("startSessions")
	norm := start.Group(".normalize.")
	capped := norm.Group("extra.ignored")

	svc.Set("version", "v2")
	start.Fields(Fields{"requestedCount": 3})
	norm.Set("deduped", true)
	capped.Set("truncatedIntoLevel3", "yes")

	out := captureEvent(t, BagFromContext(ctx))
	ft := out["fireteamService"].(map[string]any)
	assert.Equal(t, "v2", ft["version"])

	ss := ft["startSessions"].(map[string]any)
	assert.Equal(t, float64(3), ss["requestedCount"])

	nm := ss["normalize"].(map[string]any)
	assert.Equal(t, true, nm["deduped"])
	assert.Equal(t, "yes", nm["truncatedIntoLevel3"])
	assert.NotContains(t, nm, "extra")
}

func TestGroup_DurationMs(t *testing.T) {
	ctx := NewContext(t.Context())
	start := time.Now().Add(-25 * time.Millisecond)

	Group(ctx, "sessionDAO.insert").
		Set("table", "sessions").
		DurationMs(start)

	got := BagFromContext(ctx).getGroup("sessionDAO.insert")
	require.NotNil(t, got)
	assert.Equal(t, "sessions", got["table"])
	dur, ok := got["durationMs"].(int64)
	require.True(t, ok)
	assert.GreaterOrEqual(t, dur, int64(20))
}

func TestGroup_ConcurrentWrites(t *testing.T) {
	ctx := NewContext(t.Context())
	shared := Group(ctx, "fireteamService.startSessions")

	var wg sync.WaitGroup
	for n := range 64 {
		wg.Go(func() {
			shared.Set("lastWriter", n)
			Group(ctx, "fireteamService").Group("worker").Set("active", true)
		})
	}
	wg.Wait()

	out := captureEvent(t, BagFromContext(ctx))
	ft := out["fireteamService"].(map[string]any)
	assert.Contains(t, ft["startSessions"].(map[string]any), "lastWriter")
	assert.Equal(t, true, ft["worker"].(map[string]any)["active"])
}

func TestGroup_EmptyGroupPath_NoOpUntilChildGroup(t *testing.T) {
	ctx := NewContext(t.Context())
	bag := BagFromContext(ctx)

	empty := Group(ctx, "")
	dots := Group(ctx, "...")

	empty.Set("error", "must-not-escalate").
		Fields(Fields{"k": "v"}).
		Attrs(slog.String("a", "b")).
		DurationMs(time.Now())
	dots.Set("rootLeak", true)
	WithGroupField(ctx, "", "error", "must-not-escalate")
	WithGroupFields(ctx, "...", Fields{"k": "v"})
	WithGroupAttrs(ctx, "", slog.String("a", "b"))

	assert.False(t, bag.HasGroup("error"))
	outEmpty := captureEvent(t, bag)
	assert.NotContains(t, outEmpty, "error")
	assert.NotContains(t, outEmpty, "k")
	assert.NotContains(t, outEmpty, "a")
	assert.NotContains(t, outEmpty, "rootLeak")

	empty.Group("fireteamService.startSessions").Fields(Fields{"requestedCount": 4})
	outChild := captureEvent(t, bag)
	ft := outChild["fireteamService"].(map[string]any)["startSessions"].(map[string]any)
	assert.Equal(t, float64(4), ft["requestedCount"])
}

func TestGroup_EmptySegmentParityWithContextHelpers(t *testing.T) {
	const path = "db..query.stats"

	captureWithoutTime := func(populate func(ctx context.Context)) map[string]any {
		ctx := NewContext(t.Context())
		populate(ctx)
		out := captureEvent(t, BagFromContext(ctx))
		delete(out, "time")
		return out
	}

	outWithField := captureWithoutTime(func(ctx context.Context) {
		WithGroupField(ctx, path, "rows", 5)
	})
	outWithFields := captureWithoutTime(func(ctx context.Context) {
		WithGroupFields(ctx, path, Fields{"rows": 5})
	})
	outWithAttrs := captureWithoutTime(func(ctx context.Context) {
		WithGroupAttrs(ctx, path, slog.Int("rows", 5))
	})
	outGroup := captureWithoutTime(func(ctx context.Context) {
		Group(ctx, path).Set("rows", 5)
	})
	outGroupChain := captureWithoutTime(func(ctx context.Context) {
		Group(ctx, ".db.").Group("..query..").Group(".stats.").Set("rows", 5)
	})

	assert.Equal(t, outWithField, outWithFields)
	assert.Equal(t, outWithField, outWithAttrs)
	assert.Equal(t, outWithField, outGroup)
	assert.Equal(t, outWithField, outGroupChain)

	stats := outGroup["db"].(map[string]any)["query"].(map[string]any)["stats"].(map[string]any)
	assert.Equal(t, float64(5), stats["rows"])
}
