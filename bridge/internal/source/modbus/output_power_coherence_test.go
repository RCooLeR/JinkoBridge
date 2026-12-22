package modbus

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/RCooLeR/jinko-exporter/bridge/internal/model"
)

// changeTestRegister updates a complete reply and both checksums, so a test
// exercises a measurement failure rather than a transport failure.
func changeTestRegister(t *testing.T, responses [][]byte, register int, value uint16) {
	t.Helper()
	for i, id := range fetchReadPlan(true, false) {
		spec, _ := approvedReadSpec(id)
		offset := register - int(spec.start)
		if offset < 0 || offset >= int(spec.quantity) {
			continue
		}
		words, err := parseReadResponse(responses[i], testLoggerSerial, modbusUnitID, id)
		if err != nil {
			t.Fatal(err)
		}
		words[offset] = value
		responses[i] = makeReadResponse(t, id, words)
		return
	}
	t.Fatalf("no test response contains R%d", register)
}

func TestClientFetchOmitsIncoherentPowersAndRecovers(t *testing.T) {
	output := []string{"INV_O_P_L1", "INV_O_P_L2", "INV_O_P_L3", "INV_O_P_T"}
	load := []string{"LPP_A", "LPP_B", "LPP_C"}
	grid := []string{"G_P_L1", "G_P_L2", "G_P_L3", "PG_Pt1"}
	ct := []string{"CT1_P_E", "CT2_P_E", "CT3_P_E", "CT_T_E"}
	internal := []string{"GS_A", "GS_B", "GS_C", "GS_T"}
	for _, tt := range []struct {
		name  string
		words map[int]uint16
		omit  []string
	}{
		{"output negative low with zero high", map[int]uint16{633: 0xFFC7}, output},
		{"output positive low with negative high", map[int]uint16{692: 0xFFFF}, output},
		{"output phase sum mismatch", map[int]uint16{636: 2855}, output},
		{"reported direct load phase B minus 65536 W", map[int]uint16{651: 0, 657: 0xFFFF}, load},
		{"direct load phase A negative high", map[int]uint16{650: 0, 656: 0xFFFF}, load},
		{"direct load phase C negative low", map[int]uint16{652: 0xFFFF}, load},
		{"grid phase and total cross zero", map[int]uint16{622: 0, 687: 0xFFFF, 690: 0xFFFF}, grid},
		{"grid phase sum mismatch", map[int]uint16{625: 317}, grid},
		{"external CT phase", map[int]uint16{617: 0xFFFF}, ct},
		{"external CT total", map[int]uint16{708: 0xFFFF}, ct},
		{"internal grid phase", map[int]uint16{604: 0xFFFF}, internal},
		{"internal grid total", map[int]uint16{703: 0xFFFF}, internal},
		{"concurrent sign changes", map[int]uint16{651: 0, 657: 0xFFFF, 633: 0xFFC7, 690: 0xFFFF, 705: 0xFFFF, 700: 0xFFFF}, slices.Concat(load, output, grid, ct, internal)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			incoherent := baselineMetadataTestResponses(t)
			for register, value := range tt.words {
				changeTestRegister(t, incoherent, register, value)
			}
			// Both SOC sources must advance independently of omitted powers.
			changeTestRegister(t, incoherent, 588, 59)
			changeTestRegister(t, incoherent, 214, 58)
			responses := append(baselineMetadataTestResponses(t), incoherent[2:]...)
			responses = append(responses, baselineMetadataTestResponses(t)[2:]...)
			dialer := &scriptedDialer{responses: responses}
			client, err := newClient(testModbusConfig(), dialer.DialContext)
			if err != nil {
				t.Fatal(err)
			}
			var snapshots []*model.Snapshot
			for fetch := range 3 {
				snapshot, err := client.Fetch(t.Context())
				if err != nil || snapshot == nil {
					t.Fatalf("Fetch %d snapshot/error = %#v/%v", fetch, snapshot, err)
				}
				snapshots = append(snapshots, snapshot)
				wantWrites := 4
				if fetch == 0 {
					wantWrites = 6
				}
				conn := dialer.connection(fetch)
				if len(conn.writes) != wantWrites || conn.closeCount != 1 || conn.deadlineCalls != 1 {
					t.Fatalf("Fetch %d writes/closes/deadlines = %d/%d/%d, want %d/1/1", fetch, len(conn.writes), conn.closeCount, conn.deadlineCalls, wantWrites)
				}
				if fetch > 0 {
					for index, request := range conn.writes {
						if !bytes.Equal(request, dialer.connection(0).writes[index+2]) {
							t.Fatalf("Fetch %d changed telemetry request %d", fetch, index)
						}
					}
				}
			}
			baseline := coherenceMetricValues(t, snapshots[0])
			want := coherenceMetricValues(t, snapshots[0])
			for _, key := range tt.omit {
				if _, present := want[key]; !present {
					t.Fatalf("baseline lacks power %s", key)
				}
				delete(want, key)
			}
			want["B_left_cap1"], want["BMS_SOC"] = 59, 58
			got := coherenceMetricValues(t, snapshots[1])
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("incoherent poll metrics = %#v, want only affected powers omitted and fresh SOC = %#v", got, want)
			}
			if got := coherenceMetricValues(t, snapshots[2]); !reflect.DeepEqual(got, baseline) {
				t.Fatal("coherent next poll did not restore all powers")
			}
			if snapshots[1].Source != "modbus" || snapshots[1].CollectedAt.Before(snapshots[0].CollectedAt) {
				t.Fatal("incoherent powers lost local source or fresh collection time")
			}
			if dialer.attemptCount() != 3 || dialer.connectionCount() != 3 || dialer.responseCount() != len(responses) {
				t.Fatal("power omission added a retry, reconnect, or changed the fixed read plan")
			}
		})
	}
}

func TestIncoherentPowerDoesNotHideUnsupportedEncoding(t *testing.T) {
	for _, tt := range []struct {
		name          string
		high, invalid int
	}{
		{"load phase", 656, 658},
		{"load total", 656, 659},
		{"grid", 687, 690},
		{"external CT", 705, 708},
		{"internal grid", 700, 703},
	} {
		t.Run(tt.name, func(t *testing.T) {
			responses := baselineMetadataTestResponses(t)
			changeTestRegister(t, responses, tt.high, 0xFFFF)
			changeTestRegister(t, responses, tt.invalid, 1)
			dialer := &scriptedDialer{responses: responses}
			client, err := newClient(testModbusConfig(), dialer.DialContext)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := client.Fetch(t.Context())
			if snapshot != nil || err == nil || errors.Is(err, errPowerIncoherent) || !strings.Contains(err.Error(), "high word register") {
				t.Fatalf("expected fatal unsupported high word, got snapshot/error %v/%v", snapshot, err)
			}
		})
	}
}

func TestOutputPowerIncoherenceDoesNotMaskFatalDecoderErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func([]uint16, []uint16) ([]uint16, []uint16)
	}{
		{"short low block", func(low, high []uint16) ([]uint16, []uint16) { return low[:11], high }},
		{"short high block", func(low, high []uint16) ([]uint16, []uint16) { return low, high[:4] }},
		{"unknown L1 high", func(low, high []uint16) ([]uint16, []uint16) { high[0] = 1; return low, high }},
		{"unknown L2 high after incoherent L1", func(low, high []uint16) ([]uint16, []uint16) { high[1] = 1; return low, high }},
		{"unknown L3 high after incoherent L1", func(low, high []uint16) ([]uint16, []uint16) { high[2] = 1; return low, high }},
		{"unknown total high after incoherent L1", func(low, high []uint16) ([]uint16, []uint16) { high[3] = 1; return low, high }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			low, high := liveOutputScalarWords(), liveOutputPowerHighWords()
			low[6] = 0xFFC7
			low, high = tt.mutate(low, high)
			_, err := decodeOutputActivePowers(low, high)
			if err == nil || errors.Is(err, errPowerIncoherent) {
				t.Fatalf("decoder error = %v, want fatal error rather than omittable incoherence", err)
			}
		})
	}
}

func TestClientFetchOutputPowerIncoherenceDoesNotMaskFatalResponses(t *testing.T) {
	for _, tt := range []struct {
		name      string
		mutate    func(*testing.T, [][]byte)
		wantError string
		wantReads int
	}{
		{
			name: "unsupported later output high word",
			mutate: func(t *testing.T, responses [][]byte) {
				changeTestRegister(t, responses, 694, 1)
			},
			wantError: "high word register 694", wantReads: 6,
		},
		{
			name: "short output block",
			mutate: func(t *testing.T, responses [][]byte) {
				responses[5] = makeReadResponseForFuzz(powerBlockRead, testPowerWords()[:104])
			},
			wantError: "read power block 604-708", wantReads: 6,
		},
		{
			name: "invalid output voltage",
			mutate: func(t *testing.T, responses [][]byte) {
				changeTestRegister(t, responses, 627, 6000)
			},
			wantError: "decode output scalars", wantReads: 6,
		},
		{
			name: "invalid battery SOC",
			mutate: func(t *testing.T, responses [][]byte) {
				changeTestRegister(t, responses, 588, 101)
			},
			wantError: "SOC", wantReads: 5,
		},
		{
			name: "invalid BMS SOC",
			mutate: func(t *testing.T, responses [][]byte) {
				changeTestRegister(t, responses, 214, 101)
			},
			wantError: "BMS", wantReads: 4,
		},
		{
			name: "last response checksum",
			mutate: func(t *testing.T, responses [][]byte) {
				last := responses[len(responses)-1]
				last[len(last)-2] ^= 1
			},
			wantError: "checksum", wantReads: 6,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			responses := baselineMetadataTestResponses(t)
			changeTestRegister(t, responses, 633, 0xFFC7)
			tt.mutate(t, responses)
			dialer := &scriptedDialer{responses: responses}
			client, err := newClient(testModbusConfig(), dialer.DialContext)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := client.Fetch(t.Context())
			if err == nil || !strings.Contains(err.Error(), tt.wantError) || snapshot != nil {
				t.Fatalf("Fetch snapshot/error = %#v/%v, want nil and %q", snapshot, err, tt.wantError)
			}
			conn := dialer.connection(0)
			if dialer.attemptCount() != 1 || dialer.connectionCount() != 1 || len(conn.writes) != tt.wantReads || dialer.responseCount() != tt.wantReads || conn.closeCount != 1 {
				t.Fatal("fatal response failed to stop the fixed plan without retry or reconnect")
			}
		})
	}
}

func coherenceMetricValues(t *testing.T, snapshot *model.Snapshot) map[string]float64 {
	t.Helper()
	values := make(map[string]float64, len(snapshot.Metrics))
	for _, metric := range snapshot.Metrics {
		if _, duplicate := values[metric.Key]; duplicate {
			t.Fatalf("duplicate metric %s", metric.Key)
		}
		values[metric.Key] = metric.Value
	}
	return values
}

func TestClientOutputBlockCrossesZeroWithoutMixedResponses(t *testing.T) {
	negative := baselineMetadataTestResponses(t)
	positive := baselineMetadataTestResponses(t)
	negativeWords := nightPowerWords()
	positiveWords := testPowerWords()
	for _, register := range []int{608, 620, 621, 626, 637, 639, 647, 648, 649, 654, 660, 680, 681, 682, 683, 684, 685, 686, 695, 704} {
		negativeWords[register-604] = 0xFFFF
		positiveWords[register-604] = uint16(register)
	}
	negativeWords[651-604], negativeWords[657-604] = 0xFFF3, 0xFFFF
	positiveWords[651-604], positiveWords[657-604] = 0, 0
	negative[5] = makeReadResponse(t, powerBlockRead, negativeWords)
	positive[5] = makeReadResponse(t, powerBlockRead, positiveWords)
	dialer := &scriptedDialer{responses: append(negative, positive[2:]...)}
	client, err := newClient(testModbusConfig(), dialer.DialContext)
	if err != nil {
		t.Fatal(err)
	}
	for poll, want := range [][4]float64{{-10, -20, 117, 87}, {879, 883, 1092, 2854}} {
		snapshot, err := client.Fetch(t.Context())
		if err != nil {
			t.Fatalf("poll %d: %v", poll, err)
		}
		values := coherenceMetricValues(t, snapshot)
		if v, present := values["LPP_B"]; !present || v != [2]float64{-13, 0}[poll] {
			t.Fatalf("poll %d load phase B = %v/%t", poll, v, present)
		}
		for phase, key := range []string{"INV_O_P_L1", "INV_O_P_L2", "INV_O_P_L3", "INV_O_P_T"} {
			value, present := values[key]
			if !present || value != want[phase] {
				t.Fatalf("poll %d %s = %v/%t, want %v", poll, key, value, present, want[phase])
			}
		}
	}
	if dialer.responseCount() != 10 || len(dialer.connection(0).writes) != 6 || len(dialer.connection(1).writes) != 4 {
		t.Fatal("zero crossing changed fixed read budgets")
	}
}
