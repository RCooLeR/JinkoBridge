package modbus

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestDecodeUPSPowersAcceptsUnsignedZeroHighSubsetAndIndependentTotal(t *testing.T) {
	for _, tt := range []struct {
		name string
		lows []uint16
		want [4]float64
	}{
		{"retained UPS words plus independent earlier voltages", liveLoadVoltageWords(), [4]float64{34, 72, 295, 401}},
		{"synthetic non-summing total", []uint16{34, 72, 295, 399, 0, 0, 0}, [4]float64{34, 72, 295, 399}},
		{"synthetic zero powers ignore voltage words", []uint16{0, 0, 0, 0, 0xFFFF, 0x8000, 0x7FFF}, [4]float64{}},
		{"synthetic full unsigned low domain", []uint16{0x7FFF, 0x8000, 0xFFFF, 0xFFFF, 0, 0, 0}, [4]float64{32767, 32768, 65535, 65535}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeUPSPowers(tt.lows, []uint16{0, 0, 0, 0})
			if err != nil || got != tt.want {
				t.Fatalf("decoded = %v/%v, want %v/nil", got, err, tt.want)
			}
		})
	}
}

func TestDecodeUPSPowersRejectsEveryNonzeroHighAndInvalidWordCounts(t *testing.T) {
	for _, size := range []int{0, 4, 6, 8} {
		if got, err := decodeUPSPowers(make([]uint16, size), make([]uint16, 4)); err == nil || got != ([4]float64{}) {
			t.Fatalf("invalid low count %d decoded = %v/%v", size, got, err)
		}
	}
	for _, size := range []int{0, 3, 5} {
		if got, err := decodeUPSPowers(make([]uint16, 7), make([]uint16, size)); err == nil || got != ([4]float64{}) {
			t.Fatalf("invalid high count %d decoded = %v/%v", size, got, err)
		}
	}
	for index := range 4 {
		for _, high := range []uint16{1, 0x7FFF, 0x8000, 0xFFFF} {
			t.Run(fmt.Sprintf("R%d/0x%04X", 696+index, high), func(t *testing.T) {
				highs := make([]uint16, 4)
				highs[index] = high
				got, err := decodeUPSPowers(boundaryUPSLoadWords(), highs)
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("register %d", 696+index)) || !strings.Contains(err.Error(), "zero-high-word unsigned domain") || got != ([4]float64{}) {
					t.Fatalf("unsupported high decoded = %v/%v", got, err)
				}
			})
		}
	}
}

func TestClientUPSPowerDefinitionsRemainIndependentFromDirectLoad(t *testing.T) {
	responses := baselineMetadataTestResponses(t)
	// Supply an independent UPS total that differs from the three phases.
	changeTestRegister(t, responses, 643, 399)
	dialer := &scriptedDialer{responses: responses}
	client, err := newClient(testModbusConfig(), dialer.DialContext)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Metrics) != 85 {
		t.Fatalf("metric count = %d, want 85", len(snapshot.Metrics))
	}
	want := map[string]struct {
		group, name string
		value       float64
	}{
		"C_P_L1":    {"consumption", "Load  Power L1", 34},
		"C_P_L2":    {"consumption", "Load  Power L2", 72},
		"C_P_L3":    {"consumption", "Load  Power L3", 295},
		"UPS_P":     {"ups", "UPS Load Power", 399},
		"LPP_A":     {"consumption", "Load phase power A", 19},
		"LPP_B":     {"consumption", "Load phase power B", 34},
		"LPP_C":     {"consumption", "Load phase power C", 248},
		"E_Puse_t1": {"consumption", "Total Consumption Power", 301},
	}
	for _, metric := range snapshot.Metrics {
		definition, ok := want[metric.Key]
		if !ok {
			continue
		}
		if metric.Group != definition.group || metric.Unit != "W" || metric.Name != definition.name || metric.Value != definition.value {
			t.Fatalf("metric = %#v, want W/%#v", metric, definition)
		}
		delete(want, metric.Key)
	}
	if len(want) != 0 {
		t.Fatalf("missing distinct powers: %#v", want)
	}
}
