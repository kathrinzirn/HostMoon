package main

import (
	"context"
	"log"
	"time"

	"hostmoon/internal/server/agentgw"
	"hostmoon/internal/server/domain"
)

func networkModule() serverModule {
	return serverModule{
		gateway: func(svc *domain.Service, events *agentgw.EventCallbacks) {
			events.OnNetProbes = svc.Alerts.EvaluateNetProbes
		},
		start: func(ctx context.Context, svc *domain.Service) {
			go svc.StartRelayProbeScheduler(ctx)
			go svc.Traces.StartScheduleLoop(ctx)
			go svc.StartGlobalTraceLoop(ctx)
			go svc.StartNetHealthAlertWatcher(ctx)
			go backfillNetwork(ctx, svc)
		},
	}
}

func backfillNetwork(ctx context.Context, svc *domain.Service) {
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		if err := svc.Metrics.BackfillNetworkRollups(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[storage] net rollup backfill error: %v", err)
		}
	}
}
