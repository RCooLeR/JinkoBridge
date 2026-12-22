package prom

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RCooLeR/jinko-exporter/bridge/internal/config"
	"github.com/RCooLeR/jinko-exporter/bridge/internal/model"
	"github.com/RCooLeR/jinko-exporter/bridge/internal/poller"
	"github.com/RCooLeR/jinko-exporter/bridge/internal/source"
	dto "github.com/prometheus/client_model/go"
)

func TestModbusRequestsPerPollThroughPriority(t *testing.T) {
	for _, dropSource := range []bool{true, false} {
		t.Run(map[bool]string{true: "without_source", false: "with_source"}[dropSource], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				state := poller.NewState("modbus,jinko")
				collector := NewCollector("custom", state, dropSource)
				const name = "custom_modbus_requests_per_poll"
				assertGridFamilyAbsent(t, gatherCollector(t, collector), name)

				poll := 0
				primary := gridTestSource{fetch: func(ctx context.Context) (*model.Snapshot, error) {
					poll++
					switch poll {
					case 1, 4:
						source.RecordModbusRequests(ctx, map[int]int{1: 10, 4: 4}[poll])
						return &model.Snapshot{Source: "modbus", CollectedAt: time.Now()}, nil
					case 2:
						source.RecordModbusRequests(ctx, 3)
						return nil, errors.New("invalid response")
					default:
						source.RecordModbusRequests(ctx, 0)
						return nil, errors.New("dial failed")
					}
				}}
				cloud := gridTestSource{fetch: func(context.Context) (*model.Snapshot, error) {
					if poll == 2 {
						return &model.Snapshot{Source: "jinko", CollectedAt: time.Now()}, nil
					}
					return nil, errors.New("cloud unavailable")
				}}
				src := source.NewPriority([]source.Source{primary, cloud}, false)
				go poller.NewRunner(src, time.Minute, state, nil, config.AlertConfig{}).Run(ctx)
				for i, want := range []int{10, 3, 0, 4} {
					if i != 0 {
						time.Sleep(time.Minute)
					}
					synctest.Wait()
					families := gatherCollector(t, collector)
					family := metricFamily(t, families, name)
					if family.GetType() != dto.MetricType_GAUGE || len(family.Metric) != 1 || len(family.Metric[0].Label) != 0 {
						t.Fatalf("expected one unlabelled Modbus gauge, got %v", family)
					}
					if got := family.Metric[0].GetGauge().GetValue(); got != float64(want) {
						t.Fatalf("poll %d requests = %v, want %d", i, got, want)
					}
					status := state.Status()
					if status.Up != (i != 2) || i == 1 && status.Snapshot.Source != "jinko" {
						t.Fatalf("unexpected poll %d status: %#v", i, status)
					}
				}
			})
		})
	}
}

func TestModbusRequestsAbsentForCloudOnlyPoll(t *testing.T) {
	state := poller.NewState("jinko")
	snapshot := &model.Snapshot{Source: "jinko", CollectedAt: time.Now()}
	go poller.NewRunner(staticSource{snapshot: snapshot}, time.Hour, state, nil, config.AlertConfig{}).Run(t.Context())
	waitForSnapshot(t, state)
	assertGridFamilyAbsent(t, gatherCollector(t, NewCollector("solar", state, false)), "solar_modbus_requests_per_poll")
}
