package clog_test

import (
	"context"
	"errors"
	"log/slog"
	"os"

	clog "github.com/Shannor/canonical-logger"
)

func ExampleNewPrettyJSONHandler() {
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			// Omit dynamic timestamp and latency so example output is deterministic.
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "latency") {
				return slog.Attr{}
			}
			return a
		},
	}).WithNoColor(true)
	slog.SetDefault(slog.New(handler))

	_ = clog.Run(context.Background(), "create-campaign", func(ctx context.Context) error {
		clog.WithGroupField(ctx, "request", "campaignId", "cmp_99")
		return nil
	})

	// Output:
	// {
	//   "level": "INFO",
	//   "message": "create-campaign-success",
	//   "job": "create-campaign",
	//   "request": {
	//     "campaignId": "cmp_99"
	//   }
	// }
}

func ExampleNewPrettyJSONHandler_failure() {
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "latency") {
				return slog.Attr{}
			}
			return a
		},
	}).WithNoColor(true)
	slog.SetDefault(slog.New(handler))

	_ = clog.Run(context.Background(), "charge-card", func(ctx context.Context) error {
		return errors.New("billingService.Charge: card declined")
	})

	// Output:
	// {
	//   "level": "ERROR",
	//   "message": "charge-card-failure",
	//   "job": "charge-card",
	//   "error": {
	//     "err": "billingService.Charge: card declined"
	//   }
	// }
}

func ExampleNewTreeHandler() {
	handler := clog.NewTreeHandler(os.Stdout, &clog.ConsoleHandlerOptions{
		NoColor: true,
	})
	logger := slog.New(handler)

	var r slog.Record
	r.Level = clog.LevelInfo
	r.Message = "create-campaign-success"
	r.AddAttrs(
		slog.Int("status", 201),
		slog.GroupAttrs("actor",
			slog.String("requestorId", "usr_42"),
			slog.Bool("isAdmin", true),
		),
		slog.GroupAttrs("campaignService",
			slog.GroupAttrs("create",
				slog.String("campaignId", "cmp_99"),
				slog.String("status", "scheduled"),
			),
		),
	)
	_ = logger.Handler().Handle(context.Background(), r)

	// Output:
	// INF create-campaign-success  (status=201)
	// ├─ actor
	// │  ├─ requestorId:  usr_42
	// │  └─ isAdmin:      true
	// └─ campaignService.create
	//    ├─ campaignId:  cmp_99
	//    └─ status:      scheduled
}

func ExampleLoopRollup() {
	ctx := clog.NewContext(context.Background())

	items := []string{"itm_1", "itm_2", "itm_3"}
	_ = clog.LoopRollup(ctx, "catalogService.syncItem", items, func(iterCtx context.Context, i int, itemID string) error {
		clog.WithGroupField(iterCtx, "item", "itemId", itemID)
		if i == 1 {
			return errors.New("lock timeout")
		}
		return nil
	})

	bag := clog.BagFromContext(ctx)
	for _, a := range bag.Attrs() {
		if a.Key == "catalogService" {
			syncItem := a.Value.Group()[0].Value.Group()
			var total, succeeded, failed int64
			for _, f := range syncItem {
				switch f.Key {
				case "total":
					total = f.Value.Int64()
				case "succeeded":
					succeeded = f.Value.Int64()
				case "failed":
					failed = f.Value.Int64()
				}
			}
			var r slog.Record
			r.Level = clog.LevelInfo
			r.Message = "rollup-summary"
			r.AddAttrs(
				slog.Int64("total", total),
				slog.Int64("succeeded", succeeded),
				slog.Int64("failed", failed),
			)
			_ = clog.NewConsoleHandler(os.Stdout, &clog.ConsoleHandlerOptions{NoColor: true}).
				Handle(context.Background(), r)
		}
	}

	// Output:
	// INF rollup-summary total=3 succeeded=2 failed=1
}

func ExampleLoopEmit() {
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "latency") {
				return slog.Attr{}
			}
			return a
		},
	}).WithNoColor(true)
	slog.SetDefault(slog.New(handler))

	items := []string{"wh_1", "wh_2"}
	_ = clog.LoopEmit(context.Background(), "send-webhook", items, func(iterCtx context.Context, i int, id string) error {
		clog.WithGroupField(iterCtx, "request", "webhookId", id)
		return nil
	})

	// Output:
	// {
	//   "level": "INFO",
	//   "message": "send-webhook-success",
	//   "job": "send-webhook",
	//   "index": 0,
	//   "request": {
	//     "webhookId": "wh_1"
	//   }
	// }
	// {
	//   "level": "INFO",
	//   "message": "send-webhook-success",
	//   "job": "send-webhook",
	//   "index": 1,
	//   "request": {
	//     "webhookId": "wh_2"
	//   }
	// }
}

func ExampleGroup() {
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "latency") {
				return slog.Attr{}
			}
			return a
		},
	}).WithNoColor(true)
	slog.SetDefault(slog.New(handler))

	_ = clog.Run(context.Background(), "start-sessions", func(ctx context.Context) error {
		sessionLog := clog.Group(ctx, "session")
		sessionLog.Group("create").Fields(clog.Fields{
			"requestedCount": 3,
		})
		return nil
	})

	// Output:
	// {
	//   "level": "INFO",
	//   "message": "start-sessions-success",
	//   "job": "start-sessions",
	//   "session": {
	//     "create": {
	//       "requestedCount": 3
	//     }
	//   }
	// }
}
